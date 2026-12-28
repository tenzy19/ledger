package domain_test

import (
	"errors"
	"math"
	"math/big"
	"testing"

	"github.com/tenzy19/ledger/internal/domain"
)

func kzt(minor int64) domain.Money { return domain.Money{Minor: minor, Currency: domain.KZT} }

func TestMoneyAddAndSub(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		a, b    domain.Money
		sum     int64
		sumErr  error
		diff    int64
		diffErr error
	}{
		{name: "обычные суммы", a: kzt(150_000), b: kzt(50_000), sum: 200_000, diff: 100_000},
		{name: "отрицательное слагаемое", a: kzt(100), b: kzt(-300), sum: -200, diff: 400},
		{name: "переполнение вверх", a: kzt(math.MaxInt64), b: kzt(1), sumErr: domain.ErrOverflow, diff: math.MaxInt64 - 1},
		{name: "переполнение вниз", a: kzt(math.MinInt64), b: kzt(-1), sumErr: domain.ErrOverflow, diff: math.MinInt64 + 1},
		{name: "разность не влезает", a: kzt(0), b: kzt(math.MinInt64), sum: math.MinInt64, diffErr: domain.ErrOverflow},
		{
			name: "разные валюты", a: kzt(1), b: domain.Money{Minor: 1, Currency: domain.USD},
			sumErr: domain.ErrCurrencyMismatch, diffErr: domain.ErrCurrencyMismatch,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			check := func(op string, got domain.Money, err error, want int64, wantErr error) {
				t.Helper()
				if !errors.Is(err, wantErr) {
					t.Fatalf("%s error = %v, want %v", op, err, wantErr)
				}
				if wantErr == nil && got != kzt(want) {
					t.Errorf("%s = %+v, want %d KZT", op, got, want)
				}
			}
			sum, err := tt.a.Add(tt.b)
			check("Add", sum, err, tt.sum, tt.sumErr)
			diff, err := tt.a.Sub(tt.b)
			check("Sub", diff, err, tt.diff, tt.diffErr)
		})
	}
}

// Фаззинг сверяет результат с math/big, где переполнения не бывает.
func FuzzMoneyAdd(f *testing.F) {
	seed(f)
	f.Fuzz(func(t *testing.T, a, b int64) {
		want := new(big.Int).Add(big.NewInt(a), big.NewInt(b))
		got, err := kzt(a).Add(kzt(b))
		compare(t, got, err, want)
	})
}

func FuzzMoneySub(f *testing.F) {
	seed(f)
	f.Fuzz(func(t *testing.T, a, b int64) {
		want := new(big.Int).Sub(big.NewInt(a), big.NewInt(b))
		got, err := kzt(a).Sub(kzt(b))
		compare(t, got, err, want)
	})
}

func seed(f *testing.F) {
	f.Add(int64(1), int64(2))
	f.Add(int64(math.MaxInt64), int64(1))
	f.Add(int64(math.MinInt64), int64(-1))
	f.Add(int64(0), int64(math.MinInt64))
	f.Add(int64(math.MinInt64), int64(math.MaxInt64))
}

func compare(t *testing.T, got domain.Money, err error, want *big.Int) {
	t.Helper()
	if !want.IsInt64() {
		if !errors.Is(err, domain.ErrOverflow) {
			t.Fatalf("got %+v, %v, want overflow of %s", got, err, want)
		}
		return
	}
	if err != nil || got != kzt(want.Int64()) {
		t.Fatalf("got %+v, %v, want %s", got, err, want)
	}
}

func TestParseCurrency(t *testing.T) {
	t.Parallel()

	for _, code := range []string{"KZT", "USD"} {
		if got, err := domain.ParseCurrency(code); err != nil || string(got) != code {
			t.Errorf("ParseCurrency(%q) = %q, %v", code, got, err)
		}
	}
	for _, code := range []string{"", "kzt", "EUR", "KZT "} {
		if _, err := domain.ParseCurrency(code); !errors.Is(err, domain.ErrUnsupportedCurrency) {
			t.Errorf("ParseCurrency(%q) error = %v, want ErrUnsupportedCurrency", code, err)
		}
	}
}
