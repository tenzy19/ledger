package httpapi

import (
	"errors"
	"net/http"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
)

// problem — ответ на ошибку в формате RFC 9457 с постоянным машинным кодом.
type problem struct {
	status int
	code   string
	title  string
	detail string
}

func (p *problem) Error() string { return p.code }

var (
	errUnknownPath     = &problem{status: http.StatusNotFound, code: "not_found", title: "Unknown path"}
	errWrongMethod     = &problem{status: http.StatusMethodNotAllowed, code: "method_not_allowed", title: "Method not allowed"}
	errKeyRequired     = &problem{status: http.StatusBadRequest, code: "idempotency_key_required", title: "Idempotency-Key header is required"}
	errKeyReused       = &problem{status: http.StatusUnprocessableEntity, code: "idempotency_key_reused", title: "Idempotency key belongs to another request"}
	errAccountNotFound = &problem{status: http.StatusNotFound, code: "account_not_found", title: "Account not found"}
	errNotActive       = &problem{status: http.StatusUnprocessableEntity, code: "account_not_active", title: "Account is not active"}
	errCurrency        = &problem{status: http.StatusUnprocessableEntity, code: "currency_mismatch", title: "Currencies differ"}
	errNoFunds         = &problem{status: http.StatusUnprocessableEntity, code: "insufficient_funds", title: "Insufficient funds"}
	errTryAgain        = &problem{status: http.StatusServiceUnavailable, code: "try_again", title: "Try again later"}
	errInternal        = &problem{status: http.StatusInternalServerError, code: "internal_error", title: "Internal error"}
)

func invalidRequest(detail string) *problem {
	return &problem{status: http.StatusBadRequest, code: "invalid_request", title: "Invalid request", detail: detail}
}

// toProblem переводит ошибки сценариев в ответы. Всё незнакомое — это 500 без
// подробностей: они остаются в логе.
func toProblem(err error) *problem {
	var p *problem
	switch {
	case errors.As(err, &p):
		return p
	case errors.Is(err, app.ErrInvalidClientID):
		return invalidRequest("X-Client-Id header is required, at most 100 printable ASCII characters")
	case errors.Is(err, app.ErrKeyRequired):
		return errKeyRequired
	case errors.Is(err, app.ErrInvalidKey):
		return invalidRequest("Idempotency-Key header must be at most 255 printable ASCII characters")
	case errors.Is(err, app.ErrKeyReused):
		return errKeyReused
	case errors.Is(err, domain.ErrAccountNotFound):
		return errAccountNotFound
	case errors.Is(err, domain.ErrInvalidOwner):
		return invalidRequest("owner_ref must be 1 to 100 characters without control characters")
	case errors.Is(err, domain.ErrUnsupportedCurrency):
		return invalidRequest("currency must be KZT or USD")
	case errors.Is(err, domain.ErrInvalidAmount):
		return invalidRequest("amount must be from 1 to 1000000000000000 in minor units")
	case errors.Is(err, domain.ErrInvalidDescription):
		return invalidRequest("description must be at most 400 characters without control characters")
	case errors.Is(err, domain.ErrSameAccount):
		return invalidRequest("from_account and to_account must differ")
	case errors.Is(err, domain.ErrAccountNotActive):
		return errNotActive
	case errors.Is(err, domain.ErrCurrencyMismatch):
		return errCurrency
	case errors.Is(err, domain.ErrInsufficientFunds):
		return errNoFunds
	case errors.Is(err, app.ErrUnavailable):
		return errTryAgain
	}
	return errInternal
}

func (p *problem) write(w http.ResponseWriter, requestID string) {
	if p.status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "1")
	}
	writeJSON(w, p.status, "application/problem+json", struct {
		Type      string `json:"type"`
		Title     string `json:"title"`
		Status    int    `json:"status"`
		Code      string `json:"code"`
		Detail    string `json:"detail,omitempty"`
		RequestID string `json:"request_id"`
	}{"about:blank", p.title, p.status, p.code, p.detail, requestID})
}
