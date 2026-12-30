// Command ledger запускает сервис учёта. Команды: serve (по умолчанию) и migrate.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/config"
	"github.com/tenzy19/ledger/internal/httpapi"
	"github.com/tenzy19/ledger/internal/postgres"
)

// shutdownTimeout — сколько есть времени, чтобы доделать начатые запросы.
const shutdownTimeout = 15 * time.Second

func main() {
	logger := newLogger(os.Stdout)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// После первого сигнала возвращаем обычное поведение: второй Ctrl+C
	// завершит процесс сразу, не дожидаясь начатых запросов.
	context.AfterFunc(ctx, stop)

	err := run(ctx, logger, os.Args[1:], os.Getenv)
	stop()
	if err != nil {
		logger.Error("command failed", "error", err)
		os.Exit(1)
	}
}

// run выполняет команду. Команда serve работает, пока ctx не отменён.
func run(ctx context.Context, logger *slog.Logger, args []string, getenv func(string) string) error {
	command := "serve"
	if len(args) > 0 {
		command = args[0]
	}
	if len(args) > 1 || (command != "serve" && command != "migrate") {
		return fmt.Errorf("unknown command %q, want serve or migrate", args)
	}

	cfg, err := config.Load(getenv)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	pool, err := postgres.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	if command == "migrate" {
		return postgres.Migrate(ctx, pool, logger)
	}

	store := postgres.NewStore(pool, logger)
	payments, err := app.NewPayments(store)
	if err != nil {
		return err
	}

	// Порт занимаем до запуска сервера, чтобы сразу увидеть ошибку «адрес занят».
	ln, err := new(net.ListenConfig).Listen(ctx, "tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	// Воркер должен закончить раньше, чем закроется пул. Свой контекст нужен ему на
	// случай, когда сервер упал сам и сигнала остановки не было.
	workCtx, stopWorkers := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer workers.Wait()
	defer stopWorkers()
	workers.Go(func() { app.NewKeyCleaner(store, logger).Run(workCtx) })

	health := httpapi.NewHealth(pool.Ping, logger)
	handler := httpapi.NewHandler(app.NewAccounts(store), payments, health, logger, cfg.RequestTimeout)
	server := newServer(logger, handler)
	return serve(ctx, logger, server, ln, health)
}

// serve принимает запросы, пока ctx не отменён, затем снимает готовность,
// закрывает порт и доделывает начатое.
func serve(ctx context.Context, logger *slog.Logger, server *http.Server, ln net.Listener, health *httpapi.Health) error {
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(ln) }()

	health.SetReady(true)
	logger.Info("listening", "addr", ln.Addr().String())

	select {
	case err := <-serveErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	health.SetReady(false)
	logger.Info("shutting down")

	// ctx уже отменён, поэтому срок остановки отсчитываем от независимого контекста.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		// Время вышло. Рвём оставшиеся соединения, чтобы процесс завершился.
		_ = server.Close()
		return fmt.Errorf("shutdown: %w", err)
	}

	logger.Info("stopped")
	return nil
}

// newServer задаёт таймауты: по умолчанию в http.Server их нет, и медленный
// клиент может держать соединение бесконечно.
//
// Контекст сигнала в BaseContext не передаём намеренно: иначе SIGTERM отменил бы
// начатые запросы, а их нужно доделать.
func newServer(logger *slog.Logger, handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
}

// newLogger пишет JSON со временем в UTC, где бы ни работал сервис.
func newLogger(w io.Writer) *slog.Logger {
	return slog.New(httpapi.NewLogHandler(slog.NewJSONHandler(w, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				a.Value = slog.TimeValue(a.Value.Time().UTC())
			}
			return a
		},
	})))
}
