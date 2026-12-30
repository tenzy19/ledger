package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
	"uuid"
)

// AccountKind говорит, чей это счёт.
type AccountKind string

// Виды счетов.
const (
	// KindClient — счёт клиента. Уйти в минус он не может.
	KindClient AccountKind = "client"
	// KindSystem — счёт самого банка: с него приходят пополнения.
	KindSystem AccountKind = "system"
)

// AccountStatus — можно ли проводить операции по счёту.
type AccountStatus string

// Состояния счёта.
const (
	StatusActive  AccountStatus = "active"
	StatusBlocked AccountStatus = "blocked"
	StatusClosed  AccountStatus = "closed"
)

const maxOwnerRefLength = 100

var (
	// ErrInvalidOwner — ссылка на владельца пустая, слишком длинная или с
	// управляющими знаками.
	ErrInvalidOwner = errors.New("invalid owner reference")
	// ErrAccountNotFound — такого счёта нет.
	ErrAccountNotFound = errors.New("account not found")
)

// Account — счёт. Balance и Held всегда в одной валюте.
//
// Теги нужны ответам, сохранённым под ключами идемпотентности. Если переименовать
// поле в теге, ответы, записанные прежней версией, не прочитаются.
type Account struct {
	ID       uuid.UUID     `json:"id"`
	IBAN     IBAN          `json:"iban"`
	OwnerRef string        `json:"owner_ref"`
	Kind     AccountKind   `json:"kind"`
	Status   AccountStatus `json:"status"`
	// Balance — сколько денег на счёте.
	Balance Money `json:"balance"`
	// Held — сколько из них заморожено под будущие списания.
	Held Money `json:"held"`
	// AllowNegative разрешает минус. Так бывает только у счетов банка.
	AllowNegative bool `json:"allow_negative"`
	// LastBookingDate — операционный день последней записи. У счёта без записей
	// дата нулевая.
	LastBookingDate Date      `json:"last_booking_date,omitzero"`
	CreatedAt       time.Time `json:"created_at"`
}

// Currency — валюта счёта.
func (a Account) Currency() Currency { return a.Balance.Currency }

// Available — сколько можно потратить: баланс без замороженного.
func (a Account) Available() (Money, error) { return a.Balance.Sub(a.Held) }

// NewAccount — проверенные данные для открытия клиентского счёта.
type NewAccount struct {
	IBAN     IBAN
	OwnerRef string
	Currency Currency
}

// ValidateOwnerRef проверяет ссылку на владельца: это идентификатор клиента в
// системе, которая открывает счёт.
func ValidateOwnerRef(s string) error {
	switch {
	case strings.TrimSpace(s) == "":
		return fmt.Errorf("%w: empty", ErrInvalidOwner)
	case !utf8.ValidString(s):
		return fmt.Errorf("%w: not UTF-8", ErrInvalidOwner)
	case utf8.RuneCountInString(s) > maxOwnerRefLength:
		return fmt.Errorf("%w: longer than %d characters", ErrInvalidOwner, maxOwnerRefLength)
	// Нулевой байт PostgreSQL не примет в text, а переводы строк портят логи.
	case strings.ContainsFunc(s, unicode.IsControl):
		return fmt.Errorf("%w: control characters", ErrInvalidOwner)
	}
	return nil
}
