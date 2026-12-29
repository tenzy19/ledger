package domain

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
	"uuid"
)

// TransactionKind говорит, какое событие записала проводка.
type TransactionKind string

// Виды проводок.
const (
	// TransactionDeposit — пополнение клиентского счёта со счёта банка.
	TransactionDeposit TransactionKind = "deposit"
	// TransactionTransfer — перевод между клиентскими счетами.
	TransactionTransfer TransactionKind = "transfer"
)

// MaxAmount — предел одной операции: 10 трлн тенге в тиынах. Он меньше 2^53,
// поэтому точность не теряют и клиенты, у которых все числа дробные.
const MaxAmount int64 = 1_000_000_000_000_000

const maxDescriptionLength = 400

var (
	// ErrInvalidAmount — сумма операции не больше нуля или выше предела.
	ErrInvalidAmount = errors.New("invalid amount")
	// ErrInvalidDescription — описание слишком длинное или с управляющими знаками.
	ErrInvalidDescription = errors.New("invalid description")
	// ErrSameAccount — отправитель и получатель совпадают.
	ErrSameAccount = errors.New("same account on both sides")
	// ErrAccountNotActive — счёт заблокирован или закрыт.
	ErrAccountNotActive = errors.New("account is not active")
	// ErrInsufficientFunds — доступной суммы не хватает.
	ErrInsufficientFunds = errors.New("insufficient funds")
)

// NewAmount возвращает сумму операции: больше нуля и не выше предела.
func NewAmount(minor int64, currency Currency) (Money, error) {
	if minor <= 0 || minor > MaxAmount {
		return Money{}, fmt.Errorf("%w: %d", ErrInvalidAmount, minor)
	}
	return Money{Minor: minor, Currency: currency}, nil
}

// ValidateDescription проверяет описание операции. Пустое разрешено.
func ValidateDescription(s string) error {
	switch {
	case !utf8.ValidString(s):
		return fmt.Errorf("%w: not UTF-8", ErrInvalidDescription)
	case utf8.RuneCountInString(s) > maxDescriptionLength:
		return fmt.Errorf("%w: longer than %d characters", ErrInvalidDescription, maxDescriptionLength)
	case strings.ContainsFunc(s, unicode.IsControl):
		return fmt.Errorf("%w: control characters", ErrInvalidDescription)
	}
	return nil
}

// Entry — запись: изменение одного счёта в составе проводки.
type Entry struct {
	AccountID uuid.UUID
	// Amount — со знаком: минус у отправителя, плюс у получателя.
	Amount Money
	// BalanceAfter — остаток счёта после этой записи.
	BalanceAfter Money
}

// Posting — проводка, готовая к записи. Все операции сервиса двигают деньги между
// двумя счетами, поэтому записей ровно две, а их сумма равна нулю.
type Posting struct {
	Kind        TransactionKind
	Description string
	BookingDate Date
	From, To    Entry
}

// NewPosting проверяет, что деньги можно перевести, и готовит проводку. Счета
// должны быть прочитаны под блокировкой, иначе остатки успеют устареть. today —
// текущий день в поясе банка.
func NewPosting(kind TransactionKind, from, to Account, amount Money, description string, today Date) (Posting, error) {
	if from.ID == to.ID {
		return Posting{}, fmt.Errorf("%w: %s", ErrSameAccount, from.ID)
	}
	// Отрицательная сумма развернула бы перевод: деньги списались бы у получателя.
	if _, err := NewAmount(amount.Minor, amount.Currency); err != nil {
		return Posting{}, err
	}
	for _, account := range []Account{from, to} {
		if account.Status != StatusActive {
			return Posting{}, fmt.Errorf("%w: %s is %s", ErrAccountNotActive, account.ID, account.Status)
		}
	}

	// Sub и Add заодно проверяют, что валюта у обоих счетов та же, что у суммы.
	fromAfter, err := from.Balance.Sub(amount)
	if err != nil {
		return Posting{}, fmt.Errorf("debit %s: %w", from.ID, err)
	}
	toAfter, err := to.Balance.Add(amount)
	if err != nil {
		return Posting{}, fmt.Errorf("credit %s: %w", to.ID, err)
	}
	// Замороженное должно остаться на счёте целиком.
	if !from.AllowNegative && fromAfter.Minor < from.Held.Minor {
		return Posting{}, fmt.Errorf("%w: %s", ErrInsufficientFunds, from.ID)
	}

	// Часы могут отступить назад: их подправили или базу переключили на другой
	// сервер. Около полуночи более поздняя запись получила бы вчерашний день, и
	// выписка перестала бы сходиться.
	day := today
	for _, account := range []Account{from, to} {
		if day.Before(account.LastBookingDate) {
			day = account.LastBookingDate
		}
	}

	return Posting{
		Kind:        kind,
		Description: description,
		BookingDate: day,
		From: Entry{
			AccountID:    from.ID,
			Amount:       Money{Minor: -amount.Minor, Currency: amount.Currency},
			BalanceAfter: fromAfter,
		},
		To: Entry{AccountID: to.ID, Amount: amount, BalanceAfter: toAfter},
	}, nil
}
