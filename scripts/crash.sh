#!/usr/bin/env bash
# Kills every part of the running system while 32 players use it. Then it checks that no money and no
# event was lost or counted twice. Needs only Docker. scripts/check.sh runs it too.
set -euo pipefail
cd "$(dirname "$0")/.."

compose() { docker compose --progress quiet "$@"; }
say() { printf '>>> %s\n' "$1"; }
sql() { compose exec -T postgres psql -U postgres -d wallet -qtA "$@"; }

output=$(mktemp)
trap 'rm -f "$output"' EXIT

say "32 players bet, win and roll back for 18 seconds"
compose run --rm -T load /load -address walletd:50051 -duration 18s 2>&1 | tee "$output" &
load=$!

sleep 3
say "kill the database"
compose kill postgres
sleep 2
say "start the database"
compose up --detach --no-deps postgres

sleep 3
say "kill the server"
compose kill walletd
sleep 1
say "start the server"
compose up --detach --no-deps --wait walletd

sleep 2
say "kill relay and reports, and then Redpanda: the players notice nothing"
compose kill relay reports
compose kill redpanda
sleep 2
say "start them again"
compose up --detach --no-deps redpanda relay reports

wait "$load"
grep -q ' [1-9][0-9]* sent again' "$output" || { echo "nothing was interrupted, so this proves nothing" >&2; exit 1; }

say "do the books still fit together?"
compose exec -T walletd /reconcile

say "do the reports, which know only the events, say the same?"
# A killed consumer keeps its place for 10 seconds, so this can take a moment.
for _ in {1..60}; do
  different=$(sql <scripts/reports.sql)
  [ -n "$different" ] || break
  sleep 1
done
[ -z "$different" ] || { printf 'the reports differ from the ledger:\n%s\n' "$different" >&2; exit 1; }
sql -c "SELECT 'ok     ' || sum(transactions) || ' transactions, each counted once' FROM reports.daily_totals"
