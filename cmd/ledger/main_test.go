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

	"github.com/tenzy19/ledger/internal/domain"
	"github.com/tenzy19/ledger/internal/postgres/pgtest"
)

// Весь путь: миграции, запуск, открытие счёта по HTTP и остановка.
func TestServiceEndToEnd(t *testing.T) {
	url := pgtest.Start(t)
	addr := freeAddr(t)
	env := map[string]string{"DATABASE_URL": url, "HTTP_ADDR": addr}
	getenv := func(name string) string { return env[name] }
	logger := newLogger(io.Discard)

	if err := run(t.Context(), logger, []string{"migrate"}, getenv); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	ctx, stop := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- run(ctx, logger, nil, getenv) }()
	waitReady(t, "http://"+addr+"/readyz")

	var opened struct {
		ID   string `json:"id"`
		IBAN string `json:"iban"`
	}
	location := call(t, http.MethodPost, "http://"+addr+"/v1/accounts",
		`{"owner_ref":"client-1","currency":"KZT"}`, http.StatusCreated, &opened)
	if _, err := domain.ParseIBAN(opened.IBAN); err != nil {
		t.Errorf("IBAN %q: %v", opened.IBAN, err)
	}

	read := opened
	read.ID, read.IBAN = "", ""
	call(t, http.MethodGet, "http://"+addr+location, "", http.StatusOK, &read)
	if read != opened {
		t.Errorf("read = %+v, opened = %+v", read, opened)
	}

	stop()
	select {
	case err := <-stopped:
		if err != nil {
			t.Errorf("run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("service did not stop")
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

func waitReady(t *testing.T, url string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("service is not ready: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func call(t *testing.T, method, url, body string, status int, into any) (location string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Client-Id", "test")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != status {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s %s: status = %d, body %s", method, url, resp.StatusCode, b)
	}
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		t.Fatal(err)
	}
	return resp.Header.Get("Location")
}
