-- +goose Up
CREATE TABLE accounts (
    id             uuid        PRIMARY KEY DEFAULT uuidv7(),
    iban           char(20)    NOT NULL UNIQUE,
    owner_ref      text        NOT NULL,
    kind           text        NOT NULL CHECK (kind IN ('client', 'system')),
    currency       char(3)     NOT NULL,
    status         text        NOT NULL DEFAULT 'active'
                               CHECK (status IN ('active', 'blocked', 'closed')),
    -- Суммы в тиынах и центах.
    balance        bigint      NOT NULL DEFAULT 0,
    held           bigint      NOT NULL DEFAULT 0 CHECK (held >= 0),
    allow_negative boolean     NOT NULL DEFAULT false,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    -- Клиент не может потратить больше, чем у него есть за вычетом резервов.
    CHECK (allow_negative OR balance - held >= 0),
    -- Минус разрешён только счетам самого банка.
    CHECK (kind = 'system' OR NOT allow_negative),
    -- Нужно, чтобы записи проводок ссылались на счёт вместе с его валютой.
    UNIQUE (id, currency)
);

-- У банка по одному счёту на валюту. Когда горячий счёт разделится на подсчета,
-- это ограничение снимет отдельная миграция.
CREATE UNIQUE INDEX accounts_system_currency_idx ON accounts (currency) WHERE kind = 'system';

-- Номера клиентских счетов. Меньшие номера оставлены счетам банка.
CREATE SEQUENCE iban_seq START WITH 1000;

-- +goose Down
DROP SEQUENCE iban_seq;
DROP TABLE accounts;
