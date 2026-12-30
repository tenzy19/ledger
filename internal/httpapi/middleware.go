package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"
	"uuid"

	"github.com/tenzy19/ledger/internal/app"
)

// statusClientLeft пишем только в лог: ответ никто не получит. Код 499 для этого
// случая придумал nginx, в стандарте его нет.
const statusClientLeft = 499

// endpoint — обработчик, который возвращает ошибку, а не пишет её сам.
type endpoint func(w http.ResponseWriter, r *http.Request) error

// handle добавляет к обработчику номер запроса, срок, ответ на ошибку, защиту от
// паники и строку в логе.
func (a *api) handle(next endpoint) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		requestID := uuid.NewV7().String()
		ctx, cancel := context.WithTimeout(context.WithValue(r.Context(), requestIDKey{}, requestID), a.timeout)
		defer cancel()
		w.Header().Set("X-Request-Id", requestID)
		rec := &statusRecorder{ResponseWriter: w}
		var code string // код ошибки для лога, у успешного запроса пустой

		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler { //nolint:errorlint // паника передаёт именно это значение
					panic(p)
				}
				a.logger.ErrorContext(ctx, "handler panicked", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				code = errInternal.code
				if rec.status == 0 {
					errInternal.write(rec, requestID)
				}
			}
			a.logger.InfoContext(ctx, "request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", rec.status,
				"code", code,
				"duration_ms", time.Since(start).Milliseconds(),
				"client_id", truncate(r.Header.Get(clientIDHeader), app.MaxClientIDLength),
			)
		}()

		err := next(rec, r.WithContext(ctx))
		if err == nil {
			return
		}
		// Клиент ушёл сам: отвечать некому, и это не сбой сервиса.
		if errors.Is(r.Context().Err(), context.Canceled) {
			rec.status = statusClientLeft
			return
		}
		p := toProblem(err)
		code = p.code
		if p.status >= http.StatusInternalServerError {
			a.logger.ErrorContext(ctx, "request failed", "error", err)
		}
		p.write(rec, requestID)
	})
}

func truncate(s string, limit int) string {
	if len(s) > limit {
		return s[:limit]
	}
	return s
}

// statusRecorder запоминает код ответа для лога.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap открывает http.ResponseController доступ к настоящему ответу.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

type requestIDKey struct{}

// NewLogHandler добавляет к записям лога, сделанным во время запроса, его номер.
func NewLogHandler(next slog.Handler) slog.Handler {
	return logHandler{next}
}

type logHandler struct{ slog.Handler }

func (h logHandler) Handle(ctx context.Context, record slog.Record) error {
	if id, ok := ctx.Value(requestIDKey{}).(string); ok {
		record.AddAttrs(slog.String("request_id", id))
	}
	return h.Handler.Handle(ctx, record)
}

func (h logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return logHandler{h.Handler.WithAttrs(attrs)}
}

func (h logHandler) WithGroup(name string) slog.Handler {
	return logHandler{h.Handler.WithGroup(name)}
}
