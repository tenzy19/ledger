// Package httpapi — REST API сервиса.
package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"
	"uuid"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
)

// Accounts — сценарии со счетами, которые нужны обработчикам.
type Accounts interface {
	Open(ctx context.Context, key app.RequestKey, ownerRef, currency string) (account domain.Account, replayed bool, err error)
	Get(ctx context.Context, id uuid.UUID) (domain.Account, error)
}

// Payments — сценарии с деньгами, которые нужны обработчикам.
type Payments interface {
	Deposit(ctx context.Context, key app.RequestKey, d app.Deposit) (receipt app.Receipt, replayed bool, err error)
	Transfer(ctx context.Context, key app.RequestKey, t app.Transfer) (receipt app.Receipt, replayed bool, err error)
}

// pingTimeout — сколько ждать ответа базы на проверку готовности.
const pingTimeout = 2 * time.Second

// Health отвечает на проверки живости и готовности.
type Health struct {
	ready  atomic.Bool
	ping   func(context.Context) error
	logger *slog.Logger
}

// NewHealth создаёт проверки. ping говорит, доступна ли база. Пока не вызван
// SetReady(true), сервис считается не готовым.
func NewHealth(ping func(context.Context) error, logger *slog.Logger) *Health {
	return &Health{ping: ping, logger: logger}
}

// SetReady меняет готовность. Безопасно вызывать из разных горутин.
func (h *Health) SetReady(ready bool) {
	h.ready.Store(ready)
}

// healthz отвечает, что процесс жив. Базу не проверяет: перезапуск сервиса не
// починит упавшую базу.
func healthz(w http.ResponseWriter, _ *http.Request) {
	writeStatus(w, http.StatusOK, "ok")
}

// readyz отвечает, можно ли присылать запросы.
func (h *Health) readyz(w http.ResponseWriter, r *http.Request) {
	if !h.ready.Load() {
		writeStatus(w, http.StatusServiceUnavailable, "not ready")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pingTimeout)
	defer cancel()
	if err := h.ping(ctx); err != nil {
		h.logger.WarnContext(ctx, "database is unavailable", "error", err)
		writeStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	writeStatus(w, http.StatusOK, "ok")
}

func writeStatus(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	// Ошибка записи означает, что клиент уже ушёл. Делать с ней нечего.
	_, _ = io.WriteString(w, text+"\n")
}

type api struct {
	accounts Accounts
	payments Payments
	logger   *slog.Logger
	timeout  time.Duration
}

// NewHandler собирает маршруты сервиса. requestTimeout ограничивает работу над
// одним запросом вместе с запросами в базу.
func NewHandler(
	accounts Accounts, payments Payments, health *Health, logger *slog.Logger, requestTimeout time.Duration,
) http.Handler {
	a := &api{accounts: accounts, payments: payments, logger: logger, timeout: requestTimeout}

	routes := []struct {
		method, path string
		handler      http.Handler
	}{
		{http.MethodGet, "/healthz", http.HandlerFunc(healthz)},
		{http.MethodGet, "/readyz", http.HandlerFunc(health.readyz)},
		{http.MethodPost, "/v1/accounts", a.handle(a.openAccount)},
		{http.MethodGet, "/v1/accounts/{id}", a.handle(a.getAccount)},
		{http.MethodPost, "/v1/deposits", a.handle(a.deposit)},
		{http.MethodPost, "/v1/transfers", a.handle(a.transfer)},
	}

	// Сам ServeMux ответил бы на чужой путь и метод простым текстом. Маршрут без
	// метода срабатывает, только если не подошёл такой же с методом.
	mux := http.NewServeMux()
	for _, route := range routes {
		mux.Handle(route.method+" "+route.path, route.handler)

		allow := route.method
		if allow == http.MethodGet {
			allow = "GET, HEAD"
		}
		mux.Handle(route.path, a.handle(wrongMethod(allow)))
	}
	mux.Handle("/", a.handle(unknownPath))
	return mux
}

func unknownPath(http.ResponseWriter, *http.Request) error { return errUnknownPath }

func wrongMethod(allow string) endpoint {
	return func(w http.ResponseWriter, _ *http.Request) error {
		w.Header().Set("Allow", allow)
		return errWrongMethod
	}
}
