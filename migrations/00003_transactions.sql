-- +goose Up
-- День последней записи счёта. Как и balance, это копия данных из entries: она
-- читается вместе с заблокированным счётом и не даёт новой записи получить
-- более ранний день, см. docs/adr/0003-entries-booking-date.md.
ALTER TABLE accounts ADD COLUMN last_booking_date date;

-- Проводка: одно событие с деньгами. Виды capture и reversal появятся на этапе 4.
CREATE TABLE transactions (
    id           uuid        PRIMARY KEY DEFAULT uuidv7(),
    kind         text        NOT NULL CHECK (kind IN ('deposit', 'transfer', 'capture', 'reversal')),
    -- Одну проводку нельзя вернуть дважды, даже если два запроса пришли вместе.
    reverses_id  uuid        UNIQUE REFERENCES transactions (id),
    description  text        NOT NULL DEFAULT '',
    booking_date date        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    CHECK ((kind = 'reversal') = (reverses_id IS NOT NULL)),
    -- Нужно, чтобы записи ссылались на проводку вместе с её днём.
    UNIQUE (id, booking_date)
);

-- Запись: изменение одного счёта в составе проводки. Порядок записей счёта задаёт
-- id, а не created_at: now() возвращает время начала транзакции.
CREATE TABLE entries (
    id             bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    transaction_id uuid        NOT NULL,
    booking_date   date        NOT NULL,
    account_id     uuid        NOT NULL,
    currency       char(3)     NOT NULL,
    amount         bigint      NOT NULL CHECK (amount <> 0),
    balance_after  bigint      NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    -- День записи не может разойтись с днём проводки.
    FOREIGN KEY (transaction_id, booking_date) REFERENCES transactions (id, booking_date),
    -- Доллары нельзя записать на тенговый счёт.
    FOREIGN KEY (account_id, currency) REFERENCES accounts (id, currency)
);
CREATE INDEX entries_account_idx     ON entries (account_id, booking_date, id);
CREATE INDEX entries_transaction_idx ON entries (transaction_id);

-- Обе проверки отложены до COMMIT: пока записаны не все записи, сумма не нулевая.
-- +goose StatementBegin
CREATE FUNCTION entries_must_balance() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM entries
        WHERE transaction_id = NEW.transaction_id
        GROUP BY currency
        HAVING sum(amount) <> 0
    ) THEN
        RAISE EXCEPTION 'transaction % is not balanced', NEW.transaction_id
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER entries_balanced
    AFTER INSERT ON entries DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION entries_must_balance();

-- Проводка без записей прошла бы проверку выше: проверять было бы нечего.
-- +goose StatementBegin
CREATE FUNCTION transaction_must_have_entries() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM entries WHERE transaction_id = NEW.id) THEN
        RAISE EXCEPTION 'transaction % has no entries', NEW.id
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE CONSTRAINT TRIGGER transactions_have_entries
    AFTER INSERT ON transactions DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION transaction_must_have_entries();

-- Ошибка исправляется новой проводкой, а не правкой старой. Триггеры срабатывают
-- на команду: TRUNCATE не затрагивает строки по одной, и FOR EACH ROW его пропустил бы.
-- +goose StatementBegin
CREATE FUNCTION forbid_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME;
END $$;
-- +goose StatementEnd
CREATE TRIGGER entries_append_only
    BEFORE UPDATE OR DELETE OR TRUNCATE ON entries
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_change();
CREATE TRIGGER transactions_append_only
    BEFORE UPDATE OR DELETE OR TRUNCATE ON transactions
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_change();

-- +goose Down
-- Откат стёр бы историю денег, а балансы остались бы прежними. Поэтому он разрешён,
-- только пока проводок нет.
-- +goose StatementBegin
DO $$
BEGIN
    LOCK TABLE transactions IN ACCESS EXCLUSIVE MODE;
    IF EXISTS (SELECT 1 FROM transactions) THEN
        RAISE EXCEPTION 'transactions is not empty, rolling back would erase the history of money';
    END IF;
END $$;
-- +goose StatementEnd
DROP TABLE entries;
DROP TABLE transactions;
DROP FUNCTION forbid_change();
DROP FUNCTION transaction_must_have_entries();
DROP FUNCTION entries_must_balance();
ALTER TABLE accounts DROP COLUMN last_booking_date;
