package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
)

const (
	// MaxClientIDLength — предел имени вызывающего сервиса.
	MaxClientIDLength = 100
	// MaxKeyLength — предел ключа идемпотентности. UUID занимает 36 знаков.
	MaxKeyLength = 255
)

var (
	// ErrInvalidClientID — вызывающий сервис не назвал себя или имя не подходит.
	ErrInvalidClientID = errors.New("invalid client id")
	// ErrKeyRequired — изменяющий запрос пришёл без ключа идемпотентности.
	ErrKeyRequired = errors.New("idempotency key is required")
	// ErrInvalidKey — ключ слишком длинный или с недопустимыми знаками.
	ErrInvalidKey = errors.New("invalid idempotency key")
	// ErrKeyReused — под этим ключом уже выполнен другой запрос.
	ErrKeyReused = errors.New("idempotency key belongs to another request")
)

// RequestKey отличает новый запрос от повтора. У каждого клиента ключи свои.
type RequestKey struct {
	ClientID string
	Key      string
}

// NewRequestKey проверяет имя клиента и ключ. Разрешены только видимые знаки ASCII и
// пробел: оба значения попадают в базу, а она не примет ни битый UTF-8, ни нулевой
// байт.
func NewRequestKey(clientID, key string) (RequestKey, error) {
	switch {
	case clientID == "" || len(clientID) > MaxClientIDLength || !isPrintable(clientID):
		return RequestKey{}, ErrInvalidClientID
	case key == "":
		return RequestKey{}, ErrKeyRequired
	case len(key) > MaxKeyLength || !isPrintable(key):
		return RequestKey{}, ErrInvalidKey
	}
	return RequestKey{ClientID: clientID, Key: key}, nil
}

func isPrintable(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r > '~' })
}

// SavedRequest — запрос, который уже выполнен под этим ключом.
type SavedRequest struct {
	Hash   []byte
	Result []byte
}

// requestHash считает отпечаток операции и её разобранных полей: по нему видно, что
// под тем же ключом пришёл другой запрос. Тело целиком не годится: лишний пробел в
// JSON превратил бы повтор в другой запрос. Перед полем пишется его длина, иначе
// «ab» и «c» дали бы тот же отпечаток, что «a» и «bc».
//
// Если изменить правило, повторы запросов, выполненных прежней версией, получат отказ.
func requestHash(operation string, fields ...string) []byte {
	h := sha256.New()
	for _, field := range append([]string{operation}, fields...) {
		_, _ = fmt.Fprintf(h, "%d:%s", len(field), field) // хеш ошибок не возвращает
	}
	return h.Sum(nil)
}

// once выполняет операцию один раз на ключ. Повтор возвращает сохранённый итог, и
// replayed говорит об этом. Ключ, деньги и итог записывает одна транзакция. Поэтому
// отказ освобождает ключ, и повтор проверится заново.
func once[T any](
	ctx context.Context, store Transactor, key RequestKey, hash []byte, do func(Tx) (T, error),
) (result T, replayed bool, err error) {
	err = store.InTx(ctx, func(tx Tx) error {
		// База могла отменить прошлую попытку, поэтому её итог не должен остаться.
		var fresh T
		result, replayed = fresh, false

		saved, err := tx.ClaimKey(ctx, key, hash)
		if err != nil {
			return fmt.Errorf("claim key: %w", err)
		}
		if saved != nil {
			if !bytes.Equal(saved.Hash, hash) {
				return ErrKeyReused
			}
			replayed = true
			if err := json.Unmarshal(saved.Result, &result); err != nil {
				return fmt.Errorf("read saved result: %w", err)
			}
			return nil
		}

		if result, err = do(tx); err != nil {
			return err
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return fmt.Errorf("encode result: %w", err)
		}
		if err := tx.SaveResult(ctx, key, encoded); err != nil {
			return fmt.Errorf("save result: %w", err)
		}
		return nil
	})
	if err != nil {
		var none T
		return none, false, err
	}
	return result, replayed, nil
}
