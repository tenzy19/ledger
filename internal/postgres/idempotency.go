package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tenzy19/ledger/internal/app"
)

var _ app.KeyStore = (*Store)(nil)

// ClaimKey занимает ключ. Если его держит другая транзакция, INSERT сам дождётся
// её конца: после COMMIT ключ окажется занят, после отката — свободен.
func (t tx) ClaimKey(ctx context.Context, key app.RequestKey, hash []byte) (*app.SavedRequest, error) {
	for {
		tag, err := t.Exec(ctx,
			`INSERT INTO idempotency_keys (client_id, key, request_hash) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			key.ClientID, key.Key, hash)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 1 {
			return nil, nil
		}

		// Объединить чтение с INSERT нельзя: один запрос видит базу такой, какой она
		// была до ожидания, и не нашёл бы строку, которую другая транзакция только что
		// подтвердила.
		var saved app.SavedRequest
		err = t.QueryRow(ctx, `SELECT request_hash, result FROM idempotency_keys WHERE client_id = $1 AND key = $2`,
			key.ClientID, key.Key).Scan(&saved.Hash, &saved.Result)
		if err == nil {
			return &saved, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		// Между двумя запросами старый ключ удалил воркер. Теперь он свободен.
	}
}

// SaveResult записывает итог операции под ключом, который заняла эта транзакция.
func (t tx) SaveResult(ctx context.Context, key app.RequestKey, result []byte) error {
	tag, err := t.Exec(ctx, `UPDATE idempotency_keys SET result = $3 WHERE client_id = $1 AND key = $2`,
		key.ClientID, key.Key, result)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("key is not claimed")
	}
	return nil
}

// DeleteKeys удаляет не больше limit ключей старше age и говорит, сколько удалил.
// Возраст считается по часам базы. Воркеры разных экземпляров друг друга не ждут.
func (s *Store) DeleteKeys(ctx context.Context, age time.Duration, limit int) (int, error) {
	tag, err := s.pool.Exec(ctx,
		`WITH old AS (
		     SELECT client_id, key FROM idempotency_keys
		     WHERE created_at < now() - $1::interval
		     ORDER BY created_at
		     LIMIT $2
		     FOR UPDATE SKIP LOCKED
		 )
		 DELETE FROM idempotency_keys k USING old WHERE k.client_id = old.client_id AND k.key = old.key`,
		age, limit)
	if err != nil {
		return 0, classify(err)
	}
	return int(tag.RowsAffected()), nil
}
