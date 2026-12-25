# WalletLedger

A money-safe wallet service in Go, shaped like the "seamless wallet" that casino and sports-betting
platforms call for every bet. It shows the hard parts of handling money: exact amounts, double-entry
bookkeeping, requests that arrive twice, and many debits at once.

**Work in progress.** Accounts, deposits and withdrawals work, and are used from the tests. Bets, wins
and rollbacks come next, then the gRPC API. [SPEC.md](SPEC.md) describes every rule and phase.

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
