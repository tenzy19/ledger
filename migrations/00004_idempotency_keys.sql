-- +goose Up
-- Выполненные запросы. Ключ занимается в той же транзакции, что и сама операция,
-- поэтому они либо есть в базе оба, либо нет обоих, см. docs/adr/0005-idempotency.md.
CREATE TABLE idempotency_keys (
    client_id    text        NOT NULL,
    key          text        NOT NULL,
    -- SHA-256 от операции и её полей. По нему видно, что под старым ключом пришёл
    -- другой запрос.
    request_hash bytea       NOT NULL,
    -- Итог операции. Пустым он бывает только внутри транзакции, до её COMMIT.
    result       jsonb,
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (client_id, key)
);
-- По нему воркер находит ключи, которые пора удалить.
CREATE INDEX idempotency_keys_created_idx ON idempotency_keys (created_at);

-- +goose Down
-- Вместе с таблицей забываются и ключи: повтор запроса, выполненного до отката,
-- проведёт операцию ещё раз.
DROP TABLE idempotency_keys;
