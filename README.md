# WalletLedger

A money-safe wallet service in Go, shaped like the "seamless wallet" that casino and sports-betting
platforms call for every bet. It shows the hard parts of handling money: exact amounts, double-entry
bookkeeping, requests that arrive twice, and many debits at once.

**Work in progress.** Deposits, withdrawals, bets, wins and rollbacks work, and are used from the tests.
The gRPC API comes next. [SPEC.md](SPEC.md) describes every rule and phase.

## What it handles

| Problem | What the system does |
| --- | --- |
| The same request arrives twice, even at the same moment | Books it once and returns the first result again |
| Many debits at once | Takes the money only if there is enough, so a balance never goes below zero |
| A rollback arrives before its bet | Remembers it, and rejects the bet when it comes |
| A bet and its rollback arrive at the same moment | The second one waits for the first. The player never loses money |
| Two rollbacks of one bet | Returns the money once |
| A bug tries to change history | The database refuses: the service may only add transactions and entries |

## Known limits

- **A rollback reverses only the bet.** If the round was already won, the player keeps the win. A real
  platform would also need a way to reverse a win.
- **A win that arrives before its bet is rejected.** The provider has to send it again with the same key.
- **All players share one `house` account per currency.** Every bet waits for its row, which limits the
  throughput.

## Run the database

You need Docker with Compose.

```bash
cp .env.example .env    # then replace the passwords in .env
docker compose up --build --detach
```

This starts PostgreSQL on `127.0.0.1:5434` and applies the migrations.

## Tests

You need Go, a C compiler and Docker.

```bash
scripts/check.sh
```

This checks the style, the generated code and known vulnerabilities, runs all tests with the race
detector, and starts the Compose file on an empty database. The integration tests start their own
PostgreSQL. After a change of a query or a migration, generate the code again:

```bash
go tool -modfile=tools/go.mod sqlc generate
```
