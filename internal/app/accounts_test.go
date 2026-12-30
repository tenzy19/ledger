package app_test

import (
	"errors"
	"testing"
	"uuid"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
)

func TestOpen(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	if _, _, err := f.accounts.Open(t.Context(), key, "client-1", "KZT"); err != nil {
		t.Fatal(err)
	}

	want := domain.NewAccount{IBAN: "KZ629990000000001000", OwnerRef: "client-1", Currency: domain.KZT}
	if len(f.books.created) != 1 || f.books.created[0] != want {
		t.Errorf("created = %+v, want %+v", f.books.created, want)
	}
	if got := f.books.takeSteps(); got != "begin claim number create save" {
		t.Errorf("steps = %q", got)
	}
}

func TestOpenRejectsBadInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, owner, currency string
		want                  error
	}{
		{name: "пустой владелец", owner: "  ", currency: "KZT", want: domain.ErrInvalidOwner},
		{name: "незнакомая валюта", owner: "client-1", currency: "GBP", want: domain.ErrUnsupportedCurrency},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			_, _, err := f.accounts.Open(t.Context(), key, tt.owner, tt.currency)
			if !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
			// Неверный запрос не должен тратить ни номера, ни ключи.
			if got := f.books.takeSteps(); got != "" {
				t.Errorf("steps = %q, want none", got)
			}
		})
	}
}

func TestErrorsFromStoreSurviveWrapping(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.books.createErr = app.ErrUnavailable
	if _, _, err := f.accounts.Open(t.Context(), key, "client-1", "USD"); !errors.Is(err, app.ErrUnavailable) {
		t.Errorf("Open error = %v, want ErrUnavailable", err)
	}
	if _, err := f.accounts.Get(t.Context(), uuid.NewV7()); !errors.Is(err, domain.ErrAccountNotFound) {
		t.Errorf("Get error = %v, want ErrAccountNotFound", err)
	}
}
