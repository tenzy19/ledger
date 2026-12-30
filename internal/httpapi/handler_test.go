package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
	"github.com/tenzy19/ledger/internal/httpapi"
)

var account = domain.Account{
	ID:        uuid.MustParse("0199c1f2-7f0e-7cc3-9f5e-2f6a9b0d1c11"),
	IBAN:      "KZ629990000000001000",
	OwnerRef:  "client-1",
	Kind:      domain.KindClient,
	Status:    domain.StatusActive,
	Balance:   domain.Money{Minor: 1000, Currency: domain.KZT},
	Held:      domain.Money{Minor: 300, Currency: domain.KZT},
	CreatedAt: time.Date(2027, 1, 11, 6, 30, 0, 0, time.UTC),
}

// stubAccounts отвечает тем, что задал тест.
type stubAccounts struct {
	open func(key app.RequestKey, owner, currency string) (domain.Account, bool, error)
	get  func(ctx context.Context, id uuid.UUID) (domain.Account, error)
}

func (s stubAccounts) Open(_ context.Context, key app.RequestKey, owner, currency string) (domain.Account, bool, error) {
	return s.open(key, owner, currency)
}

func (s stubAccounts) Get(ctx context.Context, id uuid.UUID) (domain.Account, error) {
	return s.get(ctx, id)
}

func succeed() stubAccounts {
	return stubAccounts{
		open: func(app.RequestKey, string, string) (domain.Account, bool, error) { return account, false, nil },
		get:  func(context.Context, uuid.UUID) (domain.Account, error) { return account, nil },
	}
}

func fail(err error) stubAccounts {
	return stubAccounts{
		open: func(app.RequestKey, string, string) (domain.Account, bool, error) {
			return domain.Account{}, false, err
		},
		get: func(context.Context, uuid.UUID) (domain.Account, error) { return domain.Account{}, err },
	}
}

func handler(accounts httpapi.Accounts, logs *bytes.Buffer) http.Handler {
	logger := slog.New(slog.DiscardHandler)
	if logs != nil {
		logger = slog.New(httpapi.NewLogHandler(slog.NewJSONHandler(logs, nil)))
	}
	return httpapi.NewHandler(accounts, nil, httpapi.NewHealth(nil, logger), logger, time.Second)
}

// sentKey — под каким ключом request присылает запросы.
var sentKey = app.RequestKey{ClientID: "test", Key: "key-1"}

func request(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.Header.Set("X-Client-Id", sentKey.ClientID)
	r.Header.Set("Idempotency-Key", sentKey.Key)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func decodeBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return body
}

func TestOpenAccount(t *testing.T) {
	t.Parallel()

	var key app.RequestKey
	var owner, currency string
	stub := succeed()
	stub.open = func(k app.RequestKey, o, c string) (domain.Account, bool, error) {
		key, owner, currency = k, o, c
		return account, false, nil
	}
	var logs bytes.Buffer
	w := request(t, handler(stub, &logs), http.MethodPost, "/v1/accounts", `{"owner_ref":"client-1","currency":"KZT"}`)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	if key != sentKey || owner != "client-1" || currency != "KZT" {
		t.Errorf("Open(%+v, %q, %q)", key, owner, currency)
	}
	if got, want := w.Header().Get("Location"), "/v1/accounts/"+account.ID.String(); got != want {
		t.Errorf("Location = %q, want %q", got, want)
	}
	want := `{"id":"0199c1f2-7f0e-7cc3-9f5e-2f6a9b0d1c11","iban":"KZ629990000000001000","owner_ref":"client-1",` +
		`"currency":"KZT","status":"active","balance":1000,"held":300,"available":700,"created_at":"2027-01-11T06:30:00Z"}`
	if got := strings.TrimSpace(w.Body.String()); got != want {
		t.Errorf("body = %s\nwant %s", got, want)
	}

	// В логах номер счёта спрятан, а у записи есть номер запроса.
	if strings.Contains(logs.String(), string(account.IBAN)) || !strings.Contains(logs.String(), "KZ62************1000") {
		t.Errorf("IBAN is not masked in logs: %s", logs.String())
	}
	if !strings.Contains(logs.String(), `"request_id":"`+w.Header().Get("X-Request-Id")+`"`) {
		t.Errorf("no request_id in logs: %s", logs.String())
	}
}

func TestGetAccount(t *testing.T) {
	t.Parallel()

	w := request(t, handler(succeed(), nil), http.MethodGet, "/v1/accounts/"+account.ID.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	if got := decodeBody(t, w)["available"]; got != float64(700) {
		t.Errorf("available = %v", got)
	}
}

func TestErrors(t *testing.T) {
	t.Parallel()

	const body = `{"owner_ref":"client-1","currency":"KZT"}`
	path := "/v1/accounts/" + account.ID.String()

	tests := []struct {
		name         string
		accounts     stubAccounts
		method, path string
		body         string
		status       int
		code         string
	}{
		{name: "не JSON", method: "POST", path: "/v1/accounts", body: "owner", status: 400, code: "invalid_request"},
		{name: "пустое тело", method: "POST", path: "/v1/accounts", status: 400, code: "invalid_request"},
		{name: "незнакомое поле", method: "POST", path: "/v1/accounts", body: `{"owner":"x"}`, status: 400, code: "invalid_request"},
		{name: "поле в другом регистре", method: "POST", path: "/v1/accounts",
			body: `{"Owner_Ref":"client-1","currency":"KZT"}`, status: 400, code: "invalid_request"},
		{name: "поле повторяется", method: "POST", path: "/v1/accounts",
			body: `{"owner_ref":"client-1","currency":"KZT","currency":"USD"}`, status: 400, code: "invalid_request"},
		{name: "битый UTF-8", method: "POST", path: "/v1/accounts",
			body: "{\"owner_ref\":\"client\xff\",\"currency\":\"KZT\"}", status: 400, code: "invalid_request"},
		{name: "два объекта", method: "POST", path: "/v1/accounts", body: body + body, status: 400, code: "invalid_request"},
		{name: "слишком большое тело", method: "POST", path: "/v1/accounts",
			body: `{"owner_ref":"` + strings.Repeat("x", 70_000) + `"}`, status: 400, code: "invalid_request"},
		{name: "плохой владелец", accounts: fail(domain.ErrInvalidOwner), method: "POST", path: "/v1/accounts",
			body: body, status: 400, code: "invalid_request"},
		{name: "плохая валюта", accounts: fail(domain.ErrUnsupportedCurrency), method: "POST", path: "/v1/accounts",
			body: body, status: 400, code: "invalid_request"},
		{name: "id не UUID", method: "GET", path: "/v1/accounts/42", status: 400, code: "invalid_request"},
		{name: "нет счёта", accounts: fail(domain.ErrAccountNotFound), method: "GET", path: path,
			status: 404, code: "account_not_found"},
		{name: "база недоступна", accounts: fail(app.ErrUnavailable), method: "GET", path: path,
			status: 503, code: "try_again"},
		{name: "сбой внутри", accounts: fail(errors.New("SELECT secret FROM vault")), method: "GET", path: path,
			status: 500, code: "internal_error"},
		{name: "неизвестный путь", method: "GET", path: "/v2/accounts", status: 404, code: "not_found"},
		{name: "чужой метод", method: "DELETE", path: path, status: 405, code: "method_not_allowed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			accounts := tt.accounts
			if accounts.open == nil {
				accounts = succeed()
			}
			w := request(t, handler(accounts, nil), tt.method, tt.path, tt.body)

			if w.Code != tt.status {
				t.Fatalf("status = %d, want %d, body %s", w.Code, tt.status, w.Body)
			}
			if got := w.Header().Get("Content-Type"); got != "application/problem+json" {
				t.Errorf("Content-Type = %q", got)
			}
			problem := decodeBody(t, w)
			if problem["code"] != tt.code || problem["status"] != float64(tt.status) {
				t.Errorf("problem = %v", problem)
			}
			if problem["request_id"] != w.Header().Get("X-Request-Id") {
				t.Errorf("request_id = %v", problem["request_id"])
			}
			if strings.Contains(w.Body.String(), "secret") {
				t.Errorf("internal details leaked: %s", w.Body)
			}
		})
	}
}

func TestHeadersAreRequiredForChanges(t *testing.T) {
	t.Parallel()

	changes := map[string]string{
		"/v1/accounts":  `{"owner_ref":"client-1","currency":"KZT"}`,
		"/v1/deposits":  goodDeposit,
		"/v1/transfers": goodTransfer,
	}
	for _, tt := range []struct {
		name          string
		clients, keys []string
		code          string
	}{
		{name: "нет клиента", keys: []string{"k"}, code: "invalid_request"},
		{name: "пустой клиент", clients: []string{""}, keys: []string{"k"}, code: "invalid_request"},
		{name: "длинный клиент", clients: []string{strings.Repeat("x", 101)}, keys: []string{"k"}, code: "invalid_request"},
		{name: "два клиента", clients: []string{"a", "b"}, keys: []string{"k"}, code: "invalid_request"},
		{name: "нет ключа", clients: []string{"a"}, code: "idempotency_key_required"},
		{name: "пустой ключ", clients: []string{"a"}, keys: []string{""}, code: "idempotency_key_required"},
		{name: "длинный ключ", clients: []string{"a"}, keys: []string{strings.Repeat("k", 256)}, code: "invalid_request"},
		{name: "ключ не в ASCII", clients: []string{"a"}, keys: []string{"k\xff"}, code: "invalid_request"},
		{name: "два ключа", clients: []string{"a"}, keys: []string{"k", "l"}, code: "invalid_request"},
	} {
		for path, body := range changes {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
			r.Header["X-Client-Id"] = tt.clients
			r.Header["Idempotency-Key"] = tt.keys
			w := httptest.NewRecorder()
			payments := &stubPayments{}
			accounts := fail(errors.New("must not be called"))
			logger := slog.New(slog.DiscardHandler)
			httpapi.NewHandler(accounts, payments, httpapi.NewHealth(nil, logger), logger, time.Second).ServeHTTP(w, r)

			if w.Code != http.StatusBadRequest || decodeBody(t, w)["code"] != tt.code {
				t.Errorf("%s, %s: status = %d, body %s, want %s", tt.name, path, w.Code, w.Body, tt.code)
			}
			if len(payments.deposits)+len(payments.transfers) != 0 {
				t.Errorf("%s, %s: the payment was attempted", tt.name, path)
			}
		}
	}
}

// Повтор получает тот же ответ, а в логе видно, что деньги второй раз не двигались.
func TestReplayLooksTheSame(t *testing.T) {
	t.Parallel()

	for path, body := range map[string]string{
		"/v1/accounts":  `{"owner_ref":"client-1","currency":"KZT"}`,
		"/v1/deposits":  goodDeposit,
		"/v1/transfers": goodTransfer,
	} {
		var bodies []string
		for _, replayed := range []bool{false, true} {
			accounts := succeed()
			accounts.open = func(app.RequestKey, string, string) (domain.Account, bool, error) { return account, replayed, nil }
			payments := &stubPayments{receipt: app.Receipt{TransactionID: uuid.MustParse(transactionID)}, replayed: replayed}
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			h := httpapi.NewHandler(accounts, payments, httpapi.NewHealth(nil, logger), logger, time.Second)

			w := request(t, h, http.MethodPost, path, body)
			if w.Code != http.StatusCreated || !strings.Contains(logs.String(), fmt.Sprintf("replayed=%v", replayed)) {
				t.Errorf("%s: status = %d, logs = %s", path, w.Code, logs.String())
			}
			bodies = append(bodies, w.Header().Get("Location")+w.Body.String())
		}
		if bodies[0] != bodies[1] {
			t.Errorf("%s: first = %s, second = %s", path, bodies[0], bodies[1])
		}
	}
}

func TestPanicBecomesInternalError(t *testing.T) {
	t.Parallel()

	stub := succeed()
	stub.get = func(context.Context, uuid.UUID) (domain.Account, error) { panic("boom") }
	var logs bytes.Buffer
	w := request(t, handler(stub, &logs), http.MethodGet, "/v1/accounts/"+account.ID.String(), "")

	if w.Code != http.StatusInternalServerError || decodeBody(t, w)["code"] != "internal_error" {
		t.Errorf("status = %d, body %s", w.Code, w.Body)
	}
	if !strings.Contains(logs.String(), "handler panicked") {
		t.Errorf("panic is not logged: %s", logs.String())
	}
}

func TestClientThatLeftIsNotAFailure(t *testing.T) {
	t.Parallel()

	ctx, leave := context.WithCancel(t.Context())
	stub := succeed()
	stub.get = func(ctx context.Context, _ uuid.UUID) (domain.Account, error) {
		leave()
		<-ctx.Done()
		return domain.Account{}, ctx.Err()
	}
	var logs bytes.Buffer
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/accounts/"+account.ID.String(), nil)
	w := httptest.NewRecorder()
	handler(stub, &logs).ServeHTTP(w, r)

	if w.Body.Len() != 0 {
		t.Errorf("body = %s, want nothing", w.Body)
	}
	if !strings.Contains(logs.String(), `"status":499`) || strings.Contains(logs.String(), `"level":"ERROR"`) {
		t.Errorf("logs = %s, want status 499 without errors", logs.String())
	}
}

func TestRequestHasDeadline(t *testing.T) {
	t.Parallel()

	stub := succeed()
	stub.get = func(ctx context.Context, _ uuid.UUID) (domain.Account, error) {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > time.Second {
			t.Errorf("deadline = %v, %v", deadline, ok)
		}
		return account, nil
	}
	request(t, handler(stub, nil), http.MethodGet, "/v1/accounts/"+account.ID.String(), "")
}

func TestHealth(t *testing.T) {
	t.Parallel()

	var pingErr error
	logger := slog.New(slog.DiscardHandler)
	health := httpapi.NewHealth(func(context.Context) error { return pingErr }, logger)
	h := httpapi.NewHandler(succeed(), nil, health, logger, time.Second)
	status := func(path string) int {
		return request(t, h, http.MethodGet, path, "").Code
	}

	if status("/healthz") != 200 || status("/readyz") != 503 {
		t.Error("before start: want alive and not ready")
	}
	health.SetReady(true)
	if status("/readyz") != 200 {
		t.Error("started: want ready")
	}
	pingErr = errors.New("connection refused")
	if status("/healthz") != 200 || status("/readyz") != 503 {
		t.Error("database down: want alive and not ready")
	}
}
