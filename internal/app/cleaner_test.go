package app_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tenzy19/ledger/internal/app"
)

// fakeKeyStore отвечает по очереди заготовленными ответами, потом нулём, и
// запоминает, когда к нему обращались.
type fakeKeyStore struct {
	t       *testing.T
	start   time.Time
	answers []any // int — сколько удалено, error — сбой
	calls   []time.Duration
}

func (f *fakeKeyStore) DeleteKeys(ctx context.Context, age time.Duration, limit int) (int, error) {
	f.calls = append(f.calls, time.Since(f.start))
	if _, ok := ctx.Deadline(); !ok || age != 72*time.Hour || limit != 1000 {
		f.t.Errorf("age = %v, limit = %d, deadline = %v", age, limit, ok)
	}
	if len(f.answers) == 0 {
		return 0, nil
	}
	answer := f.answers[0]
	f.answers = f.answers[1:]
	if err, ok := answer.(error); ok {
		return 0, err
	}
	return answer.(int), nil
}

func TestKeyCleaner(t *testing.T) {
	t.Parallel()

	// Время здесь ненастоящее: два часа проходят мгновенно.
	synctest.Test(t, func(t *testing.T) {
		store := &fakeKeyStore{
			t: t, start: time.Now(), answers: []any{1000, 1000, 5, 1000, errors.New("connection refused"), 7},
		}
		var logs bytes.Buffer
		ctx, stop := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			app.NewKeyCleaner(store, slog.New(slog.NewTextHandler(&logs, nil))).Run(ctx)
			close(stopped)
		}()
		time.Sleep(2*time.Hour + time.Minute)
		stop()
		<-stopped

		// Полная пачка значит, что старые ключи ещё остались. После сбоя воркер ждёт
		// следующего часа, а не бьёт по лежащей базе.
		want := []time.Duration{0, 0, 0, time.Hour, time.Hour, 2 * time.Hour}
		if !slices.Equal(store.calls, want) {
			t.Errorf("calls at %v, want %v", store.calls, want)
		}
		for _, line := range []string{"count=2005", "count=1000", "count=7", "connection refused"} {
			if strings.Count(logs.String(), line) != 1 {
				t.Errorf("no %q in logs:\n%s", line, logs.String())
			}
		}
	})
}
