package app_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
)

func TestNewRequestKey(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name, client, key string
		want              error
	}{
		{name: "обычный", client: "corppay", key: "7d0f6d0c-0a38-4f0e-9a83-1c1f4d1c6b11"},
		{name: "самый длинный", client: strings.Repeat("c", 100), key: strings.Repeat("k", 255)},
		{name: "края ASCII", client: "a b", key: " ~"},
		{name: "нет клиента", key: "k", want: app.ErrInvalidClientID},
		{name: "длинный клиент", client: strings.Repeat("c", 101), key: "k", want: app.ErrInvalidClientID},
		// Такие байты PostgreSQL в text не примет, и вместо отказа вышел бы сбой.
		{name: "клиент не в UTF-8", client: "\xff", key: "k", want: app.ErrInvalidClientID},
		{name: "клиент с табуляцией", client: "a\tb", key: "k", want: app.ErrInvalidClientID},
		{name: "нет ключа", client: "c", want: app.ErrKeyRequired},
		{name: "длинный ключ", client: "c", key: strings.Repeat("k", 256), want: app.ErrInvalidKey},
		{name: "ключ не в UTF-8", client: "c", key: "k\xff", want: app.ErrInvalidKey},
		{name: "ключ не в ASCII", client: "c", key: "ключ", want: app.ErrInvalidKey},
		{name: "ключ с нулевым байтом", client: "c", key: "k\x00", want: app.ErrInvalidKey},
	} {
		got, err := app.NewRequestKey(tt.client, tt.key)
		want := app.RequestKey{ClientID: tt.client, Key: tt.key}
		if tt.want != nil {
			want = app.RequestKey{}
		}
		if !errors.Is(err, tt.want) || got != want {
			t.Errorf("%s: key = %+v, error = %v, want %v", tt.name, got, err, tt.want)
		}
	}
}

func TestRepeatReturnsTheSavedResult(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	for name, do := range map[string]func(app.RequestKey) (any, bool, error){
		"открытие счёта": func(k app.RequestKey) (any, bool, error) { return f.accounts.Open(t.Context(), k, "client-1", "USD") },
		"пополнение":     func(k app.RequestKey) (any, bool, error) { return f.Deposit(t.Context(), k, f.openingDeposit) },
		"перевод":        func(k app.RequestKey) (any, bool, error) { return f.Transfer(t.Context(), k, f.regularTransfer) },
	} {
		k := app.RequestKey{ClientID: "test", Key: name}
		first, replayed, err := do(k)
		if err != nil || replayed {
			t.Fatalf("%s: replayed = %v, error = %v", name, replayed, err)
		}
		f.books.takeSteps()

		second, replayed, err := do(k)
		if err != nil || !replayed || second != first {
			t.Errorf("%s: second = %+v, replayed = %v, error = %v\nfirst = %+v", name, second, replayed, err, first)
		}
		if got := f.books.takeSteps(); got != "begin claim" {
			t.Errorf("%s: steps = %q, want only the claim", name, got)
		}

		// Ключи разных клиентов не мешают друг другу.
		if other, replayed, err := do(app.RequestKey{ClientID: "other", Key: name}); err != nil || replayed || other == first {
			t.Errorf("%s, another client: %+v, replayed = %v, error = %v", name, other, replayed, err)
		}
	}
}

func TestKeyOfAnotherRequestIsRefused(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	if _, _, err := f.Transfer(t.Context(), key, f.regularTransfer); err != nil {
		t.Fatal(err)
	}

	for name, change := range map[string]func(*app.Transfer){
		"другой отправитель": func(tr *app.Transfer) { tr.From = f.bank },
		"другой получатель":  func(tr *app.Transfer) { tr.To = f.bank },
		"стороны наоборот":   func(tr *app.Transfer) { tr.From, tr.To = tr.To, tr.From },
		"другая сумма":       func(tr *app.Transfer) { tr.Amount++ },
		"другая валюта":      func(tr *app.Transfer) { tr.Currency = "USD" },
		"другое описание":    func(tr *app.Transfer) { tr.Description = "" },
	} {
		changed := f.regularTransfer
		change(&changed)
		if _, _, err := f.Transfer(t.Context(), key, changed); !errors.Is(err, app.ErrKeyReused) {
			t.Errorf("%s: error = %v, want ErrKeyReused", name, err)
		}
	}
	if _, _, err := f.Deposit(t.Context(), key, f.openingDeposit); !errors.Is(err, app.ErrKeyReused) {
		t.Errorf("deposit: error = %v, want ErrKeyReused", err)
	}
	if _, _, err := f.accounts.Open(t.Context(), key, "client-1", "KZT"); !errors.Is(err, app.ErrKeyReused) {
		t.Errorf("open: error = %v, want ErrKeyReused", err)
	}

	// Чужие запросы не испортили сохранённый ответ.
	if _, replayed, err := f.Transfer(t.Context(), key, f.regularTransfer); err != nil || !replayed || len(f.books.posted) != 1 {
		t.Errorf("replayed = %v, error = %v, postings = %d", replayed, err, len(f.books.posted))
	}
}

// Отказ освобождает ключ: когда деньги появятся, тот же запрос пройдёт.
func TestRefusalFreesTheKey(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	transfer := f.regularTransfer
	transfer.Amount = 1001
	if _, _, err := f.Transfer(t.Context(), key, transfer); !errors.Is(err, domain.ErrInsufficientFunds) {
		t.Fatalf("error = %v, want ErrInsufficientFunds", err)
	}

	alice := f.books.accounts[f.alice]
	alice.Balance.Minor = 1001
	f.books.accounts[f.alice] = alice
	if _, replayed, err := f.Transfer(t.Context(), key, transfer); err != nil || replayed {
		t.Errorf("replayed = %v, error = %v", replayed, err)
	}
}

// База отменила первую попытку, а до второй тот же запрос успел выполнить двойник.
// Ответить нужно его квитанцией, а не той, что откатилась.
func TestCanceledAttemptLeavesNoTrace(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	var twin app.Receipt
	f.books.canceled = func() {
		var err error
		if twin, _, err = f.Transfer(t.Context(), key, f.regularTransfer); err != nil {
			t.Error(err)
		}
	}
	receipt, replayed, err := f.Transfer(t.Context(), key, f.regularTransfer)
	if err != nil || !replayed || receipt != twin {
		t.Errorf("receipt = %+v, replayed = %v, error = %v\nwant %+v", receipt, replayed, err, twin)
	}

	// Наоборот: первая попытка нашла старый ключ, а к началу второй его удалили.
	f.books.canceled = func() { f.books.keys = map[app.RequestKey]app.SavedRequest{} }
	receipt, replayed, err = f.Transfer(t.Context(), key, f.regularTransfer)
	if err != nil || replayed || receipt.TransactionID == twin.TransactionID {
		t.Errorf("after the key is gone: receipt = %+v, replayed = %v, error = %v", receipt, replayed, err)
	}
}

// Ключи живут три дня и переживают обновление сервиса. Если вид записи изменится,
// повторы запросов, принятых прежней версией, сломаются.
func TestStoredFormatDoesNotChange(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	receipt, _, err := f.Transfer(t.Context(), key, f.regularTransfer)
	if err != nil {
		t.Fatal(err)
	}
	saved := f.books.keys[key]
	hash := sha256.Sum256([]byte("8:transfer36:" + f.alice.String() + "36:" + f.bob.String() + "3:4003:KZT8:Обед"))
	if !bytes.Equal(saved.Hash, hash[:]) {
		t.Errorf("hash = %x, want %x", saved.Hash, hash)
	}
	want := `{"transaction_id":"` + receipt.TransactionID.String() +
		`","booking_date":"2027-01-18","from_balance_after":{"minor":600,"currency":"KZT"}}`
	if string(saved.Result) != want {
		t.Errorf("receipt = %s\nwant %s", saved.Result, want)
	}

	opening := app.RequestKey{ClientID: "test", Key: "open"}
	account, _, err := f.accounts.Open(t.Context(), opening, "client-1", "KZT")
	if err != nil {
		t.Fatal(err)
	}
	want = `{"id":"` + account.ID.String() + `","iban":"KZ629990000000001000","owner_ref":"client-1",` +
		`"kind":"client","status":"active","balance":{"minor":0,"currency":"KZT"},"held":{"minor":0,"currency":"KZT"},` +
		`"allow_negative":false,"created_at":"2027-01-17T19:00:00.123456Z"}`
	if got := string(f.books.keys[opening].Result); got != want {
		t.Errorf("account = %s\nwant %s", got, want)
	}
}

// Ключ без итога появиться не может. Но если он есть, выдумывать ответ нельзя.
func TestKeyWithoutResultIsAFailure(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	if _, _, err := f.Transfer(t.Context(), key, f.regularTransfer); err != nil {
		t.Fatal(err)
	}
	f.books.keys[key] = app.SavedRequest{Hash: f.books.keys[key].Hash}
	if receipt, _, err := f.Transfer(t.Context(), key, f.regularTransfer); err == nil || receipt != (app.Receipt{}) {
		t.Errorf("receipt = %+v, error = %v, want an error", receipt, err)
	}
}
