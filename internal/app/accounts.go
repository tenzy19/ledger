// Package app содержит сценарии сервиса. Он знает domain и интерфейсы, которые
// ему нужны, но не знает, что за ними PostgreSQL или HTTP.
package app

import (
	"context"
	"errors"
	"fmt"
	"uuid"

	"github.com/tenzy19/ledger/internal/domain"
)

// ErrUnavailable — хранилище не ответило. Запрос можно повторить позже.
var ErrUnavailable = errors.New("storage unavailable")

// AccountStore хранит счета.
type AccountStore interface {
	// NextAccountNumber выдаёт номер, который ещё никому не доставался.
	NextAccountNumber(ctx context.Context) (int64, error)
	CreateAccount(ctx context.Context, account domain.NewAccount) (domain.Account, error)
	// Account возвращает domain.ErrAccountNotFound, если счёта нет.
	Account(ctx context.Context, id uuid.UUID) (domain.Account, error)
}

// Accounts открывает и показывает счета.
type Accounts struct {
	store AccountStore
}

// NewAccounts создаёт сценарии поверх хранилища.
func NewAccounts(store AccountStore) *Accounts {
	return &Accounts{store: store}
}

// Open открывает клиентский счёт и выдаёт ему ИИК.
func (a *Accounts) Open(ctx context.Context, ownerRef, currencyCode string) (domain.Account, error) {
	if err := domain.ValidateOwnerRef(ownerRef); err != nil {
		return domain.Account{}, err
	}
	currency, err := domain.ParseCurrency(currencyCode)
	if err != nil {
		return domain.Account{}, err
	}

	// Номер берётся отдельно от вставки. Если вставка не удастся, номер
	// пропадёт: дыры в нумерации ничему не мешают.
	number, err := a.store.NextAccountNumber(ctx)
	if err != nil {
		return domain.Account{}, fmt.Errorf("next account number: %w", err)
	}
	iban, err := domain.NewIBAN(number)
	if err != nil {
		return domain.Account{}, fmt.Errorf("new IBAN: %w", err)
	}

	account, err := a.store.CreateAccount(ctx, domain.NewAccount{IBAN: iban, OwnerRef: ownerRef, Currency: currency})
	if err != nil {
		return domain.Account{}, fmt.Errorf("create account: %w", err)
	}
	return account, nil
}

// Get возвращает счёт по идентификатору.
func (a *Accounts) Get(ctx context.Context, id uuid.UUID) (domain.Account, error) {
	account, err := a.store.Account(ctx, id)
	if err != nil {
		return domain.Account{}, fmt.Errorf("account %s: %w", id, err)
	}
	return account, nil
}
