package app_test

import (
	"context"
	"errors"
	"testing"
	"uuid"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
)

// fakeStore запоминает, что у него просили.
type fakeStore struct {
	numbersTaken int
	created      []domain.NewAccount
	numberErr    error
	createErr    error
}

func (f *fakeStore) NextAccountNumber(context.Context) (int64, error) {
	if f.numberErr != nil {
		return 0, f.numberErr
	}
	f.numbersTaken++
	return 999 + int64(f.numbersTaken), nil
}

func (f *fakeStore) CreateAccount(_ context.Context, a domain.NewAccount) (domain.Account, error) {
	if f.createErr != nil {
		return domain.Account{}, f.createErr
	}
	f.created = append(f.created, a)
	return domain.Account{ID: uuid.NewV7(), IBAN: a.IBAN, OwnerRef: a.OwnerRef}, nil
}

func (f *fakeStore) Account(context.Context, uuid.UUID) (domain.Account, error) {
	return domain.Account{}, domain.ErrAccountNotFound
}

func TestOpen(t *testing.T) {
	t.Parallel()

	store := &fakeStore{}
	if _, err := app.NewAccounts(store).Open(t.Context(), "client-1", "KZT"); err != nil {
		t.Fatal(err)
	}

	want := domain.NewAccount{IBAN: "KZ629990000000001000", OwnerRef: "client-1", Currency: domain.KZT}
	if len(store.created) != 1 || store.created[0] != want {
		t.Errorf("created = %+v, want %+v", store.created, want)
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
			store := &fakeStore{}
			_, err := app.NewAccounts(store).Open(t.Context(), tt.owner, tt.currency)
			if !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
			// Неверный запрос не должен тратить номера.
			if store.numbersTaken != 0 {
				t.Errorf("numbers taken = %d, want 0", store.numbersTaken)
			}
		})
	}
}

func TestErrorsFromStoreSurviveWrapping(t *testing.T) {
	t.Parallel()

	for name, store := range map[string]*fakeStore{
		"номер":   {numberErr: app.ErrUnavailable},
		"вставка": {createErr: app.ErrUnavailable},
	} {
		if _, err := app.NewAccounts(store).Open(t.Context(), "client-1", "USD"); !errors.Is(err, app.ErrUnavailable) {
			t.Errorf("%s: error = %v, want ErrUnavailable", name, err)
		}
	}
	if _, err := app.NewAccounts(&fakeStore{}).Get(t.Context(), uuid.NewV7()); !errors.Is(err, domain.ErrAccountNotFound) {
		t.Errorf("Get error = %v, want ErrAccountNotFound", err)
	}
}
