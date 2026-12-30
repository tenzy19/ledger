package app

import (
	"context"
	"fmt"
	"strconv"
	"time"
	"uuid"

	"github.com/tenzy19/ledger/internal/domain"
)

// bankZone — пояс, в котором банк считает операционные дни.
const bankZone = "Asia/Almaty"

// Transactor выполняет работу в одной транзакции базы. Ошибка fn откатывает всё,
// а nil от InTx значит, что база подтвердила COMMIT. Если транзакцию отменила сама
// база, fn может выполниться несколько раз.
type Transactor interface {
	InTx(ctx context.Context, fn func(Tx) error) error
}

// Tx — действия внутри транзакции.
type Tx interface {
	// ClaimKey занимает ключ до конца транзакции. Если под ним уже выполнен запрос,
	// возвращает его, иначе nil. Пока ключ занят другой транзакцией, ждёт её конца.
	ClaimKey(ctx context.Context, key RequestKey, hash []byte) (*SavedRequest, error)
	// SaveResult записывает итог операции под занятым ключом.
	SaveResult(ctx context.Context, key RequestKey, result []byte) error
	// NextAccountNumber выдаёт номер, который ещё никому не доставался.
	NextAccountNumber(ctx context.Context) (int64, error)
	CreateAccount(ctx context.Context, account domain.NewAccount) (domain.Account, error)
	// SystemAccountID возвращает счёт банка в этой валюте.
	SystemAccountID(ctx context.Context, currency domain.Currency) (uuid.UUID, error)
	// LockAccounts блокирует разные счета до конца транзакции и возвращает их в том
	// порядке, в каком просили. Если какого-то нет, это domain.ErrAccountNotFound.
	// Время — по часам базы, сразу после того, как блокировка получена.
	LockAccounts(ctx context.Context, ids ...uuid.UUID) ([]domain.Account, time.Time, error)
	// Post записывает проводку и меняет балансы заблокированных счетов.
	Post(ctx context.Context, posting domain.Posting) (uuid.UUID, error)
}

// Payments пополняет счета и переводит деньги между ними.
type Payments struct {
	store Transactor
	zone  *time.Location
}

// NewPayments создаёт сценарии поверх хранилища.
func NewPayments(store Transactor) (*Payments, error) {
	zone, err := time.LoadLocation(bankZone)
	if err != nil {
		return nil, fmt.Errorf("load bank time zone: %w", err)
	}
	return &Payments{store: store, zone: zone}, nil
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
//
// В таком же виде она лежит под ключом идемпотентности: если переименовать поле в
// теге, квитанции, записанные прежней версией, не прочитаются.
type Receipt struct {
	TransactionID uuid.UUID   `json:"transaction_id"`
	BookingDate   domain.Date `json:"booking_date"`
	// FromBalanceAfter — остаток отправителя после перевода.
	FromBalanceAfter domain.Money `json:"from_balance_after,omitzero"`
}

// Deposit пополняет клиентский счёт со счёта банка. Повтор с тем же ключом вернёт
// прежнюю квитанцию; replayed говорит, что это повтор.
func (p *Payments) Deposit(ctx context.Context, key RequestKey, d Deposit) (receipt Receipt, replayed bool, err error) {
	amount, err := parseAmount(d.Amount, d.Currency, d.Description)
	if err != nil {
		return Receipt{}, false, err
	}
	hash := requestHash("deposit", d.To.String(), strconv.FormatInt(d.Amount, 10), d.Currency, d.Description)
	return once(ctx, p.store, key, hash, func(tx Tx) (Receipt, error) {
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

// Transfer переводит деньги между двумя клиентскими счетами. Повтор с тем же ключом
// вернёт прежнюю квитанцию; replayed говорит, что это повтор.
func (p *Payments) Transfer(ctx context.Context, key RequestKey, t Transfer) (receipt Receipt, replayed bool, err error) {
	if t.From == t.To {
		return Receipt{}, false, domain.ErrSameAccount
	}
	amount, err := parseAmount(t.Amount, t.Currency, t.Description)
	if err != nil {
		return Receipt{}, false, err
	}
	hash := requestHash("transfer",
		t.From.String(), t.To.String(), strconv.FormatInt(t.Amount, 10), t.Currency, t.Description)
	return once(ctx, p.store, key, hash, func(tx Tx) (Receipt, error) {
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

// move переносит сумму между счетами внутри транзакции.
func (p *Payments) move(
	ctx context.Context, tx Tx, kind domain.TransactionKind, fromID, toID uuid.UUID, amount domain.Money, description string,
) (Receipt, error) {
	accounts, now, err := tx.LockAccounts(ctx, fromID, toID)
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

	// День берём по времени, которое база назвала уже под блокировкой: перевод,
	// прождавший её через полночь, иначе записался бы вчерашним днём позже
	// сегодняшних. Свои часы не подходят: если они уйдут вперёд у одного экземпляра,
	// неверный день через счёт банка получат пополнения всех клиентов.
	today := domain.DateOf(now.In(p.zone))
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
