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
	Transactor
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

// Open открывает клиентский счёт и выдаёт ему ИИК. Повтор с тем же ключом вернёт
// счёт таким, каким он был при открытии; replayed говорит, что это повтор.
func (a *Accounts) Open(
	ctx context.Context, key RequestKey, ownerRef, currencyCode string,
) (account domain.Account, replayed bool, err error) {
	if err := domain.ValidateOwnerRef(ownerRef); err != nil {
		return domain.Account{}, false, err
	}
	currency, err := domain.ParseCurrency(currencyCode)
	if err != nil {
		return domain.Account{}, false, err
	}

	hash := requestHash("open_account", ownerRef, string(currency))
	return once(ctx, a.store, key, hash, func(tx Tx) (domain.Account, error) {
		// Если транзакция откатится, номер пропадёт: дыры в нумерации ничему не мешают.
		number, err := tx.NextAccountNumber(ctx)
		if err != nil {
			return domain.Account{}, fmt.Errorf("next account number: %w", err)
		}
		iban, err := domain.NewIBAN(number)
		if err != nil {
			return domain.Account{}, fmt.Errorf("new IBAN: %w", err)
		}
		account, err := tx.CreateAccount(ctx, domain.NewAccount{IBAN: iban, OwnerRef: ownerRef, Currency: currency})
		if err != nil {
			return domain.Account{}, fmt.Errorf("create account: %w", err)
		}
		return account, nil
	})
}

// Get возвращает счёт по идентификатору.
func (a *Accounts) Get(ctx context.Context, id uuid.UUID) (domain.Account, error) {
	account, err := a.store.Account(ctx, id)
	if err != nil {
		return domain.Account{}, fmt.Errorf("account %s: %w", id, err)
	}
	return account, nil
}
