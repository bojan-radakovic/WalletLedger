# WalletLedger — spec

A small, self-contained demo of a money-safe wallet service in Go, shaped like the
"seamless wallet" that casino and sports-betting platforms call for every bet. Players
deposit, bet, win, get bets rolled back and withdraw. The point of the project is the hard
parts of handling money — exact amounts, double-entry bookkeeping, idempotent requests,
concurrent debits, out-of-order rollbacks and provable balances — not the UI.

Work phase by phase. Plan each phase before writing code, keep the code small and
readable, and ask before adding any dependency not listed here.

## Stack

- Go, latest stable release (check go.dev/dl), standard library first
- gRPC with Protocol Buffers; `buf` for code generation and linting
- PostgreSQL 19
- `pgx` v5 (`pgxpool`) for database access, `sqlc` for typed queries
- `goose` for migrations, used as a library by `cmd/migrate` and the tests
- `google.golang.org/grpc`, `google.golang.org/protobuf`, their Go generators, and `google.golang.org/genproto` (for `ErrorInfo`)
- `sqlc`, `buf` and `govulncheck` are pinned as Go tools in a module of their own
  (`tools/go.mod`), so they do not mix with the dependencies of the service. Generated code is
  committed
- `testcontainers-go` for integration tests; every test run uses `-race`
- Docker Compose for local runs, GitHub Actions for CI
- Redpanda (Kafka API) with `franz-go` for the events

## Solution layout

```
cmd/
  walletd/          gRPC server
  migrate/          applies the migrations as the owner of the database
  reconcile/        command that checks every balance against the entries
  load/             plays many players against walletd and checks every answer
  relay/            publishes the events of the outbox to Redpanda
  reports/          adds up the events per day, currency and type
internal/
  ledger/           domain: money, accounts, transactions, posting rules
  store/            sqlc queries, transactions, locking
  api/              gRPC handlers, error mapping and the server
  reconcile/        the checks of cmd/reconcile
  events/           the topic, and events to JSON and back
  relay/            reads the outbox, publishes, deletes
  reports/          counts every event once
gen/                Go code generated from proto/
proto/wallet/v1/    wallet.proto
proto/wallet/events/v1/  events.proto
migrations/         SQL files, embedded into cmd/migrate and the tests
tests/
  integration/      testcontainers-go tests against real PostgreSQL
  load/             concurrency and randomized tests, benchmark
  events/           from the wallet to the reports, with real PostgreSQL and Redpanda
  testdb/           starts PostgreSQL for all of them
tools/              go.mod with the pinned versions of the tools
scripts/
  init-db.sh        creates the database roles
  demo.sh           a tour of the API against the running system
  crash.sh          kills every part of the system under load, and checks money and events
  reports.sql       compares the reports with the ledger
  check.sh          every check of the project, the same ones as in CI
Dockerfile           one image with every command
docker-compose.yml
.github/workflows/ci.yml
README.md
SPEC.md             this file, updated when a decision changes
```

## Domain rules

### Money

- Amounts are `int64` in minor units (cents) with an ISO 4217 currency code. No floats
  anywhere, including in tests and JSON.
- The amount in a request is always greater than zero. The type of the transaction gives the sign.
- One request moves at most 1,000,000,000,000 minor units, so that no single request can bring the
  shared system accounts near the limit of `int64`.
- Supported currencies are EUR and USD. Any other is a validation error.
- Every account has exactly one currency. A transaction never mixes currencies.

### Accounts

- Player wallet accounts: balance may never go below zero. The conditional update below
  enforces it, and `CHECK (allow_negative OR balance >= 0)` is the second line of defence.
- System accounts, created by a migration for each supported currency: `house` (the operator) and
  `clearing` (money in transit from or to a payment provider). System accounts have
  `allow_negative = true`.
- The API accepts only player accounts. The id of a system account is answered as unknown.
- `CreateAccount` for a player and currency that already exist returns the existing account.

### Double-entry transactions

Every transaction writes two or more entries whose amounts sum to exactly zero.
Transactions and entries are immutable: the application may only read and insert them.

This needs two database roles, because the owner of a table can always change it:

- `wallet_owner` owns the schema and runs the migrations. It is not a superuser.
- `wallet_app` is used by `walletd` and `reconcile`. It gets only the privileges it needs: no
  `UPDATE`, `DELETE` or `TRUNCATE` on `transactions` and `entries`, and `UPDATE` on `accounts`
  only for `balance` and `version`. It cannot open an account with money in it or one that may go
  below zero. The tests connect as this role too, and one of them tries to
  change an entry.

A bootstrap script creates both roles before the first migration, with passwords from the
environment. Docker Compose and the tests use the same script. The migrations contain only the
schema and the privileges, never a password.

| Type | Debit (−) | Credit (+) | Notes |
| --- | --- | --- | --- |
| `DEPOSIT` | clearing | player | |
| `WITHDRAWAL` | player | clearing | fails with insufficient funds |
| `BET` | player | house | fails with insufficient funds |
| `WIN` | house | player | needs a bet in the same round, see below |
| `ROLLBACK` | house | player | reverses one earlier bet by its external id |

### Idempotency

- Every write request that moves money carries an `idempotency_key` (in iGaming this is the game
  provider's transaction id). It is stored in `requests` with a hash of the request and the result:
  the transaction id and the balance after it.
- The hash is SHA-256 over the operation and its fields in a fixed order, not over the protobuf
  bytes, because their encoding is not guaranteed to be stable.
- Same key and same request: return the original result, write nothing. The balance is the one
  from the first time, not the current one.
- Same key and a different request or operation: return `IDEMPOTENCY_CONFLICT`, write nothing.
- Enforced by the primary key of `requests`, not only by a lookup first. The row is inserted before
  anything else with `ON CONFLICT DO NOTHING`, so a concurrent duplicate waits for the first
  request to end and then reads its result.
- All keys are in one table, also those of requests that move no money, such as a rollback
  before its bet. So one key can never be used for two things.
- A rejected request writes nothing, not even its key. The same key can succeed later, for
  example a bet that is sent again after a deposit.

### Concurrency

- One database transaction per request, always in this order:
  1. insert the row in `requests`;
  2. for `BET`, `ROLLBACK` and `WIN`: insert or lock the rows in `bets`;
  3. update the balance of the player;
  4. insert the transaction and its entries;
  5. update the balance of the system account;
  6. store the result in `requests`, commit.
- Every request takes its locks in this order, so two of them cannot deadlock each other. A `WIN`
  that locks several bets takes them in the order of `external_ref`.
- The system account comes last because all players share it: every bet in one currency waits for
  the same `house` row, so its lock must be short. This limits the throughput of the whole
  service. The README measures it and says what would change in production.
- Player debits use a conditional update:
  `UPDATE accounts SET balance = balance - $1, version = version + 1 WHERE id = $2 AND balance >= $1`.
  The account and its currency are checked before, so zero rows updated means insufficient funds.
- Isolation level `READ COMMITTED`. It is enough because money moves only on the basis of a row
  that is locked or protected by a unique index, never of a plain read. The README explains this,
  and when `SERIALIZABLE` would be needed.

### Bets and rollbacks

Providers sometimes send the rollback before the bet arrives, or both at the same moment. A plain
lookup is not enough: under `READ COMMITTED` neither request sees the other, both succeed, and the
player loses the money. So both write the same row in `bets`, whose primary key is the
`external_ref` of the bet, and the second one waits for the first.

`Bet`:

- No row yet: insert it as `placed` and take the money.
- The row is `rolled_back`: reject with `BET_ALREADY_ROLLED_BACK`.
- The row is `placed`, which means another idempotency key: reject with `DUPLICATE_BET`.

`Rollback` names the bet by its `external_ref`:

- No row yet: insert it as `rolled_back`, move no money and return success with an empty
  transaction id and the current balance. The bet that arrives later is rejected.
- The row is `placed`: set it to `rolled_back` and return the money.
- The row is already `rolled_back`: success without a new transaction, also with a new idempotency
  key. Returns the id of the first rollback transaction, if there is one, and the current balance.
- Account, round, amount and currency must match the row, or it is rejected with `ROLLBACK_MISMATCH`.

### Wins

- A `WIN` needs at least one `placed` bet of the same account and `round_id`. It locks all bets of
  the round with `FOR SHARE` before it looks at their status, so none of them can be rolled back at
  the same moment.
- No bet in the round: reject with `BET_NOT_FOUND`. The provider sends the win again with the same key.
- Every bet in the round is rolled back: reject with `BET_ALREADY_ROLLED_BACK`.
- A round can have several wins. A lost bet has no win, so there are no wins of zero.
- A bet can be rolled back after a win in its round. Only the bet is reversed, not the win.

### Reconciliation

`cmd/reconcile` checks that:

- each account's cached balance equals the sum of its entries;
- the entries of every transaction sum to zero;
- the sum of all entries per currency is zero;
- the currency of every entry is the currency of its account;
- a bet that was taken has exactly one rollback transaction if it is `rolled_back`, and none if
  it is `placed`.

All checks read one snapshot (`REPEATABLE READ`, read only), so it can run while `walletd` is
working without false alarms.

It exits with 0 when everything is right, with 1 and a clear report when anything is off, and with 2
when it could not check.

## Data model

- `accounts`: `id`, `owner_type` (`player` | `system`), `owner_id`, `currency`,
  `balance`, `allow_negative`, `version`, `created_at`. Unique (`owner_type`, `owner_id`, `currency`).
- `requests`: `idempotency_key` (primary key), `operation`, `request_hash`, `transaction_id` (null
  when no money moved), `balance_after`, `created_at`.
- `transactions`: `id`, `type`, `external_ref` (of the bet, for `BET` and `ROLLBACK`), `round_id`
  (for `BET`, `WIN` and `ROLLBACK`), `created_at`. Unique (`type`, `external_ref`), so a bet can be taken and
  returned only once even if the code has a bug.
- `entries`: `id`, `transaction_id`, `account_id`, `amount` (signed, `CHECK amount <> 0`),
  `currency`, `created_at`. Index on (`account_id`, `id`) and on `transaction_id`.
- `bets`: `external_ref` (primary key), `account_id`, `round_id`, `amount`, `currency`,
  `status` (`placed` | `rolled_back`), `created_at`. Index on (`account_id`, `round_id`).

Ids are `bigint` identity columns. There is one game provider, so `external_ref` and
`idempotency_key` are unique on their own; with several, the provider would be part of both keys.

## gRPC API (`wallet.v1.WalletService`)

- `CreateAccount(player_id, currency)`
- `GetBalance(account_id)`
- `Deposit`, `Withdraw`, `Bet`, `Win`, `Rollback` — each with `idempotency_key`,
  `account_id`, `amount` and `currency`. In addition:
  - `Bet`: `external_ref` (the id of the bet) and `round_id`;
  - `Win`: `round_id`;
  - `Rollback`: `external_ref` and `round_id` of the bet it reverses.

  Each returns the transaction id and the balance after it.
- `GetTransaction(id or idempotency_key)`. A key whose request moved no money returns `NOT_FOUND`.
- `ListEntries(account_id, page_token, page_size)` — newest first, at most 200 on a page.

Error mapping:

- `FAILED_PRECONDITION` with a `google.rpc.ErrorInfo` reason: `INSUFFICIENT_FUNDS`,
  `IDEMPOTENCY_CONFLICT`, `BET_ALREADY_ROLLED_BACK`, `DUPLICATE_BET`, `BET_NOT_FOUND`,
  `ROLLBACK_MISMATCH`.
- `INVALID_ARGUMENT`: validation errors, including a currency that is not the one of the account.
- `NOT_FOUND`: unknown accounts and transactions.
- `DEADLINE_EXCEEDED`: every request has 5 seconds, so none waits for a lock forever. The caller does
  not know the outcome and sends the same request with the same key again.
- `UNAVAILABLE`: the database cannot be reached or closed the connection. The same answer applies.
- `INTERNAL`: anything else. The details are only in the log.

Server reflection is on, so `grpcurl` works without the proto files. The standard gRPC health service
tells Docker when the server is ready. On shutdown, running requests get 10 seconds to finish.

## Phases and acceptance criteria

### Phase 1 — schema and simple money movement
- Bootstrap script with both database roles, migrations (`bets` comes in phase 2), sqlc queries,
  system accounts, `CreateAccount`, `Deposit`, `Withdraw`, `GetBalance` (called from integration
  tests; gRPC comes in phase 3).
- Idempotency for `Deposit` and `Withdraw`, because `requests` is the first step of every write.
- Integration tests with testcontainers-go from the start, connected as `wallet_app`.
- `docker-compose.yml` runs PostgreSQL and `cmd/migrate`.
- `scripts/check.sh` and GitHub Actions: formatting, `go vet`, known vulnerabilities
  (`govulncheck`), generated code is up to date, build, tests with `-race`.
- Accept: deposit 100.00 and withdraw 30.00 leaves 70.00; withdrawing 80.00 then fails
  with insufficient funds and writes nothing.
- Accept: the same deposit sent twice, one after the other or at once, is booked once and returns
  the same result; the same key with another amount returns `IDEMPOTENCY_CONFLICT`.
- Accept: `wallet_app` cannot change or delete an entry or a transaction.

### Phase 2 — bets, wins, rollbacks, idempotency (~2 h)
- `Bet`, `Win` and `Rollback` with the `bets` table and the lock order above.
- Accept:
  - The same `Bet` sent 5 times concurrently creates one transaction and returns the
    same result 5 times.
  - Same key with a different amount returns `IDEMPOTENCY_CONFLICT`.
  - Rollback before bet: the rollback succeeds, the later bet is rejected.
  - Bet and rollback of the same bet at the same moment, repeated many times: the player never
    loses money, whichever comes first.
  - Two concurrent rollbacks of one bet with different keys return the money once.
  - A repeated bet returns the balance of the first time, also after other transactions.
  - A win without a bet, or with only rolled back bets in its round, is rejected.

### Phase 3 — gRPC API and reconciliation (~1.5 h)
- `walletd` server with the API above, error mapping, structured logging with
  `transaction_id` and `idempotency_key`, graceful shutdown.
- `walletd` is added to `docker-compose.yml`, and `buf lint` to the checks.
- `cmd/reconcile` as described.
- Accept: `grpcurl` can run the whole flow from the README; reconcile passes.

### Phase 4 — load tests, benchmark, docs (~1.5 h)
- Concurrency test: 100 goroutines each try to bet 10.00 on a balance of 500.00.
  Exactly 50 succeed, the final balance is 0.00 and never negative.
- Randomized test: 10,000 random operations from many goroutines (fixed seed, printed on
  failure); reconcile passes at the end, and every balance is what the answers said.
- `cmd/load` sends bets, wins and rollbacks over gRPC, repeats every request without an answer, and
  compares each answer with its own books. No money is lost or doubled when the database and the
  server are killed under this load.
- Benchmark: transactions per second against local PostgreSQL, written in the README, with and
  without the update of the shared `house` row.
- README:
  - what the project shows, as a table of problems and answers, and a short terminal recording;
  - a Mermaid diagram of a bet request, and how to run it;
  - "Break it": commands for the hard cases, each followed by `reconcile`;
  - design decisions and trade-offs: minor units, double-entry, conditional update vs
    `SELECT … FOR UPDATE`, isolation level, idempotency semantics, one row per bet for rollbacks,
    the shared `house` row;
  - what would change in production: partitioning entries by month, read replicas for history, a
    balance cache, multi-currency, and how to relieve the `house` row.

### Phase 5 — events through a transactional outbox

- `outbox` has one row per transaction, written in the same database transaction as the entries. The
  migration adds rows for older transactions too.
- `TransactionCommitted` is defined in `events.proto` and sent as JSON to `wallet.transactions` (6
  partitions). The key is the account, so the events of one player stay in order.
- `cmd/relay` reads up to 500 rows, publishes them, waits for all confirmations and deletes exactly
  these rows. An advisory lock on its only database connection keeps one relay active at a time. No
  database transaction is open while it waits for Redpanda.
- The topic is created with `write.caching=false`, so a confirmed event is on the disk.
- `cmd/reports` stores the ids of the events and the totals in one database transaction, and commits
  its position in the topic afterwards. An event that it cannot read stops it.
- `wallet_relay` can read transactions and delete from the outbox. `wallet_reports` can only use the
  schema `reports`.
- Accept: no event is lost and each is counted once when the relay dies after publishing, when an
  event is delivered again, when a lower id is committed later, when the reports cannot store, and
  when every part is killed under load. The wallet works while Redpanda is down.

## Out of scope

- Authentication and authorization on the API.
- A user interface.
- Currency conversion.
- Real payment providers or game providers.
- Multi-tenancy, and more than one game provider.
