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
INSERT INTO transactions (type)
VALUES ($1)
RETURNING id;

-- name: InsertEntry :exec
INSERT INTO entries (transaction_id, account_id, amount, currency)
VALUES ($1, $2, $3, $4);
