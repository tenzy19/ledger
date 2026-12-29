package domain_test

import (
	"errors"
	"math"
	"strings"
	"testing"
	"uuid"

	"github.com/tenzy19/ledger/internal/domain"
)

var (
	monday  = domain.Date{Year: 2027, Month: 1, Day: 18}
	tuesday = domain.Date{Year: 2027, Month: 1, Day: 19}
)

func clientAccount(balance, held int64) domain.Account {
	return domain.Account{
		ID: uuid.NewV7(), Kind: domain.KindClient, Status: domain.StatusActive,
		Balance: kzt(balance), Held: kzt(held),
	}
}

func transfer(from, to domain.Account, amount domain.Money) (domain.Posting, error) {
	return domain.NewPosting(domain.TransactionTransfer, from, to, amount, "Перевод", monday)
}

func TestNewPosting(t *testing.T) {
	t.Parallel()

	from, to := clientAccount(1000, 300), clientAccount(50, 0)
	// 700 — ровно доступная сумма: 1000 минус 300 замороженных.
	got, err := transfer(from, to, kzt(700))
	if err != nil {
		t.Fatal(err)
	}
	want := domain.Posting{
		Kind: domain.TransactionTransfer, Description: "Перевод", BookingDate: monday,
		From: domain.Entry{AccountID: from.ID, Amount: kzt(-700), BalanceAfter: kzt(300)},
		To:   domain.Entry{AccountID: to.ID, Amount: kzt(700), BalanceAfter: kzt(750)},
	}
	if got != want {
		t.Errorf("posting = %+v\nwant %+v", got, want)
	}
}

func TestNewPostingRefuses(t *testing.T) {
	t.Parallel()

	rich, rich2, empty := clientAccount(1000, 0), clientAccount(1000, 0), clientAccount(0, 0)
	with := func(a domain.Account, change func(*domain.Account)) domain.Account {
		change(&a)
		return a
	}
	dollars := func(a *domain.Account) { a.Balance.Currency, a.Held.Currency = domain.USD, domain.USD }
	overdraft := func(a *domain.Account) { a.AllowNegative = true }

	tests := []struct {
		name     string
		from, to domain.Account
		amount   domain.Money
		want     error
	}{
		{name: "нулевая сумма", from: rich, to: empty, amount: kzt(0), want: domain.ErrInvalidAmount},
		{name: "отрицательная сумма забрала бы деньги у получателя", from: rich, to: rich2, amount: kzt(-1), want: domain.ErrInvalidAmount},
		{name: "сумма выше предела", from: clientAccount(math.MaxInt64, 0), to: empty, amount: kzt(domain.MaxAmount + 1), want: domain.ErrInvalidAmount},
		{name: "перевод самому себе", from: rich, to: rich, amount: kzt(1), want: domain.ErrSameAccount},
		{name: "не хватает одного тиына", from: rich, to: empty, amount: kzt(1001), want: domain.ErrInsufficientFunds},
		{name: "остальное заморожено", from: clientAccount(1000, 300), to: empty, amount: kzt(701), want: domain.ErrInsufficientFunds},
		{name: "отправитель заблокирован", to: empty, amount: kzt(1), want: domain.ErrAccountNotActive,
			from: with(rich, func(a *domain.Account) { a.Status = domain.StatusBlocked })},
		{name: "получатель закрыт", from: rich, amount: kzt(1), want: domain.ErrAccountNotActive,
			to: with(empty, func(a *domain.Account) { a.Status = domain.StatusClosed })},
		{name: "счёт отправителя в другой валюте", from: with(rich, dollars), to: empty, amount: kzt(1), want: domain.ErrCurrencyMismatch},
		{name: "счёт получателя в другой валюте", from: rich, to: with(empty, dollars), amount: kzt(1), want: domain.ErrCurrencyMismatch},
		{name: "сумма не в валюте счетов", from: rich, to: empty, amount: domain.Money{Minor: 1, Currency: domain.USD}, want: domain.ErrCurrencyMismatch},
		{name: "у получателя переполнится баланс", from: rich, to: clientAccount(math.MaxInt64, 0), amount: kzt(1), want: domain.ErrOverflow},
		{name: "у банка переполнится минус", from: with(clientAccount(math.MinInt64, 0), overdraft), to: empty, amount: kzt(1), want: domain.ErrOverflow},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got, err := transfer(tt.from, tt.to, tt.amount); !errors.Is(err, tt.want) {
				t.Errorf("posting = %+v, error = %v, want %v", got, err, tt.want)
			}
		})
	}
}

func TestBankAccountMayGoNegative(t *testing.T) {
	t.Parallel()

	bank := clientAccount(0, 0)
	bank.AllowNegative = true
	got, err := transfer(bank, clientAccount(0, 0), kzt(500))
	if err != nil || got.From.BalanceAfter != kzt(-500) {
		t.Errorf("posting = %+v, %v, want the bank at -500", got, err)
	}
}

func TestBookingDateNeverGoesBack(t *testing.T) {
	t.Parallel()

	last := func(day domain.Date) domain.Account {
		a := clientAccount(1000, 0)
		a.LastBookingDate = day
		return a
	}
	sunday := domain.Date{Year: 2027, Month: 1, Day: 17}

	for name, tt := range map[string]struct {
		from, to domain.Account
		want     domain.Date
	}{
		"записей ещё не было":    {from: last(domain.Date{}), to: last(domain.Date{}), want: monday},
		"прошлые записи раньше":  {from: last(sunday), to: last(monday), want: monday},
		"отправитель уже завтра": {from: last(tuesday), to: last(sunday), want: tuesday},
		"получатель уже завтра":  {from: last(monday), to: last(tuesday), want: tuesday},
	} {
		got, err := transfer(tt.from, tt.to, kzt(1))
		if err != nil || got.BookingDate != tt.want {
			t.Errorf("%s: day = %s, error = %v, want %s", name, got.BookingDate, err, tt.want)
		}
	}
}

// Какими бы ни были числа, принятая проводка не создаёт денег, не уводит клиента в
// минус и не трогает замороженное.
func FuzzNewPosting(f *testing.F) {
	f.Add(int64(1000), int64(300), int64(50), int64(700))
	f.Add(int64(1000), int64(300), int64(50), int64(701))
	f.Add(int64(math.MaxInt64), int64(0), int64(math.MaxInt64), int64(1))
	f.Add(int64(1000), int64(0), int64(1000), int64(-1))
	f.Fuzz(func(t *testing.T, fromBalance, held, toBalance, minor int64) {
		if held < 0 || fromBalance < held || toBalance < 0 {
			t.Skip("such accounts are forbidden by the database")
		}
		allowed := minor > 0 && minor <= domain.MaxAmount
		p, err := transfer(clientAccount(fromBalance, held), clientAccount(toBalance, 0), kzt(minor))
		if err != nil {
			enough := fromBalance-held >= minor
			if allowed && enough && !errors.Is(err, domain.ErrOverflow) {
				t.Fatalf("refused with enough money: %v", err)
			}
			return
		}
		if !allowed {
			t.Fatalf("amount %d was accepted", minor)
		}
		if p.From.Amount.Minor+p.To.Amount.Minor != 0 {
			t.Fatalf("entries do not cancel out: %+v", p)
		}
		if p.From.BalanceAfter.Minor < held {
			t.Fatalf("held money was spent: %+v", p)
		}
		if p.From.BalanceAfter.Minor != fromBalance-minor || p.To.BalanceAfter.Minor != toBalance+minor {
			t.Fatalf("wrong balances: %+v", p)
		}
	})
}

func TestNewAmount(t *testing.T) {
	t.Parallel()

	for _, minor := range []int64{1, domain.MaxAmount} {
		if got, err := domain.NewAmount(minor, domain.KZT); err != nil || got != kzt(minor) {
			t.Errorf("NewAmount(%d) = %+v, %v", minor, got, err)
		}
	}
	for _, minor := range []int64{0, -1, domain.MaxAmount + 1, math.MinInt64} {
		if _, err := domain.NewAmount(minor, domain.KZT); !errors.Is(err, domain.ErrInvalidAmount) {
			t.Errorf("NewAmount(%d) error = %v, want ErrInvalidAmount", minor, err)
		}
	}
}

func TestValidateDescription(t *testing.T) {
	t.Parallel()

	for name, s := range map[string]string{
		"пусто": "", "обычное": "Оплата по счёту 15", "400 букв кириллицы": strings.Repeat("я", 400),
	} {
		if err := domain.ValidateDescription(s); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, s := range map[string]string{
		"401 буква": strings.Repeat("я", 401), "нулевой байт": "a\x00b", "перевод строки": "a\nb", "не UTF-8": "a\xffb",
	} {
		if err := domain.ValidateDescription(s); !errors.Is(err, domain.ErrInvalidDescription) {
			t.Errorf("%s: error = %v, want ErrInvalidDescription", name, err)
		}
	}
}
