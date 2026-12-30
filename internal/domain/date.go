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
