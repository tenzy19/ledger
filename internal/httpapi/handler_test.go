package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	open func(ctx context.Context, owner, currency string) (domain.Account, error)
	get  func(ctx context.Context, id uuid.UUID) (domain.Account, error)
}

func (s stubAccounts) Open(ctx context.Context, owner, currency string) (domain.Account, error) {
	return s.open(ctx, owner, currency)
}

func (s stubAccounts) Get(ctx context.Context, id uuid.UUID) (domain.Account, error) {
	return s.get(ctx, id)
}

func succeed() stubAccounts {
	return stubAccounts{
		open: func(context.Context, string, string) (domain.Account, error) { return account, nil },
		get:  func(context.Context, uuid.UUID) (domain.Account, error) { return account, nil },
	}
}

func fail(err error) stubAccounts {
	return stubAccounts{
		open: func(context.Context, string, string) (domain.Account, error) { return domain.Account{}, err },
		get:  func(context.Context, uuid.UUID) (domain.Account, error) { return domain.Account{}, err },
	}
}

func handler(accounts httpapi.Accounts, logs *bytes.Buffer) http.Handler {
	logger := slog.New(slog.DiscardHandler)
	if logs != nil {
		logger = slog.New(httpapi.NewLogHandler(slog.NewJSONHandler(logs, nil)))
	}
	return httpapi.NewHandler(accounts, nil, httpapi.NewHealth(nil, logger), logger, time.Second)
}

func request(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.Header.Set("X-Client-Id", "test")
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

	var owner, currency string
	stub := succeed()
	stub.open = func(_ context.Context, o, c string) (domain.Account, error) {
		owner, currency = o, c
		return account, nil
	}
	var logs bytes.Buffer
	w := request(t, handler(stub, &logs), http.MethodPost, "/v1/accounts", `{"owner_ref":"client-1","currency":"KZT"}`)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", w.Code, w.Body)
	}
	if owner != "client-1" || currency != "KZT" {
		t.Errorf("Open(%q, %q)", owner, currency)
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

func TestClientIDIsRequiredForChanges(t *testing.T) {
	t.Parallel()

	for name, id := range map[string]string{"нет заголовка": "", "слишком длинный": strings.Repeat("x", 101)} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/accounts",
			strings.NewReader(`{"owner_ref":"client-1","currency":"KZT"}`))
		r.Header.Set("X-Client-Id", id)
		w := httptest.NewRecorder()
		handler(fail(errors.New("must not be called")), nil).ServeHTTP(w, r)

		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d", name, w.Code)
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
