package postgres_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
	"github.com/tenzy19/ledger/internal/postgres"
	"github.com/tenzy19/ledger/internal/postgres/pgtest"
	"github.com/tenzy19/ledger/migrations"
)

// Все проверки идут на одном контейнере и по очереди.
func TestStore(t *testing.T) {
	t.Parallel()

	url := pgtest.Start(t)
	pool := open(t, url)
	migrate(t, pool)
	accounts := app.NewAccounts(newStore(pool))

	t.Run("открытый счёт читается обратно", func(t *testing.T) {
		opened, _, err := accounts.Open(t.Context(), newKey(), "client-1", "KZT")
		if err != nil {
			t.Fatal(err)
		}
		read, err := accounts.Get(t.Context(), opened.ID)
		if err != nil {
			t.Fatal(err)
		}

		if read != opened {
			t.Errorf("read = %+v\nopened = %+v", read, opened)
		}
		if _, err := domain.ParseIBAN(string(read.IBAN)); err != nil {
			t.Errorf("IBAN %q: %v", read.IBAN, err)
		}
		zero := domain.Money{Currency: domain.KZT}
		if read.Balance != zero || read.Held != zero {
			t.Errorf("balance = %+v, held = %+v, want zero KZT", read.Balance, read.Held)
		}
		if read.Kind != domain.KindClient || read.Status != domain.StatusActive || read.OwnerRef != "client-1" {
			t.Errorf("account = %+v", read)
		}
		if time.Since(read.CreatedAt).Abs() > time.Minute {
			t.Errorf("created_at = %v", read.CreatedAt)
		}
	})

	t.Run("номера счетов не повторяются", func(t *testing.T) {
		const count = 50
		ibans := make(chan domain.IBAN, count)
		var wg sync.WaitGroup
		for range count {
			wg.Go(func() {
				account, _, err := accounts.Open(t.Context(), newKey(), "client-2", "USD")
				if err != nil {
					t.Error(err)
					return
				}
				ibans <- account.IBAN
			})
		}
		wg.Wait()
		close(ibans)

		seen := map[domain.IBAN]bool{}
		for iban := range ibans {
			seen[iban] = true
		}
		if len(seen) != count {
			t.Errorf("unique IBANs = %d, want %d", len(seen), count)
		}
	})

	t.Run("неизвестный счёт", func(t *testing.T) {
		if _, err := accounts.Get(t.Context(), uuid.NewV7()); !errors.Is(err, domain.ErrAccountNotFound) {
			t.Errorf("error = %v, want ErrAccountNotFound", err)
		}
	})

	t.Run("счета банка заведены миграцией", func(t *testing.T) {
		for currency, number := range map[domain.Currency]int64{domain.KZT: 1, domain.USD: 2} {
			want, err := domain.NewIBAN(number)
			if err != nil {
				t.Fatal(err)
			}
			var iban domain.IBAN
			var negative bool
			err = pool.QueryRow(t.Context(),
				`SELECT iban, allow_negative FROM accounts WHERE kind = 'system' AND currency = $1`, currency).
				Scan(&iban, &negative)
			if err != nil || iban != want || !negative {
				t.Errorf("%s: iban = %q, allow_negative = %v, error = %v, want %q", currency, iban, negative, err, want)
			}
		}
	})

	t.Run("база сама не даёт испортить счета", func(t *testing.T) {
		const insert = `INSERT INTO accounts (iban, owner_ref, kind, currency, balance, held, allow_negative)
			VALUES ($1, 'x', $2, $3, $4, $5, $6)`
		const checkViolation, uniqueViolation = "23514", "23505"

		tests := []struct {
			name          string
			kind          string
			currency      string
			balance, held int64
			negative      bool
			code          string
		}{
			{name: "клиент в минусе", kind: "client", currency: "KZT", balance: -1, code: checkViolation},
			{name: "резерв больше баланса", kind: "client", currency: "KZT", balance: 1, held: 2, code: checkViolation},
			{name: "отрицательный резерв", kind: "client", currency: "KZT", held: -1, code: checkViolation},
			{name: "клиенту разрешён минус", kind: "client", currency: "KZT", negative: true, code: checkViolation},
			{name: "второй счёт банка в валюте", kind: "system", currency: "KZT", negative: true, code: uniqueViolation},
		}
		for i, tt := range tests {
			iban, err := domain.NewIBAN(int64(500 + i))
			if err != nil {
				t.Fatal(err)
			}
			_, err = pool.Exec(t.Context(), insert, iban, tt.kind, tt.currency, tt.balance, tt.held, tt.negative)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != tt.code {
				t.Errorf("%s: error = %v, want SQLSTATE %s", tt.name, err, tt.code)
			}
		}
	})

	t.Run("вышедший срок считается временной ошибкой", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		if _, err := accounts.Get(ctx, uuid.NewV7()); !errors.Is(err, app.ErrUnavailable) {
			t.Errorf("error = %v, want ErrUnavailable", err)
		}
	})

	t.Run("прерванный сервером запрос считается временной ошибкой", func(t *testing.T) {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		if _, err := tx.Exec(t.Context(), `LOCK TABLE accounts IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}

		// Чтение ждёт блокировку, пока сервер не прервёт его по statement_timeout.
		impatient := newStore(open(t, url+"&statement_timeout=100"))
		if _, err := impatient.Account(t.Context(), uuid.NewV7()); !errors.Is(err, app.ErrUnavailable) {
			t.Errorf("error = %v, want ErrUnavailable", err)
		}
	})

	t.Run("нарушение ограничения не предлагает повторить", func(t *testing.T) {
		taken := domain.NewAccount{IBAN: "KZ699990000000000001", OwnerRef: "x", Currency: domain.KZT}
		err := newStore(pool).InTx(t.Context(), func(tx app.Tx) error {
			_, err := tx.CreateAccount(t.Context(), taken)
			return err
		})
		if err == nil || errors.Is(err, app.ErrUnavailable) {
			t.Errorf("error = %v, want a permanent error", err)
		}
	})

	// Проверки ниже меняют схему, поэтому идут последними.
	t.Run("миграции откатываются и применяются заново", func(t *testing.T) {
		migrate(t, pool) // повтор ничего не меняет

		db := stdlib.OpenDBFromPool(pool)
		t.Cleanup(func() { _ = db.Close() })
		provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := provider.DownTo(t.Context(), 0); err != nil {
			t.Fatalf("down: %v", err)
		}
		migrate(t, pool)
	})
}

func TestUnreachableDatabaseIsUnavailable(t *testing.T) {
	t.Parallel()

	// Порт 1 никто не слушает.
	pool := open(t, "postgres://ledger:ledger@127.0.0.1:1/ledger?sslmode=disable&connect_timeout=2")
	store := newStore(pool)
	if _, _, err := app.NewAccounts(store).Open(t.Context(), newKey(), "client-1", "KZT"); !errors.Is(err, app.ErrUnavailable) {
		t.Errorf("open: error = %v, want ErrUnavailable", err)
	}
	if _, err := store.DeleteKeys(t.Context(), time.Hour, 1); !errors.Is(err, app.ErrUnavailable) {
		t.Errorf("delete keys: error = %v, want ErrUnavailable", err)
	}
}

func newStore(pool *pgxpool.Pool) *postgres.Store {
	return postgres.NewStore(pool, slog.New(slog.DiscardHandler))
}

func open(t *testing.T, url string) *pgxpool.Pool {
	t.Helper()
	pool, err := postgres.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func migrate(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if err := postgres.Migrate(t.Context(), pool, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
}
