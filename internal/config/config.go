// Package config читает настройки сервиса из переменных окружения.
package config

import (
	"cmp"
	"errors"
	"fmt"
	"time"
)

const (
	minRequestTimeout     = 100 * time.Millisecond
	defaultRequestTimeout = 5 * time.Second
	// Сервер обрывает ответ через 10 секунд. Запрос должен сдаться раньше, иначе
	// клиент вместо ошибки 503 увидит разрыв соединения.
	maxRequestTimeout = 8 * time.Second
)

// Config хранит проверенные настройки.
type Config struct {
	// HTTPAddr — адрес, на котором слушает сервер.
	HTTPAddr string
	// DatabaseURL — адрес PostgreSQL. Содержит пароль, в лог его не пишем.
	DatabaseURL string
	// RequestTimeout — время на один запрос вместе с запросами в базу.
	RequestTimeout time.Duration
}

// Load собирает настройки. Функция getenv передаётся снаружи, чтобы тесты не
// меняли окружение процесса.
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		HTTPAddr:       cmp.Or(getenv("HTTP_ADDR"), ":8080"),
		DatabaseURL:    getenv("DATABASE_URL"),
		RequestTimeout: defaultRequestTimeout,
	}
	if cfg.DatabaseURL == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}

	if v := getenv("REQUEST_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("REQUEST_TIMEOUT: %w", err)
		}
		if d < minRequestTimeout || d > maxRequestTimeout {
			return Config{}, fmt.Errorf("REQUEST_TIMEOUT: %s is out of range [%s, %s]", d, minRequestTimeout, maxRequestTimeout)
		}
		cfg.RequestTimeout = d
	}
	return cfg, nil
}
