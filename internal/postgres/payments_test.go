package postgres_test

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
	"github.com/tenzy19/ledger/internal/postgres"
	"github.com/tenzy19/ledger/internal/postgres/pgtest"
	"github.com/tenzy19/ledger/migrations"
)

// Полночь 18 января 2027 года в Алматы.
var midnight = time.Date(2027, 1, 17, 19, 0, 0, 0, time.UTC)

// timeMachine — хранилище, которому кажется, что часы базы переведены. Идут они как
// обычно, поэтому видно, в какой момент на них посмотрели.
type timeMachine struct {
	*postgres.Store
	pool  *pgxpool.Pool
	shift time.Duration
}

// set переводит часы: сейчас at. Отсчёт от времени базы, а не теста: в Docker они
// расходятся.
func (m *timeMachine) set(t *testing.T, at time.Time) {
	t.Helper()
	var now time.Time
	if err := m.pool.QueryRow(t.Context(), `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	m.shift = at.Sub(now)
}

func (m *timeMachine) InTx(ctx context.Context, fn func(app.Tx) error) error {
	return m.Store.InTx(ctx, func(tx app.Tx) error { return fn(shiftedTx{tx, m.shift}) })
}

type shiftedTx struct {
	app.Tx
	shift time.Duration
}

func (t shiftedTx) LockAccounts(ctx context.Context, ids ...uuid.UUID) ([]domain.Account, time.Time, error) {
	accounts, now, err := t.Tx.LockAccounts(ctx, ids...)
	return accounts, now.Add(t.shift), err
}

// books — сервис на настоящей базе и всё, что нужно тестам, чтобы его проверить.
type books struct {
	payments *app.Payments
	accounts *app.Accounts
	store    *timeMachine
	pool     *pgxpool.Pool
}

// newKey возвращает ключ, под которым ещё ничего не присылали.
func newKey() app.RequestKey {
	return app.RequestKey{ClientID: "test", Key: uuid.NewV7().String()}
}

// Deposit пополняет счёт новым запросом.
func (b *books) Deposit(ctx context.Context, d app.Deposit) (app.Receipt, error) {
	receipt, _, err := b.payments.Deposit(ctx, newKey(), d)
	return receipt, err
}

// Transfer переводит деньги новым запросом.
func (b *books) Transfer(ctx context.Context, t app.Transfer) (app.Receipt, error) {
	receipt, _, err := b.payments.Transfer(ctx, newKey(), t)
	return receipt, err
}

// Все проверки идут на одном контейнере и по очереди. После каждой учёт обязан
// сойтись.
func TestPayments(t *testing.T) {
	t.Parallel()

	pool := open(t, pgtest.Start(t)+"&pool_max_conns=32")
	migrate(t, pool)
	store := &timeMachine{Store: newStore(pool), pool: pool}
	payments, err := app.NewPayments(store)
	if err != nil {
		t.Fatal(err)
	}
	b := &books{payments: payments, accounts: app.NewAccounts(store), store: store, pool: pool}

	for _, tt := range []struct {
		name string
		run  func(*testing.T, *books)
	}{
		{"пополнение приходит со счёта банка", testDeposit},
		{"перевод двигает деньги и пишет две записи", testTransfer},
		{"отказ ничего не меняет", testRefusals},
		{"ошибка после проводки откатывает её", testRollback},
		{"1000 параллельных переводов между 10 счетами", testParallelTransfers},
		{"50 параллельных списаний: проходит ровно 10", testParallelWithdrawals},
		{"встречные переводы не попадают во взаимную блокировку", testOppositeTransfers},
		{"после взаимной блокировки транзакция повторяется", testDeadlock},
		{"повторов не больше трёх", testRetries},
		{"повтор запроса не двигает деньги", testRepeat},
		{"30 одновременных запросов с одним ключом", testParallelRepeats},
		{"тот же ключ с другим запросом", testKeyReused},
		{"отказ освобождает ключ", testRefusalFreesTheKey},
		{"двойник ждёт исхода первого запроса", testTwinWaitsForRollback},
		{"брошенная транзакция не держит ключ и счета", testAbandonedTransaction},
		{"старые ключи удаляются", testDeleteKeys},
		{"ключ удалили посреди запроса", testKeyVanishes},
		{"день определяется после блокировки", testDayAfterLock},
		{"день счёта не идёт назад", testDayNeverGoesBack},
		{"база сама не даёт испортить проводки", testDatabaseGuards},
		{"откат миграции не стирает проводки", testMigrationKeepsMoney},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store.set(t, midnight.Add(-12*time.Hour))
			tt.run(t, b)
			b.check(t)
		})
	}
}

func testDeposit(t *testing.T, b *books) {
	bankBefore := b.bank(t, "KZT").Balance.Minor
	client := b.open(t, "KZT", 0)

	receipt, err := b.Deposit(t.Context(), app.Deposit{To: client, Amount: 150_000, Currency: "KZT", Description: "Касса"})
	if err != nil {
		t.Fatal(err)
	}

	if got := b.balance(t, client); got != 150_000 {
		t.Errorf("client balance = %d", got)
	}
	if got := b.bank(t, "KZT").Balance.Minor; got != bankBefore-150_000 {
		t.Errorf("bank balance = %d, want %d", got, bankBefore-150_000)
	}
	if got := receipt.BookingDate.String(); got != "2027-01-17" {
		t.Errorf("booking date = %s", got)
	}
	var kind, description string
	var day time.Time
	err = b.pool.QueryRow(t.Context(), `SELECT kind, description, booking_date FROM transactions WHERE id = $1`,
		[16]byte(receipt.TransactionID)).Scan(&kind, &description, &day)
	if err != nil || kind != "deposit" || description != "Касса" || domain.DateOf(day) != receipt.BookingDate {
		t.Errorf("transaction = %q, %q, %v, error = %v", kind, description, day, err)
	}
}

func testTransfer(t *testing.T, b *books) {
	alice, bob := b.open(t, "USD", 1_000), b.open(t, "USD", 5)
	receipt, err := b.Transfer(t.Context(), app.Transfer{From: alice, To: bob, Amount: 300, Currency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	if want := (domain.Money{Minor: 700, Currency: domain.USD}); receipt.FromBalanceAfter != want {
		t.Errorf("from balance after = %+v", receipt.FromBalanceAfter)
	}

	type entry struct{ Amount, BalanceAfter int64 }
	rows, err := b.pool.Query(t.Context(), `SELECT account_id, amount, balance_after FROM entries WHERE transaction_id = $1`,
		[16]byte(receipt.TransactionID))
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]entry{}
	var id [16]byte
	var e entry
	if _, err := pgx.ForEachRow(rows, []any{&id, &e.Amount, &e.BalanceAfter}, func() error {
		got[id] = e
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[alice] != (entry{-300, 700}) || got[bob] != (entry{300, 305}) {
		t.Errorf("entries = %+v", got)
	}
}

func testRefusals(t *testing.T, b *books) {
	alice, bob, dollars := b.open(t, "KZT", 1_000), b.open(t, "KZT", 0), b.open(t, "USD", 0)
	blocked, frozen := b.open(t, "KZT", 1_000), b.open(t, "KZT", 1_000)
	b.exec(t, `UPDATE accounts SET status = 'blocked' WHERE id = $1`, [16]byte(blocked))
	b.exec(t, `UPDATE accounts SET held = 300 WHERE id = $1`, [16]byte(frozen))
	bank := b.bank(t, "KZT").ID
	before := b.transactions(t)

	tests := []struct {
		name     string
		from, to uuid.UUID
		amount   int64
		currency string
		want     error
	}{
		{name: "не хватает денег", from: alice, to: bob, amount: 1_001, want: domain.ErrInsufficientFunds},
		{name: "хватило бы без резерва", from: frozen, to: bob, amount: 701, want: domain.ErrInsufficientFunds},
		{name: "отправитель заблокирован", from: blocked, to: bob, amount: 1, want: domain.ErrAccountNotActive},
		{name: "получатель заблокирован", from: alice, to: blocked, amount: 1, want: domain.ErrAccountNotActive},
		{name: "счёт получателя в долларах", from: alice, to: dollars, amount: 1, want: domain.ErrCurrencyMismatch},
		{name: "сумма в долларах", from: alice, to: bob, amount: 1, currency: "USD", want: domain.ErrCurrencyMismatch},
		{name: "нет отправителя", from: uuid.NewV7(), to: bob, amount: 1, want: domain.ErrAccountNotFound},
		{name: "нет получателя", from: alice, to: uuid.NewV7(), amount: 1, want: domain.ErrAccountNotFound},
		{name: "со счёта банка", from: bank, to: bob, amount: 1, want: domain.ErrAccountNotFound},
	}
	for _, tt := range tests {
		if tt.currency == "" {
			tt.currency = "KZT"
		}
		_, err := b.Transfer(t.Context(), app.Transfer{From: tt.from, To: tt.to, Amount: tt.amount, Currency: tt.currency})
		if !errors.Is(err, tt.want) {
			t.Errorf("%s: error = %v, want %v", tt.name, err, tt.want)
		}
	}
	for name, tt := range map[string]struct {
		to   uuid.UUID
		want error
	}{
		"нет счёта":              {to: uuid.NewV7(), want: domain.ErrAccountNotFound},
		"счёт в другой валюте":   {to: dollars, want: domain.ErrCurrencyMismatch},
		"счёт заблокирован":      {to: blocked, want: domain.ErrAccountNotActive},
		"счёт самого банка":      {to: bank, want: domain.ErrAccountNotFound},
		"другой счёт того банка": {to: b.bank(t, "USD").ID, want: domain.ErrAccountNotFound},
	} {
		if _, err := b.Deposit(t.Context(), app.Deposit{To: tt.to, Amount: 1, Currency: "KZT"}); !errors.Is(err, tt.want) {
			t.Errorf("deposit, %s: error = %v, want %v", name, err, tt.want)
		}
	}

	if got := b.transactions(t); got != before {
		t.Errorf("transactions = %d, want %d", got, before)
	}
	if b.balance(t, alice) != 1_000 || b.balance(t, bob) != 0 {
		t.Errorf("balances changed: %d, %d", b.balance(t, alice), b.balance(t, bob))
	}
	b.exec(t, `UPDATE accounts SET held = 0 WHERE id = $1`, [16]byte(frozen))
}

func testRollback(t *testing.T, b *books) {
	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 0)
	before := b.transactions(t)
	boom := errors.New("boom")

	err := b.store.InTx(t.Context(), func(tx app.Tx) error {
		if err := b.post(t.Context(), tx, alice, bob, 400); err != nil {
			return err
		}
		return boom
	})

	if !errors.Is(err, boom) {
		t.Errorf("error = %v, want boom", err)
	}
	if b.transactions(t) != before || b.balance(t, alice) != 1_000 || b.balance(t, bob) != 0 {
		t.Error("the posting survived the rollback")
	}

	// Вторая проводка по тем же прочитанным остаткам означала бы, что в коде забыли
	// блокировку. Такая запись не должна пройти.
	err = b.store.InTx(t.Context(), func(tx app.Tx) error {
		accounts, now, err := tx.LockAccounts(t.Context(), alice, bob)
		if err != nil {
			return err
		}
		amount := domain.Money{Minor: 100, Currency: domain.KZT}
		stale, err := domain.NewPosting(domain.TransactionTransfer, accounts[0], accounts[1], amount, "", domain.DateOf(now))
		if err != nil {
			return err
		}
		if _, err := tx.Post(t.Context(), stale); err != nil {
			t.Errorf("first post: %v", err)
		}
		_, err = tx.Post(t.Context(), stale)
		return err
	})
	if err == nil || errors.Is(err, app.ErrUnavailable) || b.balance(t, alice) != 1_000 {
		t.Errorf("stale posting: error = %v, balance = %d, want a permanent error", err, b.balance(t, alice))
	}
}

func testParallelTransfers(t *testing.T, b *books) {
	const accounts, transfers, funds = 10, 1_000, 100_000
	ids := make([]uuid.UUID, accounts)
	for i := range ids {
		ids[i] = b.open(t, "KZT", funds)
	}
	before := b.transactions(t)

	var wg sync.WaitGroup
	for range transfers {
		wg.Go(func() {
			from := rand.IntN(accounts)                         //nolint:gosec // случайность здесь не для защиты
			to := (from + 1 + rand.IntN(accounts-1)) % accounts //nolint:gosec // то же
			amount := 1 + rand.Int64N(funds/transfers)          //nolint:gosec // то же
			if _, err := b.Transfer(t.Context(), app.Transfer{From: ids[from], To: ids[to], Amount: amount, Currency: "KZT"}); err != nil {
				t.Errorf("transfer: %v", err)
			}
		})
	}
	wg.Wait()

	var total int64
	for _, id := range ids {
		total += b.balance(t, id)
	}
	if total != accounts*funds {
		t.Errorf("total = %d, want %d", total, accounts*funds)
	}
	if got := b.transactions(t) - before; got != transfers {
		t.Errorf("transactions = %d, want %d", got, transfers)
	}
}

func testParallelWithdrawals(t *testing.T, b *books) {
	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 0)

	var passed, refused atomic.Int64
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			_, err := b.Transfer(t.Context(), app.Transfer{From: alice, To: bob, Amount: 100, Currency: "KZT"})
			switch {
			case err == nil:
				passed.Add(1)
			case errors.Is(err, domain.ErrInsufficientFunds):
				refused.Add(1)
			default:
				t.Errorf("transfer: %v", err)
			}
		})
	}
	wg.Wait()

	if passed.Load() != 10 || refused.Load() != 40 || b.balance(t, alice) != 0 || b.balance(t, bob) != 1_000 {
		t.Errorf("passed = %d, refused = %d, balances = %d and %d",
			passed.Load(), refused.Load(), b.balance(t, alice), b.balance(t, bob))
	}
}

func testOppositeTransfers(t *testing.T, b *books) {
	const workers, each = 32, 1_000
	alice, bob := b.open(t, "KZT", each), b.open(t, "KZT", each)

	jobs := make(chan app.Transfer)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for job := range jobs {
				if _, err := b.Transfer(t.Context(), job); err != nil {
					t.Errorf("transfer: %v", err)
				}
			}
		})
	}
	for range each {
		jobs <- app.Transfer{From: alice, To: bob, Amount: 1, Currency: "KZT"}
		jobs <- app.Transfer{From: bob, To: alice, Amount: 1, Currency: "KZT"}
	}
	close(jobs)
	wg.Wait()

	if b.balance(t, alice) != each || b.balance(t, bob) != each {
		t.Errorf("balances = %d and %d, want %d", b.balance(t, alice), b.balance(t, bob), each)
	}
}

// Две транзакции берут по одному счёту и просят второй. LockAccounts так не делает,
// поэтому круг собран вручную. База разрывает его, откатив одну из транзакций. Она
// должна выполниться заново, и вызывающие ничего не заметят.
func testDeadlock(t *testing.T, b *books) {
	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 1_000)

	var holding, wg sync.WaitGroup
	holding.Add(2)
	var attempts atomic.Int64
	for _, order := range [][2]uuid.UUID{{alice, bob}, {bob, alice}} {
		wg.Go(func() {
			meet := sync.OnceFunc(func() {
				holding.Done()
				holding.Wait()
			})
			err := b.store.InTx(t.Context(), func(tx app.Tx) error {
				attempts.Add(1)
				if _, _, err := tx.LockAccounts(t.Context(), order[0]); err != nil {
					return err
				}
				meet()
				if _, _, err := tx.LockAccounts(t.Context(), order[1]); err != nil {
					return err
				}
				return b.post(t.Context(), tx, order[0], order[1], 100)
			})
			if err != nil {
				t.Errorf("transaction: %v", err)
			}
		})
	}
	wg.Wait()

	if got := attempts.Load(); got != 3 {
		t.Errorf("attempts = %d, want 3: two transactions and one retry", got)
	}
	// Повтор не должен провести деньги дважды.
	if b.balance(t, alice) != 1_000 || b.balance(t, bob) != 1_000 {
		t.Errorf("balances = %d and %d, want 1000", b.balance(t, alice), b.balance(t, bob))
	}
}

func testRetries(t *testing.T, b *books) {
	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 0)

	for _, tt := range []struct {
		name     string
		err      error
		attempts int
		busy     bool // клиенту предлагаем повторить самому
	}{
		{name: "взаимная блокировка", err: &pgconn.PgError{Code: "40P01"}, attempts: 4, busy: true},
		{name: "конфликт сериализации", err: &pgconn.PgError{Code: "40001"}, attempts: 4, busy: true},
		// Прошёл ли COMMIT, неизвестно, поэтому сами такое не повторяем.
		{name: "исход неизвестен", err: &pgconn.PgError{Code: "40003"}, attempts: 1, busy: true},
		{name: "сервер остановлен", err: &pgconn.PgError{Code: "57P01"}, attempts: 1, busy: true},
		{name: "нарушено ограничение", err: &pgconn.PgError{Code: "23514"}, attempts: 1},
		{name: "отказ сценария", err: domain.ErrInsufficientFunds, attempts: 1},
	} {
		attempts := 0
		err := b.store.InTx(t.Context(), func(tx app.Tx) error {
			attempts++
			if err := b.post(t.Context(), tx, alice, bob, 100); err != nil {
				t.Errorf("%s: %v", tt.name, err)
			}
			return tt.err
		})
		if attempts != tt.attempts || !errors.Is(err, tt.err) || errors.Is(err, app.ErrUnavailable) != tt.busy {
			t.Errorf("%s: attempts = %d, error = %v", tt.name, attempts, err)
		}
	}
	if got := b.balance(t, alice); got != 1_000 {
		t.Errorf("balance = %d: a failed attempt has left a trace", got)
	}

	// Срок запроса вышел во время попытки: новая уже никому не нужна.
	ctx, cancel := context.WithCancel(t.Context())
	attempts := 0
	err := b.store.InTx(ctx, func(app.Tx) error {
		attempts++
		cancel()
		return &pgconn.PgError{Code: "40P01"}
	})
	if attempts != 1 || !errors.Is(err, app.ErrUnavailable) {
		t.Errorf("canceled request: attempts = %d, error = %v", attempts, err)
	}
}

// Перевод встаёт в очередь за секунду до полуночи, а блокировку получает уже
// после неё. Записаться он должен новым днём.
func testDayAfterLock(t *testing.T, b *books) {
	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 0)

	locker, err := b.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locker.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := locker.Exec(t.Context(), `SELECT 1 FROM accounts WHERE id = $1 FOR UPDATE`, [16]byte(alice)); err != nil {
		t.Fatal(err)
	}

	type result struct {
		receipt app.Receipt
		err     error
	}
	done := make(chan result, 1)
	b.store.set(t, midnight.Add(-time.Second))
	go func() {
		receipt, err := b.Transfer(t.Context(), app.Transfer{From: alice, To: bob, Amount: 1, Currency: "KZT"})
		done <- result{receipt, err}
	}()
	b.waitForLocks(t, 1)

	time.Sleep(1100 * time.Millisecond) // полночь наступает, пока перевод ждёт
	if err := locker.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.err != nil || got.receipt.BookingDate.String() != "2027-01-18" {
		t.Errorf("booking date = %s, error = %v, want 2027-01-18", got.receipt.BookingDate, got.err)
	}
}

// Новый день уже начался, и тут часы базы отступили назад.
func testDayNeverGoesBack(t *testing.T, b *books) {
	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 1_000)
	pay := func(from, to uuid.UUID) string {
		t.Helper()
		receipt, err := b.Transfer(t.Context(), app.Transfer{From: from, To: to, Amount: 1, Currency: "KZT"})
		if err != nil {
			t.Fatal(err)
		}
		return receipt.BookingDate.String()
	}

	b.store.set(t, midnight.Add(time.Hour))
	if got := pay(alice, bob); got != "2027-01-18" {
		t.Errorf("first transfer = %s", got)
	}
	b.store.set(t, midnight.Add(-time.Hour))
	if got := pay(bob, alice); got != "2027-01-18" {
		t.Errorf("transfer after the clock went back = %s, want 2027-01-18", got)
	}
}

func testDatabaseGuards(t *testing.T, b *books) {
	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 0)
	dollars := b.open(t, "USD", 0)
	const (
		checkViolation, foreignKeyViolation, raised = "23514", "23503", "P0001"
		day                                         = "2027-01-17"
	)
	type entry struct {
		account       uuid.UUID
		day, currency string
		amount        int64
	}
	// post пишет проводку в обход кода сервиса и подтверждает её.
	post := func(ctx context.Context, entries ...entry) error {
		return pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
			var id [16]byte
			err := tx.QueryRow(ctx, `INSERT INTO transactions (kind, booking_date) VALUES ('transfer', $1) RETURNING id`, day).Scan(&id)
			if err != nil {
				return err
			}
			for _, e := range entries {
				if _, err := tx.Exec(ctx,
					`INSERT INTO entries (transaction_id, booking_date, account_id, currency, amount, balance_after)
					 VALUES ($1, $2, $3, $4, $5, 0)`, id, e.day, [16]byte(e.account), e.currency, e.amount); err != nil {
					return err
				}
			}
			return nil
		})
	}
	exec := func(sql string) error {
		_, err := b.pool.Exec(t.Context(), sql)
		return err
	}

	for _, tt := range []struct {
		name string
		err  error
		code string
	}{
		{"сумма не нулевая", post(t.Context(), entry{alice, day, "KZT", -100}, entry{bob, day, "KZT", 99}), checkViolation},
		{"валюты сводятся только вместе", post(t.Context(), entry{alice, day, "KZT", -100}, entry{dollars, day, "USD", 100}), checkViolation},
		{"проводка без записей", post(t.Context()), checkViolation},
		{"нулевая запись", post(t.Context(), entry{alice, day, "KZT", 0}), checkViolation},
		{"доллары на тенговый счёт", post(t.Context(), entry{alice, day, "USD", -1}), foreignKeyViolation},
		{"день записи не как у проводки", post(t.Context(), entry{alice, "2027-01-18", "KZT", -1}), foreignKeyViolation},
		{"правка записи", exec(`UPDATE entries SET amount = 1`), raised},
		{"удаление записи", exec(`DELETE FROM entries`), raised},
		{"очистка записей", exec(`TRUNCATE entries`), raised},
		{"правка проводки", exec(`UPDATE transactions SET description = 'x'`), raised},
		{"удаление проводки", exec(`DELETE FROM transactions`), raised},
		{"очистка проводок", exec(`TRUNCATE transactions CASCADE`), raised},
	} {
		var pgErr *pgconn.PgError
		if !errors.As(tt.err, &pgErr) || pgErr.Code != tt.code {
			t.Errorf("%s: error = %v, want SQLSTATE %s", tt.name, tt.err, tt.code)
		}
	}
}

// Откат удалил бы записи, а балансы оставил, и учёт перестал бы сходиться.
func testMigrationKeepsMoney(t *testing.T, b *books) {
	before := b.transactions(t)
	db := stdlib.OpenDBFromPool(b.pool)
	defer func() { _ = db.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(t.Context(), 2); err == nil {
		t.Error("the migration was rolled back together with the money")
	}
	if got := b.transactions(t); got != before {
		t.Errorf("transactions = %d, want %d", got, before)
	}
	migrate(t, b.pool) // более поздние миграции успели откатиться
}

// check проверяет правила учёта по всей базе.
func (b *books) check(t *testing.T) {
	t.Helper()
	for name, sql := range map[string]string{
		"сумма записей проводки не нулевая": `SELECT 1 FROM entries GROUP BY transaction_id, currency HAVING sum(amount) <> 0`,
		"баланс не равен сумме записей": `SELECT 1 FROM accounts a LEFT JOIN entries e ON e.account_id = a.id
			GROUP BY a.id HAVING a.balance <> coalesce(sum(e.amount), 0)`,
		"клиент потратил больше доступного": `SELECT 1 FROM accounts WHERE kind = 'client' AND balance - held < 0`,
		"последний день счёта не как в записях": `SELECT 1 FROM accounts a LEFT JOIN entries e ON e.account_id = a.id
			GROUP BY a.id HAVING a.last_booking_date IS DISTINCT FROM max(e.booking_date)`,
		"остатки в записях не складываются": `SELECT 1 FROM (
			SELECT balance_after - sum(amount) OVER (PARTITION BY account_id ORDER BY id) AS diff FROM entries) WHERE diff <> 0`,
		"ключ без итога операции": `SELECT 1 FROM idempotency_keys WHERE result IS NULL`,
		"поздняя запись с ранним днём": `SELECT 1 FROM (
			SELECT booking_date - lag(booking_date) OVER (PARTITION BY account_id ORDER BY id) AS days FROM entries) WHERE days < 0`,
	} {
		var broken int
		if err := b.pool.QueryRow(t.Context(), `SELECT count(*) FROM (`+sql+`)`).Scan(&broken); err != nil || broken != 0 {
			t.Errorf("%s: rows = %d, error = %v", name, broken, err)
		}
	}
}

// open открывает счёт и, если нужно, пополняет его.
func (b *books) open(t *testing.T, currency string, funds int64) uuid.UUID {
	t.Helper()
	account, _, err := b.accounts.Open(t.Context(), newKey(), "client", currency)
	if err != nil {
		t.Fatal(err)
	}
	if funds > 0 {
		if _, err := b.Deposit(t.Context(), app.Deposit{To: account.ID, Amount: funds, Currency: currency}); err != nil {
			t.Fatal(err)
		}
	}
	return account.ID
}

// post переводит деньги внутри чужой транзакции.
func (b *books) post(ctx context.Context, tx app.Tx, from, to uuid.UUID, minor int64) error {
	accounts, now, err := tx.LockAccounts(ctx, from, to)
	if err != nil {
		return err
	}
	amount := domain.Money{Minor: minor, Currency: accounts[0].Currency()}
	posting, err := domain.NewPosting(domain.TransactionTransfer, accounts[0], accounts[1], amount, "", domain.DateOf(now))
	if err != nil {
		return err
	}
	_, err = tx.Post(ctx, posting)
	return err
}

func (b *books) balance(t *testing.T, id uuid.UUID) int64 {
	t.Helper()
	account, err := b.accounts.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return account.Balance.Minor
}

func (b *books) bank(t *testing.T, currency string) domain.Account {
	t.Helper()
	var id [16]byte
	err := b.pool.QueryRow(t.Context(), `SELECT id FROM accounts WHERE kind = 'system' AND currency = $1`, currency).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	account, err := b.accounts.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return account
}

func (b *books) transactions(t *testing.T) int {
	t.Helper()
	return b.count(t, "transactions")
}

func (b *books) count(t *testing.T, table string) int {
	t.Helper()
	var count int
	if err := b.pool.QueryRow(t.Context(), `SELECT count(*) FROM `+table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (b *books) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := b.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// waitForLocks ждёт, пока в базе не встанут в очередь за блокировкой столько запросов.
func (b *books) waitForLocks(t *testing.T, want int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting int
		err := b.pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_locks WHERE NOT granted`).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for a lock: %d, want %d", waiting, want)
		}
	}
}
