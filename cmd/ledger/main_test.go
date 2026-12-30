package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tenzy19/ledger/internal/domain"
	"github.com/tenzy19/ledger/internal/postgres/pgtest"
)

const newAccount = `{"owner_ref":"client-1","currency":"KZT"}`

// Весь путь: миграции, запуск, счета и пополнение по HTTP, остановка посреди перевода.
func TestServiceEndToEnd(t *testing.T) {
	dbURL := pgtest.Start(t)
	addr := freeAddr(t)
	base := "http://" + addr
	env := map[string]string{"DATABASE_URL": dbURL, "HTTP_ADDR": addr}
	getenv := func(name string) string { return env[name] }
	logger := newLogger(io.Discard)

	if err := run(t.Context(), logger, []string{"migrate"}, getenv); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	ctx, stop := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- run(ctx, logger, nil, getenv) }()
	eventually(t, "service is ready", func() bool {
		status, _, _, err := call(t.Context(), http.MethodGet, base+"/readyz", "")
		return err == nil && status == http.StatusOK
	})

	status, header, created, err := call(t.Context(), http.MethodPost, base+"/v1/accounts", newAccount)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("open: status = %d, error = %v, body %s", status, err, created)
	}
	var account struct {
		ID   string `json:"id"`
		IBAN string `json:"iban"`
	}
	if err := json.Unmarshal(created, &account); err != nil {
		t.Fatal(err)
	}
	if _, err := domain.ParseIBAN(account.IBAN); err != nil {
		t.Errorf("IBAN %q: %v", account.IBAN, err)
	}

	status, _, read, err := call(t.Context(), http.MethodGet, base+header.Get("Location"), "")
	if err != nil || status != http.StatusOK || string(read) != string(created) {
		t.Errorf("read: status = %d, error = %v\nread    = %s\ncreated = %s", status, err, read, created)
	}

	_, header, _, err = call(t.Context(), http.MethodPost, base+"/v1/accounts", newAccount)
	if err != nil {
		t.Fatal(err)
	}
	to := strings.TrimPrefix(header.Get("Location"), "/v1/accounts/")
	status, _, body, err := call(t.Context(), http.MethodPost, base+"/v1/deposits",
		`{"to_account":"`+account.ID+`","amount":1000,"currency":"KZT"}`)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("deposit: status = %d, error = %v, body %s", status, err, body)
	}

	// Перевод ждёт блокировку в базе, и в это время сервис просят остановиться.
	locker, err := pgx.Connect(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Close(context.WithoutCancel(t.Context())) }()
	if _, err := locker.Exec(t.Context(), `BEGIN; LOCK TABLE accounts IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	inFlight := make(chan int, 1)
	go func() {
		status, _, _, err := call(t.Context(), http.MethodPost, base+"/v1/transfers",
			`{"from_account":"`+account.ID+`","to_account":"`+to+`","amount":400,"currency":"KZT"}`)
		if err != nil {
			t.Errorf("transfer in flight: %v", err)
		}
		inFlight <- status
	}()
	eventually(t, "request waits for the lock", func() bool {
		var waiting bool
		err := locker.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted)`).Scan(&waiting)
		return err == nil && waiting
	})

	stop()
	eventually(t, "port is closed", func() bool {
		conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", addr)
		if err == nil {
			_ = conn.Close()
		}
		return err != nil
	})
	select {
	case err := <-stopped:
		t.Fatalf("service stopped before the request finished: %v", err)
	default:
	}
	if _, err := locker.Exec(t.Context(), `COMMIT`); err != nil {
		t.Fatal(err)
	}

	if status := <-inFlight; status != http.StatusCreated {
		t.Errorf("transfer in flight: status = %d, want 201", status)
	}
	select {
	case err := <-stopped:
		if err != nil {
			t.Errorf("run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("service did not stop")
	}

	// Обещанный клиенту перевод действительно в базе.
	var fromBalance, toBalance int64
	err = locker.QueryRow(t.Context(),
		`SELECT (SELECT balance FROM accounts WHERE id = $1), (SELECT balance FROM accounts WHERE id = $2)`,
		account.ID, to).Scan(&fromBalance, &toBalance)
	if err != nil || fromBalance != 600 || toBalance != 400 {
		t.Errorf("balances = %d and %d, error = %v, want 600 and 400", fromBalance, toBalance, err)
	}
}

func TestRunRejectsBadCommandLine(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	noEnv := func(string) string { return "" }
	for name, args := range map[string][]string{
		"незнакомая команда": {"drop"},
		"лишний аргумент":    {"migrate", "down"},
		"нет DATABASE_URL":   {"serve"},
	} {
		if err := run(t.Context(), logger, args, noEnv); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

// freeAddr находит свободный порт на этой машине.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(4 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited too long: %s", what)
		}
	}
}

func call(ctx context.Context, method, url, body string) (status int, header http.Header, response []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("X-Client-Id", "test")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	response, err = io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, response, err
}
