package httpapi_test

import (
	"bytes"
	"context"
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

const (
	fromID        = "0199c1f2-7f0e-7cc3-9f5e-2f6a9b0d1ca1"
	toID          = "0199c1f2-7f0e-7cc3-9f5e-2f6a9b0d1cb2"
	transactionID = "0199c1f2-7f0e-7cc3-9f5e-2f6a9b0d1cc3"

	goodDeposit  = `{"to_account":"` + toID + `","amount":150000,"currency":"KZT","description":"Касса"}`
	goodTransfer = `{"from_account":"` + fromID + `","to_account":"` + toID + `","amount":150000,"currency":"KZT","description":"Перевод"}`
)

// stubPayments запоминает запросы и отвечает тем, что задал тест.
type stubPayments struct {
	receipt   app.Receipt
	err       error
	deposits  []app.Deposit
	transfers []app.Transfer
}

func (s *stubPayments) Deposit(_ context.Context, d app.Deposit) (app.Receipt, error) {
	s.deposits = append(s.deposits, d)
	return s.receipt, s.err
}

func (s *stubPayments) Transfer(_ context.Context, t app.Transfer) (app.Receipt, error) {
	s.transfers = append(s.transfers, t)
	return s.receipt, s.err
}

func paymentsHandler(payments httpapi.Payments, logs *bytes.Buffer) http.Handler {
	logger := slog.New(slog.DiscardHandler)
	if logs != nil {
		logger = slog.New(httpapi.NewLogHandler(slog.NewJSONHandler(logs, nil)))
	}
	return httpapi.NewHandler(succeed(), payments, httpapi.NewHealth(nil, logger), logger, time.Second)
}

func TestTransfer(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		left int64
		body string
	}{
		"обычный перевод": {left: 850_000, body: `"from_balance_after":850000`},
		// Ноль — тоже ответ: поле не должно пропасть.
		"счёт опустел": {left: 0, body: `"from_balance_after":0`},
	} {
		stub := &stubPayments{receipt: app.Receipt{
			TransactionID:    uuid.MustParse(transactionID),
			BookingDate:      domain.Date{Year: 2027, Month: 1, Day: 18},
			FromBalanceAfter: domain.Money{Minor: tt.left, Currency: domain.KZT},
		}}
		var logs bytes.Buffer
		w := request(t, paymentsHandler(stub, &logs), http.MethodPost, "/v1/transfers", goodTransfer)

		want := `{"transaction_id":"` + transactionID + `","booking_date":"2027-01-18",` + tt.body + `}`
		if got := strings.TrimSpace(w.Body.String()); w.Code != http.StatusCreated || got != want {
			t.Errorf("%s: status = %d, body = %s\nwant %s", name, w.Code, got, want)
		}
		asked := app.Transfer{
			From: uuid.MustParse(fromID), To: uuid.MustParse(toID), Amount: 150_000, Currency: "KZT", Description: "Перевод",
		}
		if len(stub.transfers) != 1 || stub.transfers[0] != asked {
			t.Errorf("%s: asked for %+v", name, stub.transfers)
		}
		if !strings.Contains(logs.String(), `"transaction_id":"`+transactionID+`"`) {
			t.Errorf("%s: no transaction_id in logs: %s", name, logs.String())
		}
	}
}

func TestDeposit(t *testing.T) {
	t.Parallel()

	stub := &stubPayments{receipt: app.Receipt{
		TransactionID: uuid.MustParse(transactionID), BookingDate: domain.Date{Year: 2027, Month: 1, Day: 18},
	}}
	w := request(t, paymentsHandler(stub, nil), http.MethodPost, "/v1/deposits", goodDeposit)

	want := `{"transaction_id":"` + transactionID + `","booking_date":"2027-01-18"}`
	if got := strings.TrimSpace(w.Body.String()); w.Code != http.StatusCreated || got != want {
		t.Errorf("status = %d, body = %s\nwant %s", w.Code, got, want)
	}
	asked := app.Deposit{To: uuid.MustParse(toID), Amount: 150_000, Currency: "KZT", Description: "Касса"}
	if len(stub.deposits) != 1 || stub.deposits[0] != asked {
		t.Errorf("asked for %+v", stub.deposits)
	}
}

func TestPaymentRefusals(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		err    error
		status int
		code   string
	}{
		{domain.ErrInvalidAmount, 400, "invalid_request"},
		{domain.ErrInvalidDescription, 400, "invalid_request"},
		{domain.ErrSameAccount, 400, "invalid_request"},
		{domain.ErrUnsupportedCurrency, 400, "invalid_request"},
		{domain.ErrAccountNotFound, 404, "account_not_found"},
		{domain.ErrAccountNotActive, 422, "account_not_active"},
		{domain.ErrCurrencyMismatch, 422, "currency_mismatch"},
		{domain.ErrInsufficientFunds, 422, "insufficient_funds"},
		{app.ErrUnavailable, 503, "try_again"},
		{domain.ErrOverflow, 500, "internal_error"},
	} {
		var logs bytes.Buffer
		h := paymentsHandler(&stubPayments{err: errors.Join(errors.New("context"), tt.err)}, &logs)
		for path, body := range map[string]string{"/v1/deposits": goodDeposit, "/v1/transfers": goodTransfer} {
			w := request(t, h, http.MethodPost, path, body)
			if w.Code != tt.status || decodeBody(t, w)["code"] != tt.code {
				t.Errorf("%s, %v: status = %d, body %s", path, tt.err, w.Code, w.Body)
			}
		}
		// По логу должно быть видно, чем закончился запрос.
		if got := strings.Count(logs.String(), `"code":"`+tt.code+`"`); got != 2 {
			t.Errorf("%v: code is logged %d times, want 2: %s", tt.err, got, logs.String())
		}
	}
}

func TestPaymentsRejectAmbiguousBodies(t *testing.T) {
	t.Parallel()

	replace := func(old, replacement string) string { return strings.Replace(goodTransfer, old, replacement, 1) }
	for name, body := range map[string]string{
		"дробная сумма":            replace("150000", "1500.5"),
		"целая сумма с точкой":     replace("150000", "150000.0"),
		"сумма строкой":            replace("150000", `"150000"`),
		"сумма не влезает в int64": replace("150000", "9223372036854775808"),
		"две суммы":                replace("150000", `150000,"amount":1`),
		"незнакомое поле":          replace("150000", `150000,"fee":1`),
		"отправитель не UUID":      replace(fromID, "42"),
		"получатель не UUID":       replace(toID, ""),
	} {
		stub := &stubPayments{}
		w := request(t, paymentsHandler(stub, nil), http.MethodPost, "/v1/transfers", body)
		if w.Code != http.StatusBadRequest || decodeBody(t, w)["code"] != "invalid_request" {
			t.Errorf("%s: status = %d, body %s", name, w.Code, w.Body)
		}
		if len(stub.transfers) != 0 {
			t.Errorf("%s: the transfer was attempted", name)
		}
	}

	w := request(t, paymentsHandler(&stubPayments{}, nil), http.MethodPost, "/v1/deposits", strings.Replace(goodDeposit, toID, "42", 1))
	if w.Code != http.StatusBadRequest {
		t.Errorf("deposit to a bad UUID: status = %d", w.Code)
	}
}

func TestClientIDIsRequiredForPayments(t *testing.T) {
	t.Parallel()

	stub := &stubPayments{}
	for path, body := range map[string]string{"/v1/deposits": goodDeposit, "/v1/transfers": goodTransfer} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		paymentsHandler(stub, nil).ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d", path, w.Code)
		}
	}
	if len(stub.deposits)+len(stub.transfers) != 0 {
		t.Error("a payment without X-Client-Id was attempted")
	}
}
