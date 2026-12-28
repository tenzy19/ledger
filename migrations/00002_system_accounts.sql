-- +goose Up
-- Счета банка: с них приходят пополнения, поэтому им разрешён минус.
-- Их номера 1 и 2, контрольные цифры посчитаны заранее, тест сверяет их с кодом.
INSERT INTO accounts (iban, owner_ref, kind, currency, allow_negative)
VALUES ('KZ699990000000000001', 'bank', 'system', 'KZT', true),
       ('KZ429990000000000002', 'bank', 'system', 'USD', true);

-- +goose Down
DELETE FROM accounts WHERE kind = 'system';
