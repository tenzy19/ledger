package domain

import (
	"cmp"
	"fmt"
	"time"
)

// Date — календарный день без времени и пояса.
type Date struct {
	Year  int
	Month time.Month
	Day   int
}

// DateOf возвращает день, который стоит на календаре в момент t в его поясе.
func DateOf(t time.Time) Date {
	year, month, day := t.Date()
	return Date{Year: year, Month: month, Day: day}
}

// Before говорит, что день d раньше дня other.
func (d Date) Before(other Date) bool {
	return cmp.Or(
		cmp.Compare(d.Year, other.Year),
		cmp.Compare(d.Month, other.Month),
		cmp.Compare(d.Day, other.Day),
	) < 0
}

// String возвращает день в виде 2027-01-18.
func (d Date) String() string {
	return fmt.Sprintf("%04d-%02d-%02d", d.Year, int(d.Month), d.Day)
}

// MarshalText записывает день так же, как String.
func (d Date) MarshalText() ([]byte, error) {
	return []byte(d.String()), nil
}

// UnmarshalText читает день в виде 2027-01-18.
func (d *Date) UnmarshalText(text []byte) error {
	t, err := time.Parse(time.DateOnly, string(text))
	if err != nil {
		return fmt.Errorf("parse date: %w", err)
	}
	*d = DateOf(t)
	return nil
}
