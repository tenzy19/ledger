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
