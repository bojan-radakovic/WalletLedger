-- +goose Up
CREATE TABLE accounts (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_type     text        NOT NULL CHECK (owner_type IN ('player', 'system')),
    owner_id       text        NOT NULL,
    currency       text        NOT NULL,
    balance        bigint      NOT NULL DEFAULT 0,
    allow_negative boolean     NOT NULL DEFAULT false,
    version        bigint      NOT NULL DEFAULT 0,
    created_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (owner_type, owner_id, currency),
    CHECK (allow_negative OR balance >= 0)
);

CREATE TABLE transactions (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    type         text        NOT NULL CHECK (type IN ('DEPOSIT', 'WITHDRAWAL', 'BET', 'WIN', 'ROLLBACK')),
    external_ref text,
    round_id     text,
    created_at   timestamptz NOT NULL DEFAULT now(),
    -- A bet can be taken once and returned once.
    UNIQUE (type, external_ref)
);

CREATE TABLE entries (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    transaction_id bigint      NOT NULL REFERENCES transactions,
    account_id     bigint      NOT NULL REFERENCES accounts,
    amount         bigint      NOT NULL CHECK (amount <> 0),
    currency       text        NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX ON entries (account_id, id);
CREATE INDEX ON entries (transaction_id);

-- One row per idempotency key. It is inserted first, and its result is filled in just before the commit.
CREATE TABLE requests (
    idempotency_key text PRIMARY KEY,
    operation       text        NOT NULL,
    request_hash    bytea       NOT NULL,
    transaction_id  bigint REFERENCES transactions,
    balance_after   bigint,
    created_at      timestamptz NOT NULL DEFAULT now()
);

INSERT INTO accounts (owner_type, owner_id, currency, allow_negative)
SELECT 'system', owner_id, currency, true
FROM unnest(ARRAY['house', 'clearing']) AS owner_id,
     unnest(ARRAY['EUR', 'USD']) AS currency;

-- Nothing here allows wallet_app to change or delete a transaction or an entry.
GRANT SELECT, INSERT ON transactions, entries, requests TO wallet_app;
GRANT SELECT ON accounts TO wallet_app;
-- A new account always starts empty and cannot go below zero.
GRANT INSERT (owner_type, owner_id, currency) ON accounts TO wallet_app;
GRANT UPDATE (balance, version) ON accounts TO wallet_app;
GRANT UPDATE (transaction_id, balance_after) ON requests TO wallet_app;

-- +goose Down
DROP TABLE requests, entries, transactions, accounts;
