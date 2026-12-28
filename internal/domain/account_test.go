package domain_test

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/tenzy19/ledger/internal/domain"
)

func TestValidateOwnerRef(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, owner string
		valid       bool
	}{
		{name: "обычная ссылка", owner: "client-1", valid: true},
		// Предел в знаках, а не в байтах: в UTF-8 здесь 200 байт.
		{name: "100 букв кириллицы", owner: strings.Repeat("я", 100), valid: true},
		{name: "101 буква", owner: strings.Repeat("я", 101)},
		{name: "пусто", owner: ""},
		{name: "одни пробелы", owner: " \u00a0 "},
		{name: "нулевой байт", owner: "a\x00b"},
		{name: "перевод строки", owner: "a\nb"},
		{name: "не UTF-8", owner: "a\xffb"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := domain.ValidateOwnerRef(tt.owner)
			if tt.valid && err != nil {
				t.Errorf("error = %v, want nil", err)
			}
			if !tt.valid && !errors.Is(err, domain.ErrInvalidOwner) {
				t.Errorf("error = %v, want ErrInvalidOwner", err)
			}
		})
	}
}

func TestAccountAvailable(t *testing.T) {
	t.Parallel()

	got, err := domain.Account{Balance: kzt(1000), Held: kzt(300)}.Available()
	if err != nil || got != kzt(700) {
		t.Errorf("Available() = %+v, %v, want 700 KZT", got, err)
	}
	if _, err := (domain.Account{Balance: kzt(math.MinInt64), Held: kzt(1)}).Available(); !errors.Is(err, domain.ErrOverflow) {
		t.Errorf("error = %v, want ErrOverflow", err)
	}
}
