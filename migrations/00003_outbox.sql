-- +goose Up
-- One row per transaction whose event is not published yet. It is written together with the
-- transaction, so neither can exist without the other. cmd/relay removes it after publishing.
-- The ids of one player are in the order of the commits, because the account is locked first.
CREATE TABLE outbox (
    transaction_id bigint PRIMARY KEY REFERENCES transactions,
    created_at     timestamptz NOT NULL DEFAULT now()
);

-- Transactions from before this migration get their events too.
INSERT INTO outbox (transaction_id) SELECT id FROM transactions;

GRANT INSERT ON outbox TO wallet_app;

GRANT SELECT, DELETE ON outbox TO wallet_relay;
GRANT SELECT ON transactions, entries TO wallet_relay;
GRANT SELECT (id, owner_type) ON accounts TO wallet_relay;

-- The reports know the wallet only from its events, and could live in another database.
CREATE SCHEMA reports;

CREATE TABLE reports.processed_events (
    transaction_id bigint PRIMARY KEY,
    processed_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE reports.daily_totals (
    day          date   NOT NULL,
    currency     text   NOT NULL,
    type         text   NOT NULL,
    transactions bigint NOT NULL,
    amount       bigint NOT NULL, -- what the players got, negative when they paid
    PRIMARY KEY (day, currency, type)
);

-- Rolled back bets do not count as turnover.
CREATE VIEW reports.daily_revenue AS
SELECT day,
       currency,
       -coalesce(sum(amount) FILTER (WHERE type IN ('BET', 'ROLLBACK')), 0)::bigint AS turnover,
       coalesce(sum(amount) FILTER (WHERE type = 'WIN'), 0)::bigint                 AS paid_out,
       -coalesce(sum(amount) FILTER (WHERE type IN ('BET', 'ROLLBACK', 'WIN')), 0)::bigint AS revenue
FROM reports.daily_totals
GROUP BY day, currency;

GRANT USAGE ON SCHEMA reports TO wallet_reports;
GRANT SELECT, INSERT ON reports.processed_events, reports.daily_totals TO wallet_reports;
GRANT UPDATE (transactions, amount) ON reports.daily_totals TO wallet_reports;
GRANT SELECT ON reports.daily_revenue TO wallet_reports;

-- +goose Down
DROP SCHEMA reports CASCADE;
DROP TABLE outbox;
REVOKE ALL ON transactions, entries FROM wallet_relay;
REVOKE ALL (id, owner_type) ON accounts FROM wallet_relay;
