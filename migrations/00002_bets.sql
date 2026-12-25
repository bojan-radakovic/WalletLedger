-- +goose Up
-- One row per bet of the provider, also when its rollback comes first. A bet and its rollback both
-- write this row, so the second one always waits for the first.
CREATE TABLE bets (
    external_ref text PRIMARY KEY,
    account_id   bigint      NOT NULL REFERENCES accounts,
    round_id     text        NOT NULL,
    amount       bigint      NOT NULL CHECK (amount > 0),
    currency     text        NOT NULL,
    status       text        NOT NULL CHECK (status IN ('placed', 'rolled_back')),
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX ON bets (account_id, round_id);

GRANT SELECT, INSERT ON bets TO wallet_app;
GRANT UPDATE (status) ON bets TO wallet_app;

-- +goose Down
DROP TABLE bets;
