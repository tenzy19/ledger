package app_test

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
)

// fakeBooks — учёт в памяти. Настоящие блокировки и ограничения проверяют тесты
// пакета postgres, здесь важен только порядок действий сценария.
type fakeBooks struct {
	accounts map[uuid.UUID]domain.Account
	bank     uuid.UUID
	keys     map[app.RequestKey]app.SavedRequest
	steps    []string
	posted   []domain.Posting
	created  []domain.NewAccount

	createErr error
	commitErr error  // чем ответит InTx вместо COMMIT
	canceled  func() // если задана, первая попытка отменяется, и перед второй идёт этот вызов
}

func (f *fakeBooks) InTx(_ context.Context, fn func(app.Tx) error) error {
	before := maps.Clone(f.keys)
	if canceled := f.canceled; canceled != nil {
		f.canceled = nil
		_ = fn(f)
		f.keys = maps.Clone(before)
		canceled()
		before = maps.Clone(f.keys)
	}
	f.steps = append(f.steps, "begin")
	err := fn(f)
	if err == nil {
		err = f.commitErr
	}
	if err != nil {
		f.keys = before
	}
	return err
}

func (f *fakeBooks) ClaimKey(_ context.Context, key app.RequestKey, hash []byte) (*app.SavedRequest, error) {
	f.steps = append(f.steps, "claim")
	if saved, ok := f.keys[key]; ok {
		return &saved, nil
	}
	f.keys[key] = app.SavedRequest{Hash: hash}
	return nil, nil
}

func (f *fakeBooks) SaveResult(_ context.Context, key app.RequestKey, result []byte) error {
	f.steps = append(f.steps, "save")
	f.keys[key] = app.SavedRequest{Hash: f.keys[key].Hash, Result: result}
	return nil
}

func (f *fakeBooks) NextAccountNumber(context.Context) (int64, error) {
	f.steps = append(f.steps, "number")
	return 1000 + int64(len(f.created)), nil
}

func (f *fakeBooks) CreateAccount(_ context.Context, a domain.NewAccount) (domain.Account, error) {
	f.steps = append(f.steps, "create")
	if f.createErr != nil {
		return domain.Account{}, f.createErr
	}
	f.created = append(f.created, a)
	zero := domain.Money{Currency: a.Currency}
	return domain.Account{
		ID: uuid.NewV7(), IBAN: a.IBAN, OwnerRef: a.OwnerRef, Kind: domain.KindClient, Status: domain.StatusActive,
		Balance: zero, Held: zero, CreatedAt: time.Date(2027, 1, 17, 19, 0, 0, 123456000, time.UTC),
	}, nil
}

func (f *fakeBooks) Account(context.Context, uuid.UUID) (domain.Account, error) {
	return domain.Account{}, domain.ErrAccountNotFound
}

func (f *fakeBooks) SystemAccountID(context.Context, domain.Currency) (uuid.UUID, error) {
	return f.bank, nil
}

// LockAccounts отвечает, что по часам базы в Алматы только что наступило 18 января.
func (f *fakeBooks) LockAccounts(_ context.Context, ids ...uuid.UUID) ([]domain.Account, time.Time, error) {
	f.steps = append(f.steps, "lock")
	accounts := make([]domain.Account, len(ids))
	for i, id := range ids {
		account, ok := f.accounts[id]
		if !ok {
			return nil, time.Time{}, domain.ErrAccountNotFound
		}
		accounts[i] = account
	}
	return accounts, time.Date(2027, 1, 17, 19, 0, 0, 0, time.UTC), nil
}

func (f *fakeBooks) Post(_ context.Context, p domain.Posting) (uuid.UUID, error) {
	f.steps = append(f.steps, "post")
	f.posted = append(f.posted, p)
	return uuid.NewV7(), nil
}

// takeSteps возвращает действия, накопленные с прошлого вызова.
func (f *fakeBooks) takeSteps() string {
	steps := strings.Join(f.steps, " ")
	f.steps = nil
	return steps
}

type fixture struct {
	*app.Payments
	accounts        *app.Accounts
	books           *fakeBooks
	alice, bob      uuid.UUID
	bank            uuid.UUID
	openingDeposit  app.Deposit
	regularTransfer app.Transfer
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	account := func(kind domain.AccountKind, balance int64) domain.Account {
		return domain.Account{
			ID: uuid.NewV7(), Kind: kind, Status: domain.StatusActive, AllowNegative: kind == domain.KindSystem,
			Balance: domain.Money{Minor: balance, Currency: domain.KZT}, Held: domain.Money{Currency: domain.KZT},
		}
	}
	alice, bob, bank := account(domain.KindClient, 1000), account(domain.KindClient, 0), account(domain.KindSystem, -1000)
	books := &fakeBooks{
		bank:     bank.ID,
		accounts: map[uuid.UUID]domain.Account{alice.ID: alice, bob.ID: bob, bank.ID: bank},
		keys:     map[app.RequestKey]app.SavedRequest{},
	}
	payments, err := app.NewPayments(books)
	if err != nil {
		t.Fatal(err)
	}
	return fixture{
		Payments: payments, accounts: app.NewAccounts(books), books: books, alice: alice.ID, bob: bob.ID, bank: bank.ID,
		openingDeposit:  app.Deposit{To: bob.ID, Amount: 400, Currency: "KZT", Description: "Касса"},
		regularTransfer: app.Transfer{From: alice.ID, To: bob.ID, Amount: 400, Currency: "KZT", Description: "Обед"},
	}
}

// key — ключ, под которым тесты присылают запрос.
var key = app.RequestKey{ClientID: "test", Key: "key-1"}
