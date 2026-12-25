#!/usr/bin/env bash
# Kills the database, and then the server, while 32 players use the running system. Then it checks
# that no money was lost or doubled. Needs only Docker. scripts/check.sh runs it too.
set -euo pipefail
cd "$(dirname "$0")/.."

compose() { docker compose --progress quiet "$@"; }
say() { printf '>>> %s\n' "$1"; }

output=$(mktemp)
trap 'rm -f "$output"' EXIT

say "32 players bet, win and roll back for 12 seconds"
compose run --rm -T load /load -address walletd:50051 -duration 12s 2>&1 | tee "$output" &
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

wait "$load"
grep -q ' [1-9][0-9]* sent again' "$output" || { echo "nothing was interrupted, so this proves nothing" >&2; exit 1; }

say "do the books still fit together?"
compose exec -T walletd /reconcile
