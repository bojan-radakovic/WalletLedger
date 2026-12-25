# WalletLedger

A money-safe wallet service in Go, shaped like the "seamless wallet" that casino and sports-betting
platforms call for every bet. It shows the hard parts of handling money: exact amounts, double-entry
bookkeeping, requests that arrive twice, and many debits at once.

**Work in progress.** The gRPC API is complete. A load test, a benchmark and the design decisions come
next. [SPEC.md](SPEC.md) describes every rule and phase.

## What it handles

| Problem | What the system does |
| --- | --- |
| The same request arrives twice, even at the same moment | Books it once and returns the first result again |
| Many debits at once | Takes the money only if there is enough, so a balance never goes below zero |
| A rollback arrives before its bet | Remembers it, and rejects the bet when it comes |
| A bet and its rollback arrive at the same moment | The second one waits for the first. The player never loses money |
| Two rollbacks of one bet | Returns the money once |
| The caller does not know whether a request worked | It sends the same request with the same key again |
| A bug tries to change history | The database refuses: the service may only add transactions and entries |

## Known limits

- **A rollback reverses only the bet.** If the round was already won, the player keeps the win. A real
  platform would also need a way to reverse a win.
- **A win that arrives before its bet is rejected.** The provider has to send it again with the same key.
- **All players share one `house` account per currency.** Every bet waits for its row, which limits the
  throughput.

## Run it

You need Docker with Compose, and nothing else.

```bash
cp .env.example .env    # then replace the passwords in .env
docker compose up --build --detach --wait walletd
```

This starts PostgreSQL, applies the migrations and serves the API on `127.0.0.1:50051`. There is no login,
so do not publish the port. Take a tour of the API, with every request and answer:

```bash
scripts/demo.sh
```

To send your own requests, install [grpcurl](https://github.com/fullstorydev/grpcurl). Amounts are in cents.

```bash
grpcurl -plaintext -d '{"player_id": "ana", "currency": "EUR"}' 127.0.0.1:50051 wallet.v1.WalletService/CreateAccount
```

Put the `id` from the answer in place of `<id>`. Send this twice: the second time changes nothing.

```bash
grpcurl -plaintext -d '{"idempotency_key": "d1", "account_id": <id>, "amount": 10000, "currency": "EUR"}' 127.0.0.1:50051 wallet.v1.WalletService/Deposit
```

`grpcurl -plaintext 127.0.0.1:50051 describe wallet.v1.WalletService` lists the other methods, and
[wallet.proto](proto/wallet/v1/wallet.proto) describes them.

Check that all balances and entries fit together, also while the server is working:

```bash
docker compose exec walletd /reconcile
```

`docker compose logs walletd` shows every request. `docker compose down` stops everything, and
`docker compose down --volumes` also deletes the data.

## Tests

You need Go, a C compiler and Docker.

```bash
scripts/check.sh
```

This checks the style, the generated code and known vulnerabilities, runs all tests with the race
detector, starts the whole system on an empty database and takes the tour above. It does not touch a
running system or its data. The integration tests start their own PostgreSQL.

After a change of a query, a migration or the proto file, generate the code again:

```bash
go tool -modfile=tools/go.mod sqlc generate
go tool -modfile=tools/go.mod buf generate
```
