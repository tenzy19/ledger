package config_test

import (
	"testing"
	"time"

	"github.com/tenzy19/ledger/internal/config"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestLoadDefaults(t *testing.T) {
	t.Parallel()

	got, err := config.Load(env(map[string]string{"DATABASE_URL": "postgres://db"}))
	if err != nil {
		t.Fatal(err)
	}
	want := config.Config{HTTPAddr: ":8080", DatabaseURL: "postgres://db", RequestTimeout: 5 * time.Second}
	if got != want {
		t.Errorf("Load() = %+v, want %+v", got, want)
	}
}

func TestLoadValues(t *testing.T) {
	t.Parallel()

	got, err := config.Load(env(map[string]string{
		"DATABASE_URL": "postgres://db", "HTTP_ADDR": "127.0.0.1:9000", "REQUEST_TIMEOUT": "250ms",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := config.Config{HTTPAddr: "127.0.0.1:9000", DatabaseURL: "postgres://db", RequestTimeout: 250 * time.Millisecond}
	if got != want {
		t.Errorf("Load() = %+v, want %+v", got, want)
	}
}

func TestLoadErrors(t *testing.T) {
	t.Parallel()

	for name, values := range map[string]map[string]string{
		"нет адреса базы": {},
		"не длительность": {"DATABASE_URL": "x", "REQUEST_TIMEOUT": "5"},
		"слишком мало":    {"DATABASE_URL": "x", "REQUEST_TIMEOUT": "1ms"},
		"слишком много":   {"DATABASE_URL": "x", "REQUEST_TIMEOUT": "1m"},
	} {
		if got, err := config.Load(env(values)); err == nil {
			t.Errorf("%s: Load() = %+v, want error", name, got)
		}
	}
}
