package app_test

import (
	"errors"
	"testing"
	"uuid"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
)

func TestTransferUsesTheDayOfTheLock(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	receipt, replayed, err := f.Transfer(t.Context(), key, f.regularTransfer)
	if err != nil {
		t.Fatal(err)
	}

	if got := f.books.takeSteps(); got != "begin claim lock post save" {
		t.Errorf("steps = %q", got)
	}
	if replayed || receipt.BookingDate.String() != "2027-01-18" || receipt.FromBalanceAfter.Minor != 600 {
		t.Errorf("receipt = %+v, replayed = %v", receipt, replayed)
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
	receipt, _, err := f.Deposit(t.Context(), key, f.openingDeposit)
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
			_, _, err := f.Deposit(t.Context(), key,
				app.Deposit{To: f.bob, Amount: tt.minor, Currency: tt.currency, Description: tt.description})
			if !errors.Is(err, tt.want) {
				t.Errorf("deposit: error = %v, want %v", err, tt.want)
			}
			_, _, err = f.Transfer(t.Context(), key,
				app.Transfer{From: f.alice, To: f.bob, Amount: tt.minor, Currency: tt.currency, Description: tt.description})
			if !errors.Is(err, tt.want) {
				t.Errorf("transfer: error = %v, want %v", err, tt.want)
			}
			if got := f.books.takeSteps(); got != "" {
				t.Errorf("steps = %q, want none", got)
			}
		})
	}

	t.Run("перевод самому себе", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		_, _, err := f.Transfer(t.Context(), key, app.Transfer{From: f.alice, To: f.alice, Amount: 1, Currency: "KZT"})
		if got := f.books.takeSteps(); !errors.Is(err, domain.ErrSameAccount) || got != "" {
			t.Errorf("error = %v, steps = %q", err, got)
		}
	})
}

func TestBankAccountsAreOutOfReach(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	other := f.books.accounts[f.bank]
	other.ID = uuid.NewV7()
	f.books.accounts[other.ID] = other

	for name, pay := range map[string]func() error{
		"перевод со счёта банка": func() error {
			_, _, err := f.Transfer(t.Context(), key, app.Transfer{From: f.bank, To: f.bob, Amount: 1, Currency: "KZT"})
			return err
		},
		"перевод на счёт банка": func() error {
			_, _, err := f.Transfer(t.Context(), key, app.Transfer{From: f.alice, To: f.bank, Amount: 1, Currency: "KZT"})
			return err
		},
		"пополнение счёта банка": func() error {
			_, _, err := f.Deposit(t.Context(), key, app.Deposit{To: other.ID, Amount: 1, Currency: "KZT"})
			return err
		},
	} {
		if err := pay(); !errors.Is(err, domain.ErrAccountNotFound) {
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
	f.books.commitErr = app.ErrUnavailable
	receipt, replayed, err := f.Transfer(t.Context(), key, f.regularTransfer)
	if !errors.Is(err, app.ErrUnavailable) || replayed || receipt != (app.Receipt{}) {
		t.Errorf("receipt = %+v, replayed = %v, error = %v", receipt, replayed, err)
	}
}
