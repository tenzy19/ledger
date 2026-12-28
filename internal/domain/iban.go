package domain

import (
	"errors"
	"fmt"
	"strings"
)

// IBAN — номер счёта в формате ИИК: «KZ», две контрольные цифры, три цифры кода
// банка и тринадцать знаков номера счёта, всего двадцать.
type IBAN string

const (
	ibanLength = 20
	// bankCode вымышленный: банка с кодом 999 не существует.
	bankCode = "999"
	// maxAccountNumber — самое большое число из тринадцати цифр.
	maxAccountNumber = 9_999_999_999_999
)

// ErrInvalidIBAN — строка не является казахстанским ИИК.
var ErrInvalidIBAN = errors.New("invalid IBAN")

// NewIBAN составляет ИИК нашего банка для счёта с номером number.
func NewIBAN(number int64) (IBAN, error) {
	if number < 0 || number > maxAccountNumber {
		return "", fmt.Errorf("account number %d does not fit into 13 digits", number)
	}
	bban := fmt.Sprintf("%s%013d", bankCode, number)
	// Контрольные цифры выбираются так, чтобы остаток готового номера был равен 1.
	// Сначала на их месте считаются нули.
	rem, ok := mod97(bban + "KZ00")
	if !ok {
		return "", fmt.Errorf("account number %d: %w", number, ErrInvalidIBAN)
	}
	return IBAN(fmt.Sprintf("KZ%02d%s", 98-rem, bban)), nil
}

// ParseIBAN проверяет ИИК любого казахстанского банка.
func ParseIBAN(s string) (IBAN, error) {
	if len(s) != ibanLength || s[:2] != "KZ" || !digits(s[2:7]) {
		return "", ErrInvalidIBAN
	}
	// По стандарту контрольные цифры лежат от 02 до 98. Остальные три значения
	// дают тот же остаток, что и одно из разрешённых.
	switch s[2:4] {
	case "00", "01", "99":
		return "", ErrInvalidIBAN
	}
	// Первые четыре знака переносятся в конец, и остаток должен быть равен 1.
	if rem, ok := mod97(s[4:] + s[:4]); !ok || rem != 1 {
		return "", ErrInvalidIBAN
	}
	return IBAN(s), nil
}

// Masked прячет середину номера, чтобы он не попадал в логи целиком.
func (i IBAN) Masked() string {
	if len(i) != ibanLength {
		return strings.Repeat("*", len(i))
	}
	return string(i[:4]) + strings.Repeat("*", ibanLength-8) + string(i[ibanLength-4:])
}

// mod97 считает остаток от деления на 97 числа, записанного строкой, где буквы
// заменены числами: A = 10, …, Z = 35. Целиком такое число не помещается в int64,
// поэтому остаток накапливается по знаку. Другие знаки дают ok = false.
func mod97(s string) (rem int, ok bool) {
	for i := range len(s) {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			rem = (rem*10 + int(c-'0')) % 97
		case c >= 'A' && c <= 'Z':
			rem = (rem*100 + int(c-'A') + 10) % 97
		default:
			return 0, false
		}
	}
	return rem, true
}

func digits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
