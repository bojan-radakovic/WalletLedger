-- name: InsertRequest :execrows
-- Waits when another transaction has just inserted the same key. Inserts nothing if that one commits.
INSERT INTO requests (idempotency_key, operation, request_hash)
VALUES ($1, $2, $3)
ON CONFLICT DO NOTHING;

-- name: GetRequest :one
SELECT request_hash, transaction_id, balance_after
FROM requests
WHERE idempotency_key = $1;

-- name: CompleteRequest :exec
UPDATE requests
SET transaction_id = $2, balance_after = $3
WHERE idempotency_key = $1;

-- name: InsertPlayerAccount :exec
INSERT INTO accounts (owner_type, owner_id, currency)
VALUES ('player', @player_id, @currency)
ON CONFLICT DO NOTHING;

-- name: GetPlayerAccountByOwner :one
SELECT id, owner_id, currency, balance
FROM accounts
WHERE owner_type = 'player' AND owner_id = @player_id AND currency = @currency;

-- name: GetPlayerAccount :one
SELECT id, owner_id, currency, balance
FROM accounts
WHERE owner_type = 'player' AND id = $1;

-- name: GetSystemAccountID :one
SELECT id
FROM accounts
WHERE owner_type = 'system' AND owner_id = $1 AND currency = $2;

-- name: Credit :one
UPDATE accounts
SET balance = balance + @amount, version = version + 1
WHERE id = @id
RETURNING balance;

-- name: DebitIfEnough :one
-- Returns no row when the balance is too low.
UPDATE accounts
SET balance = balance - @amount, version = version + 1
WHERE id = @id AND balance >= @amount
RETURNING balance;

-- name: AddToSystemAccount :exec
UPDATE accounts
SET balance = balance + @amount, version = version + 1
WHERE id = @id;

-- name: InsertTransaction :one
INSERT INTO transactions (type, external_ref, round_id)
VALUES ($1, $2, $3)
RETURNING id;

-- name: InsertOutbox :exec
INSERT INTO outbox (transaction_id)
VALUES ($1);

-- name: InsertEntry :exec
INSERT INTO entries (transaction_id, account_id, amount, currency)
VALUES ($1, $2, $3, $4);

-- name: InsertBet :execrows
-- Waits when another transaction has just inserted the same bet. Inserts nothing if that one commits.
INSERT INTO bets (external_ref, account_id, round_id, amount, currency, status)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT DO NOTHING;

-- name: LockBet :one
SELECT account_id, round_id, amount, currency, status
FROM bets
WHERE external_ref = $1
FOR UPDATE;

-- name: LockBetsOfRound :many
-- Keeps the bets from being rolled back until the commit. Always in the same order, to avoid deadlocks.
SELECT status
FROM bets
WHERE account_id = $1 AND round_id = $2
ORDER BY external_ref
FOR SHARE;

-- name: MarkBetRolledBack :exec
UPDATE bets
SET status = 'rolled_back'
WHERE external_ref = $1;

-- name: GetRollbackID :one
SELECT id
FROM transactions
WHERE type = 'ROLLBACK' AND external_ref = @external_ref::text;

-- name: GetTransaction :one
SELECT id, type, external_ref, round_id, created_at
FROM transactions
WHERE id = $1;

-- name: ListEntriesOfTransaction :many
SELECT id, transaction_id, account_id, amount, currency, created_at
FROM entries
WHERE transaction_id = $1
ORDER BY id;

-- name: ListEntriesOfAccount :many
-- The newest first. The entries of a player are written while the account is locked, so their ids
-- are in the order of the commits and no page can miss one.
SELECT id, transaction_id, account_id, amount, currency, created_at
FROM entries
WHERE account_id = $1 AND id < @before
ORDER BY id DESC
LIMIT @page_size;
