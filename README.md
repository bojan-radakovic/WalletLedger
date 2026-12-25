# WalletLedger

[![CI](https://github.com/bojan-radakovic/WalletLedger/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/bojan-radakovic/WalletLedger/actions/workflows/ci.yml)

A money-safe wallet service in Go, shaped like the "seamless wallet" that casino and sports-betting
platforms call for every bet. It shows the hard parts of handling money: exact amounts, double-entry
bookkeeping, requests that arrive twice, and many debits at once.

![The database and the server are killed while 32 players bet. Requests are sent again, and every balance is right](docs/crash.gif)

*A real run of `scripts/crash.sh`: 32 players bet while the database, and then the server, is killed.*

## What it shows

| Problem | What the system does |
| --- | --- |
| The same request arrives twice, even at the same moment | Books it once and returns the first result again |
| Many debits at once | Takes the money only if there is enough, so a balance never goes below zero |
| A rollback arrives before its bet | Remembers it, and rejects the bet when it comes |
| A bet and its rollback arrive at the same moment | The second one waits for the first. The player never loses money |
| Two rollbacks of one bet | Returns the money once |
| The server or the database dies in the middle of a request | The caller sends the same request with the same key again, and the money moves once |
| A bug tries to change history | The database refuses: the service may only add transactions and entries |

## How a bet works

```mermaid
sequenceDiagram
    participant P as Game provider
    participant W as walletd
    participant D as PostgreSQL
    P->>W: Bet (key, account, 30.00, bet id, round)
    W->>D: BEGIN
    W->>D: insert the key and a hash of the request
    alt the key is already there
        D-->>W: the first result
        W-->>P: the same answer as the first time
    else the key is new
        W->>D: insert the bet, or wait for its rollback
        W->>D: player − 30.00, only if there is enough
        W->>D: insert the transaction and two entries
        W->>D: house + 30.00
        W->>D: store the result with the key
        W->>D: COMMIT
        W-->>P: transaction id and new balance
    end
```

If anything fails before the commit, nothing is stored, not even the key. So the provider can always send
the request again. [SPEC.md](SPEC.md) describes every rule in detail.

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

## Break it

Each of these works on the running system. `reconcile` tells afterwards whether the books are right.

### Kill the database and the server

```bash
scripts/crash.sh
```

32 players send bets, wins and rollbacks while the database, and then the server, is killed. Each player
keeps its own books and sends every request without an answer again. All answers and all final balances
must be exactly what the players expect. To do the killing yourself, run
`docker compose run --rm load /load -address walletd:50051 -duration 60s` and use another terminal.

### Change a balance behind the back of the service

```bash
docker compose exec postgres psql -U postgres -d wallet -c "UPDATE accounts SET balance = balance + 1 WHERE owner_id = 'house' AND currency = 'EUR'"
docker compose exec walletd /reconcile
```

`reconcile` names the account and exits with 1. The same command with `- 1` repairs it.

### Rewrite history

```bash
docker compose exec postgres psql -U postgres -d wallet -c "SET ROLE wallet_app" -c "UPDATE entries SET amount = 1"
```

The database answers `permission denied`: the role of the service can only add entries.

### Race a bet against its rollback

`scripts/crash.sh` does this too: about one round in five sends both at the same moment. With Go, a test
stops the bet halfway and shows that the rollback waits for it:

```bash
go test ./tests/integration -run TestRollbackWaitsForItsBet -v
```

## How fast it is

Bets per second of 1,000 players, as the service works, and without the update of the `house` account that
all players share:

| Requests at the same time | As it is | Without the shared row |
| ---: | ---: | ---: |
| 1 | 640 | 640 |
| 8 | 2,170 | 2,580 |
| 32 | 1,020 | 3,270 |
| 64 | 650 | 3,500 |

*The middle one of three runs, rounded. Apple M3 Pro, PostgreSQL 19 with default settings in Docker
Desktop, on the same computer as the test, without gRPC. Run it with
`go test -run '^$' -bench . -benchtime 2s -count 3 ./tests/load`.*

Every bet waits for the same `house` row. As it is, 8 requests at once were the best of these levels, and
more of them made it slower. Two things play a part: the queue for the row, and its old versions, which
pile up faster than PostgreSQL removes them. The numbers are short bursts of about 2 seconds on freshly
cleaned tables. In longer runs with many requests the first column gets lower.

`walletd` keeps the default size of its connection pool, one per CPU and at least four, which happens to
limit the damage: the other requests wait in front of the database.

The recording above shows more requests per second, but it cannot be compared: `load` runs inside Docker,
and counts every answer, also refusals and requests that move no money.

## Decisions and trade-offs

- **Amounts are integers in minor units.** Floats cannot store 0.10 exactly. The price is that every
  caller must know that 1000 means 10.00.
- **Double-entry.** Every movement has two sides that sum to zero, so a mistake shows up as a sum that is
  not zero. A single `balance` column could be wrong for years without a sign.
- **The balance is stored, not computed.** Reading it is fast, and the database can refuse to go below
  zero. `reconcile` proves that it equals the entries.
- **`UPDATE … WHERE balance >= amount` instead of `SELECT … FOR UPDATE`.** Both are safe. This one needs
  one step less and holds the lock for a shorter time. `FOR UPDATE` is better when the decision needs more
  than one number, for example a bonus balance.
- **`READ COMMITTED` is enough here**, because money moves only on the basis of a row that is locked or
  protected by a unique index. A rule across several rows, such as "at most 500 a day over all accounts of
  a player", would need `SERIALIZABLE` with retries, or one row to lock.
- **A repeated request gets the first answer, with the old balance.** The caller sees what it would have
  seen the first time. A refused request is forgotten, so the same bet can succeed after a deposit.
- **One row per bet, written by the bet and by its rollback.** A plain lookup would let both pass when they
  arrive at the same moment, and the player would lose the money.
- **The two database roles** protect history also from a bug in the service.
- **A rollback reverses only the bet.** If the round was already won, the player keeps the win. A real
  platform would also need a way to reverse a win.
- **A win that arrives before its bet is refused.** The provider has to send it again with the same key.
- **No login on the API.** It is published on this computer only.

## In production

- **The `house` row** is the first limit. Its balance could be split over several rows, or the entries
  could be added up in batches outside of the bet.
- **`entries` partitioned by month**, so old months can move to cheaper storage.
- **`requests` with an expiry**, after the time in which a provider may still repeat a request.
- **Read replicas for the history.** Balances stay on the primary, because a replica can be behind.
- **A cache for balances** only for display, never to decide whether a bet is allowed.
- **More currencies** need their system accounts, and care for those without cents, such as JPY.
- **`reconcile` on a schedule with an alert**, and only over new entries once there are too many.
- **Mutual TLS** between the provider and the wallet, and a key per provider.

## Tests

You need Go, a C compiler and Docker.

```bash
scripts/check.sh
```

This checks the style, the generated code and known vulnerabilities, runs all tests with the race
detector, starts the whole system on an empty database, takes the tour and kills it as described above. It does not touch a
running system or its data. The tests start their own PostgreSQL.

After a change of a query, a migration or the proto file, generate the code again:

```bash
go tool -modfile=tools/go.mod sqlc generate
go tool -modfile=tools/go.mod buf generate
```
