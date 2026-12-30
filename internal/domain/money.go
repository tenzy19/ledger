// Package domain содержит деньги, номера счетов и счета вместе с правилами для них.
// Пакет не знает ни о базе, ни о HTTP.
package domain

import (
	"errors"
	"fmt"
)

// Currency — код валюты по ISO 4217.
type Currency string

// Валюты, в которых у банка есть свои счета. У обеих два знака после запятой.
const (
	KZT Currency = "KZT"
	USD Currency = "USD"
)

var (
	// ErrUnsupportedCurrency — в такой валюте счета не открываются.
	ErrUnsupportedCurrency = errors.New("unsupported currency")
	// ErrCurrencyMismatch — суммы в разных валютах нельзя складывать.
	ErrCurrencyMismatch = errors.New("currencies differ")
	// ErrOverflow — результат не помещается в int64.
	ErrOverflow = errors.New("amount overflows int64")
)

// ParseCurrency принимает код поддерживаемой валюты, только заглавными буквами.
func ParseCurrency(code string) (Currency, error) {
	switch c := Currency(code); c {
	case KZT, USD:
		return c, nil
	}
	return "", fmt.Errorf("%w: %q", ErrUnsupportedCurrency, code)
}

// Money — сумма в минимальных единицах валюты: тиынах, центах. Дробные числа для
// денег не годятся: в float64 выражение 0.1 + 0.2 не равно 0.3.
type Money struct {
	Minor    int64    `json:"minor"`
	Currency Currency `json:"currency"`
}

// Add складывает суммы одной валюты.
func (m Money) Add(other Money) (Money, error) {
	if err := m.sameCurrency(other); err != nil {
		return Money{}, err
	}
	sum := m.Minor + other.Minor
	// При переполнении int64 молча переходит через край, и результат оказывается
	// не по ту сторону от исходного числа.
	if (other.Minor > 0 && sum < m.Minor) || (other.Minor < 0 && sum > m.Minor) {
		return Money{}, ErrOverflow
	}
	return Money{Minor: sum, Currency: m.Currency}, nil
}

// Sub вычитает сумму той же валюты.
func (m Money) Sub(other Money) (Money, error) {
	if err := m.sameCurrency(other); err != nil {
		return Money{}, err
	}
	diff := m.Minor - other.Minor
	if (other.Minor > 0 && diff > m.Minor) || (other.Minor < 0 && diff < m.Minor) {
		return Money{}, ErrOverflow
	}
	return Money{Minor: diff, Currency: m.Currency}, nil
}

func (m Money) sameCurrency(other Money) error {
	if m.Currency != other.Currency {
		return fmt.Errorf("%w: %s and %s", ErrCurrencyMismatch, m.Currency, other.Currency)
	}
	return nil
}
