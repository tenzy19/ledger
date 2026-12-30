package domain_test

import (
	"testing"
	"time"

	"github.com/tenzy19/ledger/internal/domain"
)

// С 1 марта 2024 года в Алматы UTC+5. Со старой базой часовых поясов день
// сменился бы на час раньше, и тест это заметит.
func TestDateOfFollowsAlmatyCalendar(t *testing.T) {
	t.Parallel()

	almaty, err := time.LoadLocation("Asia/Almaty")
	if err != nil {
		t.Fatal(err)
	}
	for moment, want := range map[string]string{
		"2027-01-17T18:59:59Z": "2027-01-17",
		"2027-01-17T19:00:00Z": "2027-01-18",
		"2027-01-31T19:00:00Z": "2027-02-01",
		"2027-12-31T19:00:00Z": "2028-01-01",
	} {
		at, err := time.Parse(time.RFC3339, moment)
		if err != nil {
			t.Fatal(err)
		}
		if got := domain.DateOf(at.In(almaty)).String(); got != want {
			t.Errorf("%s: day = %s, want %s", moment, got, want)
		}
	}
}

func TestDateBefore(t *testing.T) {
	t.Parallel()

	days := []domain.Date{
		{},
		{Year: 2026, Month: 12, Day: 31},
		{Year: 2027, Month: 1, Day: 18},
		{Year: 2027, Month: 1, Day: 19},
		{Year: 2027, Month: 2, Day: 1},
	}
	for i, a := range days {
		for j, b := range days {
			if got := a.Before(b); got != (i < j) {
				t.Errorf("%s before %s = %v", a, b, got)
			}
		}
	}
}

func TestDateText(t *testing.T) {
	t.Parallel()

	day := domain.Date{Year: 2027, Month: 1, Day: 18}
	text, err := day.MarshalText()
	if err != nil || string(text) != "2027-01-18" {
		t.Errorf("text = %s, error = %v", text, err)
	}
	var read domain.Date
	if err := read.UnmarshalText(text); err != nil || read != day {
		t.Errorf("read = %+v, error = %v", read, err)
	}
	for _, bad := range []string{"", "2027-1-18", "2027-02-30", "2027-01-18T00:00:00Z"} {
		if err := read.UnmarshalText([]byte(bad)); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}
