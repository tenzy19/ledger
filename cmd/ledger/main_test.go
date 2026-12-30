package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tenzy19/ledger/internal/domain"
	"github.com/tenzy19/ledger/internal/postgres/pgtest"
)

const newAccount = `{"owner_ref":"client-1","currency":"KZT"}`

// runAsService превращает этот тестовый бинарник в сам сервис: так тест получает
// отдельный процесс, который можно убить.
const runAsService = "LEDGER_TEST_RUN_AS_SERVICE"

func TestMain(m *testing.M) {
	if os.Getenv(runAsService) != "" {
		os.Args = os.Args[:1]
		main()
		return
	}
	os.Exit(m.Run())
}

// Весь путь: миграции, запуск, счета и пополнение по HTTP, повтор, остановка посреди
// перевода.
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

	// Это соединение подготовит старый ключ, а потом задержит перевод.
	db, err := pgx.Connect(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.WithoutCancel(t.Context())) }()
	if _, err := db.Exec(t.Context(), `INSERT INTO idempotency_keys (client_id, key, request_hash, result, created_at)
		VALUES ('test', 'old', '', '{}', now() - interval '73 hours')`); err != nil {
		t.Fatal(err)
	}

	ctx, stop := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- run(ctx, logger, nil, getenv) }()
	eventually(t, "service is ready", func() bool {
		status, _, _, err := call(t.Context(), http.MethodGet, base+"/readyz", "", "")
		return err == nil && status == http.StatusOK
	})
	eventually(t, "worker deletes the old key", func() bool {
		var keys int
		err := db.QueryRow(t.Context(), `SELECT count(*) FROM idempotency_keys`).Scan(&keys)
		return err == nil && keys == 0
	})

	status, header, created, err := call(t.Context(), http.MethodPost, base+"/v1/accounts", "open-1", newAccount)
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

	status, _, read, err := call(t.Context(), http.MethodGet, base+header.Get("Location"), "", "")
	if err != nil || status != http.StatusOK || string(read) != string(created) {
		t.Errorf("read: status = %d, error = %v\nread    = %s\ncreated = %s", status, err, read, created)
	}

	_, header, _, err = call(t.Context(), http.MethodPost, base+"/v1/accounts", "open-2", newAccount)
	if err != nil {
		t.Fatal(err)
	}
	to := strings.TrimPrefix(header.Get("Location"), "/v1/accounts/")
	deposit := `{"to_account":"` + account.ID + `","amount":1000,"currency":"KZT"}`
	status, _, body, err := call(t.Context(), http.MethodPost, base+"/v1/deposits", "deposit-1", deposit)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("deposit: status = %d, error = %v, body %s", status, err, body)
	}
	// Повтор отличается только пробелами: ответ тот же, а денег на счёте не прибавится.
	status, _, repeated, err := call(t.Context(), http.MethodPost, base+"/v1/deposits", "deposit-1",
		strings.ReplaceAll(deposit, ",", " , "))
	if err != nil || status != http.StatusCreated || string(repeated) != string(body) {
		t.Errorf("repeat: status = %d, error = %v\nrepeat = %s\nfirst  = %s", status, err, repeated, body)
	}

	// Перевод ждёт блокировку в базе, и в это время сервис просят остановиться.
	if _, err := db.Exec(t.Context(), `BEGIN; LOCK TABLE accounts IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	inFlight := make(chan int, 1)
	go func() {
		status, _, _, err := call(t.Context(), http.MethodPost, base+"/v1/transfers", "transfer-1",
			`{"from_account":"`+account.ID+`","to_account":"`+to+`","amount":400,"currency":"KZT"}`)
		if err != nil {
			t.Errorf("transfer in flight: %v", err)
		}
		inFlight <- status
	}()
	eventually(t, "request waits for the lock", func() bool {
		var waiting bool
		err := db.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted)`).Scan(&waiting)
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
	if _, err := db.Exec(t.Context(), `COMMIT`); err != nil {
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
	err = db.QueryRow(t.Context(),
		`SELECT (SELECT balance FROM accounts WHERE id = $1), (SELECT balance FROM accounts WHERE id = $2)`,
		account.ID, to).Scan(&fromBalance, &toBalance)
	if err != nil || fromBalance != 600 || toBalance != 400 {
		t.Errorf("balances = %d and %d, error = %v, want 600 and 400", fromBalance, toBalance, err)
	}
}

// Сервис убивают посреди переводов. Часть клиентов осталась без ответа, хотя перевод
// мог пройти. Все повторяют свои запросы с теми же ключами, и каждый перевод должен
// оказаться в базе ровно один раз.
func TestKilledServiceDoesNotPayTwice(t *testing.T) {
	const requests, workers, killAfter, funds = 400, 16, 100, 1_000

	dbURL := pgtest.Start(t)
	addr := freeAddr(t)
	base := "http://" + addr
	env := map[string]string{"DATABASE_URL": dbURL, "HTTP_ADDR": addr}
	if err := run(t.Context(), newLogger(io.Discard), []string{"migrate"}, func(name string) string { return env[name] }); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	start := func() *exec.Cmd {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), os.Args[0]) //nolint:gosec // это сам тестовый бинарник
		cmd.Env = append(os.Environ(), runAsService+"=1", "DATABASE_URL="+dbURL, "HTTP_ADDR="+addr)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		eventually(t, "service is ready", func() bool {
			status, _, _, err := call(t.Context(), http.MethodGet, base+"/readyz", "", "")
			return err == nil && status == http.StatusOK
		})
		return cmd
	}

	victim := start()
	var ids [2]string
	for i := range ids {
		_, header, _, err := call(t.Context(), http.MethodPost, base+"/v1/accounts", "open-"+strconv.Itoa(i), newAccount)
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = strings.TrimPrefix(header.Get("Location"), "/v1/accounts/")
	}
	status, _, body, err := call(t.Context(), http.MethodPost, base+"/v1/deposits", "deposit",
		`{"to_account":"`+ids[0]+`","amount":`+strconv.Itoa(funds)+`,"currency":"KZT"}`)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("deposit: status = %d, error = %v, body %s", status, err, body)
	}

	// sendAll отправляет все переводы, каждый со своим ключом, и собирает ответы 201.
	sendAll := func(confirmed func()) map[int]string {
		jobs := make(chan int)
		answers := map[int]string{}
		var mu sync.Mutex
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				for i := range jobs {
					status, _, body, err := call(t.Context(), http.MethodPost, base+"/v1/transfers", "transfer-"+strconv.Itoa(i),
						`{"from_account":"`+ids[0]+`","to_account":"`+ids[1]+`","amount":1,"currency":"KZT"}`)
					if err != nil || status != http.StatusCreated {
						continue
					}
					mu.Lock()
					answers[i] = string(body)
					mu.Unlock()
					confirmed()
				}
			})
		}
		for i := range requests {
			jobs <- i
		}
		close(jobs)
		wg.Wait()
		return answers
	}

	enough := make(chan struct{}, requests)
	killed := make(chan struct{})
	go func() {
		defer close(killed)
		for range killAfter {
			<-enough
		}
		_ = victim.Process.Kill()
		_ = victim.Wait()
	}()
	before := sendAll(func() { enough <- struct{}{} })
	close(enough) // если ответов не набралось, ждать больше нечего
	<-killed
	if len(before) == requests {
		t.Fatal("the service answered everything before it was killed")
	}

	survivor := start()
	defer func() {
		_ = survivor.Process.Kill()
		_ = survivor.Wait()
	}()
	after := sendAll(func() {})
	if len(after) != requests {
		t.Errorf("answers after the restart = %d, want %d", len(after), requests)
	}
	for i, answer := range before {
		if after[i] != answer {
			t.Errorf("transfer %d: answer = %s, before the kill = %s", i, after[i], answer)
		}
	}

	conn, err := pgx.Connect(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(t.Context())) }()
	var transfers int
	var left, received int64
	err = conn.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM transactions WHERE kind = 'transfer'),
		(SELECT balance FROM accounts WHERE id = $1), (SELECT balance FROM accounts WHERE id = $2)`, ids[0], ids[1]).
		Scan(&transfers, &left, &received)
	if err != nil || transfers != requests || left != funds-requests || received != requests {
		t.Errorf("transfers = %d, balances = %d and %d, error = %v", transfers, left, received, err)
	}
	t.Logf("answered before the kill: %d of %d", len(before), requests)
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

// call отправляет запрос. Пустой ключ идемпотентности не передаётся.
func call(ctx context.Context, method, url, key, body string) (status int, header http.Header, response []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("X-Client-Id", "test")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	response, err = io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, response, err
}
