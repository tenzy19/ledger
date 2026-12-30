package postgres_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/tenzy19/ledger/internal/app"
	"github.com/tenzy19/ledger/internal/domain"
)

func testRepeat(t *testing.T, b *books) {
	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 0)
	for name, do := range map[string]func(app.RequestKey) (any, bool, error){
		"открытие счёта": func(key app.RequestKey) (any, bool, error) {
			return b.accounts.Open(t.Context(), key, "client-1", "USD")
		},
		"пополнение": func(key app.RequestKey) (any, bool, error) {
			return b.payments.Deposit(t.Context(), key, app.Deposit{To: bob, Amount: 10, Currency: "KZT"})
		},
		"перевод": func(key app.RequestKey) (any, bool, error) {
			return b.payments.Transfer(t.Context(), key, app.Transfer{From: alice, To: bob, Amount: 300, Currency: "KZT"})
		},
	} {
		key := newKey()
		first, replayed, err := do(key)
		if err != nil || replayed {
			t.Fatalf("%s: replayed = %v, error = %v", name, replayed, err)
		}
		transactions, accounts := b.transactions(t), b.count(t, "accounts")

		// С тех пор многое изменилось, но ответ должен быть прежним.
		if _, err := b.Deposit(t.Context(), app.Deposit{To: alice, Amount: 5, Currency: "KZT"}); err != nil {
			t.Fatal(err)
		}
		b.exec(t, `UPDATE accounts SET status = 'blocked' WHERE kind = 'client'`)
		second, replayed, err := do(key)
		b.exec(t, `UPDATE accounts SET status = 'active'`)

		if err != nil || !replayed || second != first {
			t.Errorf("%s: replayed = %v, error = %v\nsecond = %+v\nfirst  = %+v", name, replayed, err, second, first)
		}
		if b.transactions(t) != transactions+1 || b.count(t, "accounts") != accounts {
			t.Errorf("%s: the repeat has done the work again", name)
		}
	}
	if b.balance(t, alice) != 715 || b.balance(t, bob) != 310 {
		t.Errorf("balances = %d and %d, want 715 and 310", b.balance(t, alice), b.balance(t, bob))
	}
}

func testParallelRepeats(t *testing.T, b *books) {
	const requests = 30
	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 0)
	transactions, accounts := b.transactions(t), b.count(t, "accounts")

	for name, do := range map[string]func(app.RequestKey) (any, bool, error){
		"открытие счёта": func(key app.RequestKey) (any, bool, error) {
			return b.accounts.Open(t.Context(), key, "client-1", "USD")
		},
		"перевод": func(key app.RequestKey) (any, bool, error) {
			return b.payments.Transfer(t.Context(), key, app.Transfer{From: alice, To: bob, Amount: 100, Currency: "KZT"})
		},
	} {
		key := newKey()
		results := make([]any, requests)
		replays := make([]bool, requests)
		var wg sync.WaitGroup
		for i := range requests {
			wg.Go(func() {
				var err error
				if results[i], replays[i], err = do(key); err != nil {
					t.Errorf("%s: %v", name, err)
				}
			})
		}
		wg.Wait()

		originals := 0
		for i, result := range results {
			if result != results[0] {
				t.Errorf("%s: results differ: %+v and %+v", name, result, results[0])
			}
			if !replays[i] {
				originals++
			}
		}
		if originals != 1 {
			t.Errorf("%s: %d requests did the work, want 1", name, originals)
		}
	}

	if got := b.transactions(t) - transactions; got != 1 {
		t.Errorf("new transactions = %d, want 1", got)
	}
	if got := b.count(t, "accounts") - accounts; got != 1 {
		t.Errorf("new accounts = %d, want 1", got)
	}
	if b.balance(t, alice) != 900 || b.balance(t, bob) != 100 {
		t.Errorf("balances = %d and %d, want 900 and 100", b.balance(t, alice), b.balance(t, bob))
	}
}

func testKeyReused(t *testing.T, b *books) {
	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 0)
	key := newKey()
	transfer := app.Transfer{From: alice, To: bob, Amount: 100, Currency: "KZT"}
	if _, _, err := b.payments.Transfer(t.Context(), key, transfer); err != nil {
		t.Fatal(err)
	}

	another := transfer
	another.Amount = 200
	if _, _, err := b.payments.Transfer(t.Context(), key, another); !errors.Is(err, app.ErrKeyReused) {
		t.Errorf("another amount: error = %v, want ErrKeyReused", err)
	}
	if got := b.balance(t, alice); got != 900 {
		t.Errorf("balance = %d, want 900", got)
	}

	// Ключ другого клиента — другой ключ.
	stranger := app.RequestKey{ClientID: "stranger", Key: key.Key}
	own, replayed, err := b.payments.Transfer(t.Context(), stranger, another)
	if err != nil || replayed {
		t.Errorf("another client: replayed = %v, error = %v", replayed, err)
	}
	// И повтор вернёт каждому его собственную квитанцию.
	if again, replayed, err := b.payments.Transfer(t.Context(), stranger, another); err != nil || !replayed || again != own {
		t.Errorf("another client repeats: receipt = %+v, replayed = %v, error = %v\nwant %+v", again, replayed, err, own)
	}
	if got := b.balance(t, alice); got != 700 {
		t.Errorf("balance = %d, want 700", got)
	}
}

func testRefusalFreesTheKey(t *testing.T, b *books) {
	alice, bob := b.open(t, "KZT", 50), b.open(t, "KZT", 0)
	key := newKey()
	transfer := app.Transfer{From: alice, To: bob, Amount: 100, Currency: "KZT"}
	keys := b.count(t, "idempotency_keys")
	for range 2 {
		if _, _, err := b.payments.Transfer(t.Context(), key, transfer); !errors.Is(err, domain.ErrInsufficientFunds) {
			t.Errorf("error = %v, want ErrInsufficientFunds", err)
		}
	}
	if got := b.count(t, "idempotency_keys"); got != keys {
		t.Errorf("keys = %d, want %d", got, keys)
	}

	if _, err := b.Deposit(t.Context(), app.Deposit{To: alice, Amount: 50, Currency: "KZT"}); err != nil {
		t.Fatal(err)
	}
	if _, replayed, err := b.payments.Transfer(t.Context(), key, transfer); err != nil || replayed || b.balance(t, alice) != 0 {
		t.Errorf("replayed = %v, error = %v, balance = %d", replayed, err, b.balance(t, alice))
	}
}

// Первый запрос занял ключ, но закончился откатом. Второй ждал его и теперь должен
// провести перевод сам, а не вернуть пустой ответ.
func testTwinWaitsForRollback(t *testing.T, b *books) {
	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 0)
	key := newKey()
	claimed, release := make(chan struct{}), make(chan struct{})
	boom := errors.New("boom")

	var wg sync.WaitGroup
	wg.Go(func() {
		err := b.store.InTx(t.Context(), func(tx app.Tx) error {
			saved, err := tx.ClaimKey(t.Context(), key, []byte("hash"))
			if saved != nil || err != nil {
				t.Errorf("claim: saved = %+v, error = %v", saved, err)
			}
			close(claimed)
			<-release
			return boom
		})
		if !errors.Is(err, boom) {
			t.Errorf("first request: error = %v, want boom", err)
		}
	})
	<-claimed
	wg.Go(func() {
		receipt, replayed, err := b.payments.Transfer(t.Context(), key, app.Transfer{From: alice, To: bob, Amount: 100, Currency: "KZT"})
		if err != nil || replayed || receipt.FromBalanceAfter.Minor != 900 {
			t.Errorf("second request: receipt = %+v, replayed = %v, error = %v", receipt, replayed, err)
		}
	})
	b.waitForLocks(t, 1)
	close(release)
	wg.Wait()

	if got := b.balance(t, alice); got != 900 {
		t.Errorf("balance = %d, want 900", got)
	}
}

// Экземпляр начал перевод и завис: соединение открыто, а запросов больше нет. База
// должна отменить транзакцию сама, иначе повтор не дождётся ни ключа, ни счетов.
func testAbandonedTransaction(t *testing.T, b *books) {
	var timeout string
	err := b.pool.QueryRow(t.Context(), `SHOW idle_in_transaction_session_timeout`).Scan(&timeout)
	if err != nil || timeout != "5s" {
		t.Errorf("idle timeout = %q, error = %v, want 5s", timeout, err)
	}

	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 0)
	key := newKey()
	// Этому экземпляру срок задан короче, чтобы тест не ждал пять секунд.
	frozen := newStore(open(t, b.pool.Config().ConnString()+"&idle_in_transaction_session_timeout=300"))
	err = frozen.InTx(t.Context(), func(tx app.Tx) error {
		if _, err := tx.ClaimKey(t.Context(), key, []byte("hash")); err != nil {
			return err
		}
		if _, _, err := tx.LockAccounts(t.Context(), alice, bob); err != nil {
			return err
		}

		// Он завис, и клиент повторил запрос через другой экземпляр.
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		_, replayed, err := b.payments.Transfer(ctx, key, app.Transfer{From: alice, To: bob, Amount: 100, Currency: "KZT"})
		if err != nil || replayed {
			t.Errorf("repeat: replayed = %v, error = %v", replayed, err)
		}

		// Он очнулся и продолжает, но транзакции уже нет.
		return tx.SaveResult(t.Context(), key, []byte(`{}`))
	})
	if !errors.Is(err, app.ErrUnavailable) {
		t.Errorf("abandoned transaction: error = %v, want ErrUnavailable", err)
	}
	if got := b.balance(t, alice); got != 900 {
		t.Errorf("balance = %d, want 900", got)
	}
}

func testDeleteKeys(t *testing.T, b *books) {
	const lifetime = 72 * time.Hour
	b.exec(t, `DELETE FROM idempotency_keys`)
	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 0)
	transfer := app.Transfer{From: alice, To: bob, Amount: 100, Currency: "KZT"}
	// send выполняет запрос и делает его ключ старше.
	send := func(age time.Duration) app.RequestKey {
		t.Helper()
		key := newKey()
		if _, _, err := b.payments.Transfer(t.Context(), key, transfer); err != nil {
			t.Fatal(err)
		}
		b.exec(t, `UPDATE idempotency_keys SET created_at = now() - $2::interval WHERE key = $1`, key.Key, age)
		return key
	}
	fresh := send(lifetime - time.Minute)
	send(lifetime + time.Minute)
	send(lifetime + 2*time.Minute)
	oldest := send(lifetime + time.Hour)
	others := b.count(t, "idempotency_keys") - 4

	// Ключ, занятый другой транзакцией, пропускаем, а не ждём.
	err := b.store.InTx(t.Context(), func(tx app.Tx) error {
		if err := tx.SaveResult(t.Context(), oldest, []byte(`{}`)); err != nil {
			return err
		}
		deleted, err := b.store.DeleteKeys(t.Context(), lifetime, 1)
		if err != nil || deleted != 1 {
			t.Errorf("limited: deleted = %d, error = %v, want 1", deleted, err)
		}
		return errors.New("roll back")
	})
	if err == nil {
		t.Error("the transaction must be rolled back")
	}
	for _, want := range []int{2, 0} {
		if deleted, err := b.store.DeleteKeys(t.Context(), lifetime, 1000); err != nil || deleted != want {
			t.Errorf("deleted = %d, error = %v, want %d", deleted, err, want)
		}
	}
	if got := b.count(t, "idempotency_keys"); got != others+1 {
		t.Errorf("keys left = %d, want %d", got, others+1)
	}

	// Свежий ключ ещё узнаётся, а забытый снова двигает деньги.
	if _, replayed, err := b.payments.Transfer(t.Context(), fresh, transfer); err != nil || !replayed {
		t.Errorf("fresh key: replayed = %v, error = %v", replayed, err)
	}
	if _, replayed, err := b.payments.Transfer(t.Context(), oldest, transfer); err != nil || replayed {
		t.Errorf("forgotten key: replayed = %v, error = %v", replayed, err)
	}
}

// INSERT увидел старый ключ, а до чтения его удалил воркер. Поймать этот миг случайно
// нельзя, поэтому воркера изображает триггер: он срабатывает сразу после INSERT.
func testKeyVanishes(t *testing.T, b *books) {
	alice, bob := b.open(t, "KZT", 1_000), b.open(t, "KZT", 0)
	transfer := app.Transfer{From: alice, To: bob, Amount: 100, Currency: "KZT"}
	key := newKey()
	if _, _, err := b.payments.Transfer(t.Context(), key, transfer); err != nil {
		t.Fatal(err)
	}
	b.exec(t, `UPDATE idempotency_keys SET created_at = now() - interval '73 hours' WHERE key = $1`, key.Key)
	b.exec(t, `CREATE FUNCTION sweep() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN DELETE FROM idempotency_keys WHERE created_at < now() - interval '72 hours'; RETURN NULL; END $$`)
	b.exec(t, `CREATE TRIGGER sweep AFTER INSERT ON idempotency_keys FOR EACH STATEMENT EXECUTE FUNCTION sweep()`)
	defer b.exec(t, `DROP FUNCTION sweep CASCADE`)

	if _, replayed, err := b.payments.Transfer(t.Context(), key, transfer); err != nil || replayed {
		t.Errorf("replayed = %v, error = %v", replayed, err)
	}
	if got := b.balance(t, alice); got != 800 {
		t.Errorf("balance = %d, want 800", got)
	}

	// Итог нельзя записать под ключом, который никто не занимал.
	err := b.store.InTx(t.Context(), func(tx app.Tx) error {
		return tx.SaveResult(t.Context(), app.RequestKey{ClientID: "test", Key: uuid.NewV7().String()}, []byte(`{}`))
	})
	if err == nil || errors.Is(err, app.ErrUnavailable) {
		t.Errorf("result without a key: error = %v, want a permanent error", err)
	}
}
