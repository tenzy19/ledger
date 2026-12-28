package app_test

import (
	"context"
	"errors"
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
	steps    []string
	posted   []domain.Posting
	err      error // чем ответит InTx вместо COMMIT
}

func (f *fakeBooks) InTx(_ context.Context, fn func(app.Tx) error) error {
	f.steps = append(f.steps, "begin")
	if err := fn(f); err != nil {
		return err
	}
	return f.err
}

func (f *fakeBooks) SystemAccountID(context.Context, domain.Currency) (uuid.UUID, error) {
	return f.bank, nil
}

func (f *fakeBooks) LockAccounts(_ context.Context, ids ...uuid.UUID) ([]domain.Account, error) {
	f.steps = append(f.steps, "lock")
	accounts := make([]domain.Account, len(ids))
	for i, id := range ids {
		account, ok := f.accounts[id]
		if !ok {
			return nil, domain.ErrAccountNotFound
		}
		accounts[i] = account
	}
	return accounts, nil
}

func (f *fakeBooks) Post(_ context.Context, p domain.Posting) (uuid.UUID, error) {
	f.steps = append(f.steps, "post")
	f.posted = append(f.posted, p)
	return uuid.NewV7(), nil
}

// Now — часы: в шагах видно, когда сценарий на них посмотрел.
func (f *fakeBooks) Now() time.Time {
	f.steps = append(f.steps, "clock")
	return time.Date(2027, 1, 17, 19, 0, 0, 0, time.UTC) // полночь 18 января в Алматы
}

type fixture struct {
	*app.Payments
	books       *fakeBooks
	alice, bob  uuid.UUID
	bank        uuid.UUID
	allPayments map[string]func(minor int64, currency, description string) (app.Receipt, error)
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
	}
	payments, err := app.NewPayments(books, books)
	if err != nil {
		t.Fatal(err)
	}
	return fixture{
		Payments: payments, books: books, alice: alice.ID, bob: bob.ID, bank: bank.ID,
		allPayments: map[string]func(int64, string, string) (app.Receipt, error){
			"пополнение": func(minor int64, currency, description string) (app.Receipt, error) {
				return payments.Deposit(t.Context(), app.Deposit{To: bob.ID, Amount: minor, Currency: currency, Description: description})
			},
			"перевод": func(minor int64, currency, description string) (app.Receipt, error) {
				return payments.Transfer(t.Context(), app.Transfer{
					From: alice.ID, To: bob.ID, Amount: minor, Currency: currency, Description: description,
				})
			},
		},
	}
}

func TestTransferLooksAtTheClockUnderTheLock(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	receipt, err := f.Transfer(t.Context(), app.Transfer{From: f.alice, To: f.bob, Amount: 400, Currency: "KZT", Description: "Обед"})
	if err != nil {
		t.Fatal(err)
	}

	if got := strings.Join(f.books.steps, " "); got != "begin lock clock post" {
		t.Errorf("steps = %q, the day must be chosen after the lock", got)
	}
	if receipt.BookingDate.String() != "2027-01-18" || receipt.FromBalanceAfter.Minor != 600 {
		t.Errorf("receipt = %+v", receipt)
	}
	p := f.books.posted[0]
	if p.Kind != domain.TransactionTransfer || p.Description != "Обед" ||
		p.From.AccountID != f.alice || p.To.AccountID != f.bob || p.To.Amount.Minor != 400 {
		t.Errorf("posting = %+v", p)
	}
}

func TestDepositComesFromTheBank(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	receipt, err := f.Deposit(t.Context(), app.Deposit{To: f.bob, Amount: 400, Currency: "KZT"})
	if err != nil {
		t.Fatal(err)
	}

	p := f.books.posted[0]
	if p.Kind != domain.TransactionDeposit || p.From.AccountID != f.bank || p.To.AccountID != f.bob {
		t.Errorf("posting = %+v", p)
	}
	if receipt.FromBalanceAfter != (domain.Money{}) {
		t.Errorf("the balance of the bank leaked: %+v", receipt)
	}
}

func TestPaymentsRejectBadInputWithoutTouchingTheDatabase(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                  string
		minor                 int64
		currency, description string
		want                  error
	}{
		{name: "нулевая сумма", minor: 0, currency: "KZT", want: domain.ErrInvalidAmount},
		{name: "отрицательная сумма", minor: -5, currency: "KZT", want: domain.ErrInvalidAmount},
		{name: "сумма выше предела", minor: domain.MaxAmount + 1, currency: "KZT", want: domain.ErrInvalidAmount},
		{name: "незнакомая валюта", minor: 1, currency: "GBP", want: domain.ErrUnsupportedCurrency},
		{name: "плохое описание", minor: 1, currency: "KZT", description: "a\nb", want: domain.ErrInvalidDescription},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			for name, pay := range f.allPayments {
				if _, err := pay(tt.minor, tt.currency, tt.description); !errors.Is(err, tt.want) {
					t.Errorf("%s: error = %v, want %v", name, err, tt.want)
				}
			}
			if len(f.books.steps) != 0 {
				t.Errorf("steps = %v, want none", f.books.steps)
			}
		})
	}

	t.Run("перевод самому себе", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		_, err := f.Transfer(t.Context(), app.Transfer{From: f.alice, To: f.alice, Amount: 1, Currency: "KZT"})
		if !errors.Is(err, domain.ErrSameAccount) || len(f.books.steps) != 0 {
			t.Errorf("error = %v, steps = %v", err, f.books.steps)
		}
	})
}

func TestBankAccountsAreOutOfReach(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	other := f.books.accounts[f.bank]
	other.ID = uuid.NewV7()
	f.books.accounts[other.ID] = other

	for name, pay := range map[string]func() (app.Receipt, error){
		"перевод со счёта банка": func() (app.Receipt, error) {
			return f.Transfer(t.Context(), app.Transfer{From: f.bank, To: f.bob, Amount: 1, Currency: "KZT"})
		},
		"перевод на счёт банка": func() (app.Receipt, error) {
			return f.Transfer(t.Context(), app.Transfer{From: f.alice, To: f.bank, Amount: 1, Currency: "KZT"})
		},
		"пополнение счёта банка": func() (app.Receipt, error) {
			return f.Deposit(t.Context(), app.Deposit{To: other.ID, Amount: 1, Currency: "KZT"})
		},
	} {
		if _, err := pay(); !errors.Is(err, domain.ErrAccountNotFound) {
			t.Errorf("%s: error = %v, want ErrAccountNotFound", name, err)
		}
	}
	if len(f.books.posted) != 0 {
		t.Errorf("posted = %+v, want nothing", f.books.posted)
	}
}

// Если COMMIT не прошёл, вызывающий не должен увидеть номер проводки.
func TestFailedCommitGivesNoReceipt(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.books.err = app.ErrUnavailable
	for name, pay := range f.allPayments {
		if receipt, err := pay(1, "KZT", ""); !errors.Is(err, app.ErrUnavailable) || receipt != (app.Receipt{}) {
			t.Errorf("%s: receipt = %+v, error = %v", name, receipt, err)
		}
	}
}
