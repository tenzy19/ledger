package postgres

import (
	"context"
	"errors"
	"log/slog"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
)

// Store выполняет запросы сервиса.
type Store struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
}

var _ app.AccountStore = (*Store)(nil)

// NewStore создаёт хранилище поверх пула соединений.
func NewStore(pool *pgxpool.Pool, logger *slog.Logger) *Store {
	return &Store{pool: pool, logger: logger}
}

// accountColumns перечисляет колонки в том порядке, в котором их читает scanAccount.
const accountColumns = `id, iban, owner_ref, kind, status, currency, balance, held, allow_negative, last_booking_date, created_at`

// NextAccountNumber берёт следующий номер из последовательности. Два запроса
// никогда не получат один номер, даже из разных экземпляров сервиса. Откат
// транзакции номер не возвращает.
func (t tx) NextAccountNumber(ctx context.Context) (int64, error) {
	var number int64
	err := t.QueryRow(ctx, `SELECT nextval('iban_seq')`).Scan(&number)
	return number, err
}

// CreateAccount открывает клиентский счёт с нулевым балансом.
func (t tx) CreateAccount(ctx context.Context, a domain.NewAccount) (domain.Account, error) {
	row := t.QueryRow(ctx,
		`INSERT INTO accounts (iban, owner_ref, kind, currency)
		 VALUES ($1, $2, $3, $4)
		 RETURNING `+accountColumns,
		a.IBAN, a.OwnerRef, domain.KindClient, a.Currency)
	return scanAccount(row)
}

// Account читает счёт по идентификатору.
func (s *Store) Account(ctx context.Context, id uuid.UUID) (domain.Account, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+accountColumns+` FROM accounts WHERE id = $1`, [16]byte(id))
	return scanAccount(row)
}

func scanAccount(row pgx.Row) (domain.Account, error) {
	var (
		a             domain.Account
		id            [16]byte
		currency      domain.Currency
		balance, held int64
		lastBooking   *time.Time
	)
	err := row.Scan(&id, &a.IBAN, &a.OwnerRef, &a.Kind, &a.Status, &currency, &balance, &held,
		&a.AllowNegative, &lastBooking, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Account{}, domain.ErrAccountNotFound
	}
	if err != nil {
		return domain.Account{}, classify(err)
	}

	a.ID = id
	a.Balance = domain.Money{Minor: balance, Currency: currency}
	a.Held = domain.Money{Minor: held, Currency: currency}
	if lastBooking != nil {
		a.LastBookingDate = domain.DateOf(*lastBooking)
	}
	a.CreatedAt = a.CreatedAt.UTC()
	return a, nil
}
