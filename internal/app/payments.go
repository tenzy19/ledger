package app

import (
	"context"
	"fmt"
	"time"
	"uuid"

	"github.com/tenzy19/ledger/internal/domain"
)

// bankZone — пояс, в котором банк считает операционные дни.
const bankZone = "Asia/Almaty"

// Clock сообщает текущее время. Тесты подменяют его, чтобы проверить полночь.
type Clock interface {
	Now() time.Time
}

// SystemClock — часы машины, на которой работает сервис.
type SystemClock struct{}

// Now возвращает текущее время.
func (SystemClock) Now() time.Time { return time.Now() }

// Transactor выполняет работу в одной транзакции базы. Ошибка fn откатывает всё,
// а nil от InTx значит, что база подтвердила COMMIT.
type Transactor interface {
	InTx(ctx context.Context, fn func(Tx) error) error
}

// Tx — действия внутри транзакции.
type Tx interface {
	// SystemAccountID возвращает счёт банка в этой валюте.
	SystemAccountID(ctx context.Context, currency domain.Currency) (uuid.UUID, error)
	// LockAccounts блокирует разные счета до конца транзакции и возвращает их в том
	// порядке, в каком просили. Если какого-то нет, это domain.ErrAccountNotFound.
	LockAccounts(ctx context.Context, ids ...uuid.UUID) ([]domain.Account, error)
	// Post записывает проводку и меняет балансы заблокированных счетов.
	Post(ctx context.Context, posting domain.Posting) (uuid.UUID, error)
}

// Payments пополняет счета и переводит деньги между ними.
type Payments struct {
	store Transactor
	clock Clock
	zone  *time.Location
}

// NewPayments создаёт сценарии поверх хранилища.
func NewPayments(store Transactor, clock Clock) (*Payments, error) {
	zone, err := time.LoadLocation(bankZone)
	if err != nil {
		return nil, fmt.Errorf("load bank time zone: %w", err)
	}
	return &Payments{store: store, clock: clock, zone: zone}, nil
}

// Deposit — запрос на пополнение.
type Deposit struct {
	To          uuid.UUID
	Amount      int64
	Currency    string
	Description string
}

// Transfer — запрос на перевод.
type Transfer struct {
	From, To    uuid.UUID
	Amount      int64
	Currency    string
	Description string
}

// Receipt — что узнаёт вызывающий о проведённой операции. Остатка получателя здесь
// нет намеренно: отправителю его знать нельзя.
type Receipt struct {
	TransactionID uuid.UUID
	BookingDate   domain.Date
	// FromBalanceAfter — остаток отправителя после перевода.
	FromBalanceAfter domain.Money
}

// Deposit пополняет клиентский счёт со счёта банка.
func (p *Payments) Deposit(ctx context.Context, d Deposit) (Receipt, error) {
	amount, err := parseAmount(d.Amount, d.Currency, d.Description)
	if err != nil {
		return Receipt{}, err
	}
	return p.inTx(ctx, func(tx Tx) (Receipt, error) {
		bank, err := tx.SystemAccountID(ctx, amount.Currency)
		if err != nil {
			return Receipt{}, fmt.Errorf("system account: %w", err)
		}
		receipt, err := p.move(ctx, tx, domain.TransactionDeposit, bank, d.To, amount, d.Description)
		// Остаток самого банка наружу не отдаём.
		receipt.FromBalanceAfter = domain.Money{}
		return receipt, err
	})
}

// Transfer переводит деньги между двумя клиентскими счетами.
func (p *Payments) Transfer(ctx context.Context, t Transfer) (Receipt, error) {
	if t.From == t.To {
		return Receipt{}, domain.ErrSameAccount
	}
	amount, err := parseAmount(t.Amount, t.Currency, t.Description)
	if err != nil {
		return Receipt{}, err
	}
	return p.inTx(ctx, func(tx Tx) (Receipt, error) {
		return p.move(ctx, tx, domain.TransactionTransfer, t.From, t.To, amount, t.Description)
	})
}

// parseAmount проверяет всё, что можно проверить без базы.
func parseAmount(minor int64, currencyCode, description string) (domain.Money, error) {
	currency, err := domain.ParseCurrency(currencyCode)
	if err != nil {
		return domain.Money{}, err
	}
	if err := domain.ValidateDescription(description); err != nil {
		return domain.Money{}, err
	}
	return domain.NewAmount(minor, currency)
}

func (p *Payments) inTx(ctx context.Context, fn func(Tx) (Receipt, error)) (Receipt, error) {
	var receipt Receipt
	err := p.store.InTx(ctx, func(tx Tx) error {
		var err error
		receipt, err = fn(tx)
		return err
	})
	if err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

// move переносит сумму между счетами внутри транзакции.
func (p *Payments) move(
	ctx context.Context, tx Tx, kind domain.TransactionKind, fromID, toID uuid.UUID, amount domain.Money, description string,
) (Receipt, error) {
	accounts, err := tx.LockAccounts(ctx, fromID, toID)
	if err != nil {
		return Receipt{}, fmt.Errorf("lock accounts: %w", err)
	}
	from, to := accounts[0], accounts[1]

	// Счёту банка разрешён минус. Если бы перевод мог списать с него, любой сервис
	// создавал бы деньги в обход пополнения. Поэтому для клиентских операций счетов
	// банка не существует.
	if to.Kind != domain.KindClient || (kind == domain.TransactionTransfer && from.Kind != domain.KindClient) {
		return Receipt{}, fmt.Errorf("%w: system accounts are not available", domain.ErrAccountNotFound)
	}

	// День определяем только сейчас, под блокировкой: перевод, который прождал её
	// через полночь, иначе записался бы вчерашним днём позже сегодняшних.
	today := domain.DateOf(p.clock.Now().In(p.zone))
	posting, err := domain.NewPosting(kind, from, to, amount, description, today)
	if err != nil {
		return Receipt{}, err
	}
	id, err := tx.Post(ctx, posting)
	if err != nil {
		return Receipt{}, fmt.Errorf("post: %w", err)
	}
	return Receipt{
		TransactionID:    id,
		BookingDate:      posting.BookingDate,
		FromBalanceAfter: posting.From.BalanceAfter,
	}, nil
}
