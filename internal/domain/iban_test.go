package domain_test

import (
	"errors"
	"testing"

	"github.com/tenzy19/ledger/internal/domain"
)

func TestParseIBAN(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		iban  string
		valid bool
	}{
		{name: "счёт 1000", iban: "KZ629990000000001000", valid: true},
		{name: "счёт 1001", iban: "KZ359990000000001001", valid: true},
		{name: "чужое контрольное число", iban: "KZ639990000000001000"},
		{name: "19 знаков", iban: "KZ62999000000000100"},
		{name: "21 знак", iban: "KZ6299900000000010000"},
		{name: "пустая строка", iban: ""},
		{name: "строчные буквы", iban: "kz629990000000001000"},
		{name: "пробелы", iban: "KZ62 9990 0000 0000 "},
		{name: "другая страна", iban: "DE629990000000001000"},
		{name: "буквы в коде банка", iban: "KZ62ABC0000000001000"},
		{name: "кириллица", iban: "KZ62999000000000100Я"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := domain.ParseIBAN(tt.iban)
			if tt.valid {
				if err != nil || string(got) != tt.iban {
					t.Errorf("ParseIBAN(%q) = %q, %v", tt.iban, got, err)
				}
				return
			}
			if !errors.Is(err, domain.ErrInvalidIBAN) {
				t.Errorf("ParseIBAN(%q) = %q, %v, want ErrInvalidIBAN", tt.iban, got, err)
			}
		})
	}
}

// Контрольные цифры 00, 01 и 99 проходят проверку по остатку, но стандарт их не
// разрешает: каждая из них равна по остатку одной из разрешённых.
func TestParseIBANRejectsReservedCheckDigits(t *testing.T) {
	t.Parallel()

	twins := map[string]string{"97": "00", "98": "01", "02": "99"}
	for number := int64(0); len(twins) > 0; number++ {
		if number > 10_000 {
			t.Fatalf("no account numbers with check digits %v", twins)
		}
		iban, err := domain.NewIBAN(number)
		if err != nil {
			t.Fatal(err)
		}
		twin, ok := twins[string(iban[2:4])]
		if !ok {
			continue
		}
		delete(twins, string(iban[2:4]))

		forged := "KZ" + twin + string(iban[4:])
		if _, err := domain.ParseIBAN(forged); !errors.Is(err, domain.ErrInvalidIBAN) {
			t.Errorf("ParseIBAN(%q) error = %v, want ErrInvalidIBAN", forged, err)
		}
	}
}

func TestNewIBAN(t *testing.T) {
	t.Parallel()

	for number, want := range map[int64]domain.IBAN{
		1:    "KZ699990000000000001",
		2:    "KZ429990000000000002",
		1000: "KZ629990000000001000",
		1001: "KZ359990000000001001",
	} {
		if got, err := domain.NewIBAN(number); err != nil || got != want {
			t.Errorf("NewIBAN(%d) = %q, %v, want %q", number, got, err, want)
		}
	}
	for _, number := range []int64{-1, 10_000_000_000_000} {
		if got, err := domain.NewIBAN(number); err == nil {
			t.Errorf("NewIBAN(%d) = %q, want error", number, got)
		}
	}
}

func FuzzNewIBAN(f *testing.F) {
	f.Add(int64(0))
	f.Add(int64(9_999_999_999_999))
	f.Fuzz(func(t *testing.T, number int64) {
		iban, err := domain.NewIBAN(number)
		if err != nil {
			return
		}
		if _, err := domain.ParseIBAN(string(iban)); err != nil {
			t.Fatalf("NewIBAN(%d) = %q, which ParseIBAN rejects", number, iban)
		}
	})
}

func FuzzParseIBAN(f *testing.F) {
	f.Add("KZ629990000000001000")
	f.Add("KZ")
	f.Add("KZ62999000000000100Я")
	f.Fuzz(func(t *testing.T, s string) {
		iban, err := domain.ParseIBAN(s)
		if err == nil && (string(iban) != s || len(s) != 20) {
			t.Fatalf("ParseIBAN(%q) = %q", s, iban)
		}
		_ = domain.IBAN(s).Masked()
	})
}

func TestIBANMasked(t *testing.T) {
	t.Parallel()

	if got := domain.IBAN("KZ629990000000001000").Masked(); got != "KZ62************1000" {
		t.Errorf("Masked() = %q", got)
	}
	// Строку неизвестного вида лучше спрятать целиком.
	if got := domain.IBAN("KZ62999").Masked(); got != "*******" {
		t.Errorf("Masked() = %q", got)
	}
}
