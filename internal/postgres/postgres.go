// Package postgres хранит данные сервиса в PostgreSQL. SQL написан руками.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/migrations"
)

const (
	// idleTimeout — сколько база терпит транзакцию, в которой ничего не происходит.
	// Если экземпляр завис или пропала сеть, база об этом не узнает. Брошенная
	// транзакция держала бы ключ и счета, пока соединение не признают мёртвым, а
	// это обычно больше двух часов. Живой сервис таких пауз не делает.
	idleTimeout     = "5s"
	idleTimeoutName = "idle_in_transaction_session_timeout"
	// idleTimeoutCode — код ошибки, с которой база закрывает такое соединение.
	idleTimeoutCode = "25P03"
)

// Open создаёт пул соединений. Соединения открываются по мере надобности,
// поэтому доступность базы здесь не проверяется: это делает /readyz.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database address: %w", err)
	}
	// Значение из адреса базы важнее.
	if _, ok := cfg.ConnConfig.RuntimeParams[idleTimeoutName]; !ok {
		cfg.ConnConfig.RuntimeParams[idleTimeoutName] = idleTimeout
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open pool: %w", err)
	}
	return pool, nil
}

// Migrate применяет миграции, которых в базе ещё нет.
func Migrate(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()

	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	results, err := provider.Up(ctx)
	if err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	for _, r := range results {
		logger.InfoContext(ctx, "migration applied",
			"version", r.Source.Version, "duration_ms", r.Duration.Milliseconds())
	}
	return nil
}

// canceledByDatabase узнаёт ошибки, после которых транзакцию можно сразу выполнить
// заново: база отменила её целиком, ничего не записав.
func canceledByDatabase(err error) (reason string, canceled bool) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "40P01":
			return "deadlock", true
		case "40001":
			return "serialization_failure", true
		}
	}
	return "", false
}

// classify помечает ошибки связи, перегрузки и вышедшего срока: после них запрос
// имеет смысл повторить. Всё остальное — ошибка в самом сервисе или в данных.
func classify(err error) error {
	var (
		pgErr      *pgconn.PgError
		connectErr *pgconn.ConnectError
		netErr     net.Error
	)
	switch {
	case errors.Is(err, app.ErrUnavailable): // уже помечена
		return err
	case errors.As(err, &pgErr):
		// Классы SQLSTATE: 08 — связь, 40 — база сама откатила транзакцию,
		// например из-за взаимной блокировки, 53 — не хватает ресурсов,
		// 57 — вмешательство оператора, например остановка сервера.
		switch pgErr.Code[:2] {
		case "08", "40", "53", "57":
		default:
			if pgErr.Code != idleTimeoutCode {
				return err
			}
		}
	// context.DeadlineExceeded тоже подходит под net.Error.
	case errors.As(err, &connectErr), errors.As(err, &netErr), errors.Is(err, io.ErrUnexpectedEOF):
	default:
		return err
	}
	return fmt.Errorf("%w: %w", app.ErrUnavailable, err)
}
