package postgres

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
)

var _ app.Transactor = (*Store)(nil)

const (
	// maxRetries — сколько раз повторить транзакцию, которую отменила сама база.
	maxRetries = 3
	// retryPause — наибольшая пауза перед первым повтором, дальше она удваивается.
	retryPause = 20 * time.Millisecond
)

// InTx выполняет fn в одной транзакции. Уровень указан явно, чтобы он не зависел
// от настроек сервера: от потерянных обновлений защищает блокировка счетов.
//
// Если транзакцию отменила сама база, fn выполняется заново. После ошибки связи
// повтора нет: неизвестно, прошёл ли COMMIT. Повторит клиент, с тем же ключом.
func (s *Store) InTx(ctx context.Context, fn func(app.Tx) error) error {
	options := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	for retry := 0; ; retry++ {
		err := pgx.BeginTxFunc(ctx, s.pool, options, func(t pgx.Tx) error {
			return fn(tx{t})
		})
		reason, canceled := canceledByDatabase(err)
		if !canceled || retry == maxRetries {
			return classify(err)
		}
		// Повторы прячут беду от клиента, но не должны прятать её от нас: взаимная
		// блокировка значит, что какой-то сценарий берёт счета не по порядку.
		s.logger.WarnContext(ctx, "transaction is retried", "reason", reason, "retry", retry+1)

		// Пауза случайная, чтобы соперники не столкнулись снова.
		pause := rand.N(retryPause << retry) //nolint:gosec // случайность здесь не для защиты
		select {
		case <-ctx.Done():
			return classify(err)
		case <-time.After(pause):
		}
	}
}

// tx выполняет запросы внутри открытой транзакции. Ошибки базы разбирает InTx.
type tx struct {
	pgx.Tx
}

// SystemAccountID находит счёт банка. Блокировать его здесь нельзя: счета
// блокируются все сразу и по порядку.
func (t tx) SystemAccountID(ctx context.Context, currency domain.Currency) (uuid.UUID, error) {
	var id [16]byte
	err := t.QueryRow(ctx, `SELECT id FROM accounts WHERE kind = 'system' AND currency = $1`, currency).Scan(&id)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("%s: %w", currency, err)
	}
	return id, nil
}

// LockAccounts блокирует счета по возрастанию id. Общий порядок не даёт встречным
// переводам взять по одному счёту и вечно ждать второй.
func (t tx) LockAccounts(ctx context.Context, ids ...uuid.UUID) ([]domain.Account, time.Time, error) {
	keys := make([][16]byte, len(ids))
	for i, id := range ids {
		keys[i] = id
	}
	var (
		batch  pgx.Batch
		locked []domain.Account
		now    time.Time
	)
	// После ожидания PostgreSQL сам перечитывает строку, поэтому баланс здесь
	// всегда последний подтверждённый.
	batch.Queue(`SELECT `+accountColumns+` FROM accounts WHERE id = ANY($1) ORDER BY id FOR UPDATE`, keys).
		Query(func(rows pgx.Rows) (err error) {
			locked, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Account, error) {
				return scanAccount(row)
			})
			return err
		})
	// Второй запрос начнётся, только когда первый дождётся блокировки. now() не
	// подходит: это время начала транзакции. Колонкой в первом запросе время тоже
	// не взять: колонки вычисляются до ожидания.
	batch.Queue(`SELECT clock_timestamp()`).QueryRow(func(row pgx.Row) error { return row.Scan(&now) })
	if err := t.SendBatch(ctx, &batch).Close(); err != nil {
		return nil, time.Time{}, err
	}

	byID := make(map[uuid.UUID]domain.Account, len(locked))
	for _, account := range locked {
		byID[account.ID] = account
	}
	accounts := make([]domain.Account, len(ids))
	for i, id := range ids {
		account, ok := byID[id]
		if !ok {
			return nil, time.Time{}, fmt.Errorf("%w: %s", domain.ErrAccountNotFound, id)
		}
		accounts[i] = account
	}
	return accounts, now, nil
}

// Post записывает проводку. Баланс и запись меняются одной командой, поэтому
// разойтись они не могут.
func (t tx) Post(ctx context.Context, p domain.Posting) (uuid.UUID, error) {
	var id [16]byte
	err := t.QueryRow(ctx,
		`INSERT INTO transactions (kind, description, booking_date) VALUES ($1, $2, $3) RETURNING id`,
		p.Kind, p.Description, p.BookingDate.String()).Scan(&id)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("insert transaction: %w", err)
	}

	for _, e := range []domain.Entry{p.From, p.To} {
		// Под блокировкой остаток измениться не мог. Условие на него сработает, только
		// если в коде ошибка: тогда лучше отказать, чем записать неверный баланс.
		tag, err := t.Exec(ctx,
			`WITH moved AS (
			     UPDATE accounts
			     SET balance = balance + $3, last_booking_date = $5, updated_at = now()
			     WHERE id = $1 AND currency = $2 AND balance + $3 = $4
			     RETURNING id, currency, balance, last_booking_date
			 )
			 INSERT INTO entries (transaction_id, booking_date, account_id, currency, amount, balance_after)
			 SELECT $6::uuid, last_booking_date, id, currency, $3, balance FROM moved`,
			[16]byte(e.AccountID), e.Amount.Currency, e.Amount.Minor, e.BalanceAfter.Minor, p.BookingDate.String(), id)
		if err != nil {
			return uuid.UUID{}, fmt.Errorf("post entry for %s: %w", e.AccountID, err)
		}
		if tag.RowsAffected() != 1 {
			return uuid.UUID{}, fmt.Errorf("post entry for %s: account changed since it was locked", e.AccountID)
		}
	}
	return id, nil
}
