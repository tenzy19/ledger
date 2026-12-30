package app

import (
	"context"
	"log/slog"
	"time"
)

const (
	// keyLifetime — сколько сервис помнит выполненный запрос. Повтор, отправленный
	// позже, проведёт операцию ещё раз.
	keyLifetime = 72 * time.Hour

	cleanInterval = time.Hour
	// Удаляем понемногу, чтобы не держать одну долгую транзакцию.
	cleanBatch   = 1000
	cleanTimeout = 5 * time.Second
)

// KeyStore удаляет старые ключи идемпотентности.
type KeyStore interface {
	// DeleteKeys удаляет не больше limit ключей старше age и говорит, сколько удалил.
	DeleteKeys(ctx context.Context, age time.Duration, limit int) (int, error)
}

// KeyCleaner — воркер, который удаляет ключи старше 72 часов.
type KeyCleaner struct {
	store  KeyStore
	logger *slog.Logger
}

// NewKeyCleaner создаёт воркер поверх хранилища.
func NewKeyCleaner(store KeyStore, logger *slog.Logger) *KeyCleaner {
	return &KeyCleaner{store: store, logger: logger}
}

// Run чистит ключи сразу и потом раз в час, пока ctx не отменён.
func (c *KeyCleaner) Run(ctx context.Context) {
	ticker := time.NewTicker(cleanInterval)
	defer ticker.Stop()
	for {
		c.clean(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// clean удаляет все старые ключи. Если база не ответила, остальное подождёт до
// следующего раза: лишний час хранения ничему не мешает.
func (c *KeyCleaner) clean(ctx context.Context) {
	total := 0
	for {
		deleted, err := c.deleteBatch(ctx)
		total += deleted
		if err != nil {
			if ctx.Err() == nil {
				c.logger.ErrorContext(ctx, "old idempotency keys are not deleted", "error", err)
			}
			break
		}
		if deleted < cleanBatch {
			break
		}
	}
	if total > 0 {
		c.logger.InfoContext(ctx, "old idempotency keys deleted", "count", total)
	}
}

func (c *KeyCleaner) deleteBatch(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, cleanTimeout)
	defer cancel()
	return c.store.DeleteKeys(ctx, keyLifetime, cleanBatch)
}
