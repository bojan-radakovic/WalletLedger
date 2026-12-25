#!/usr/bin/env bash
# A tour of the API against the running system. Needs only Docker. It checks every answer, so
# scripts/check.sh runs it too. Each run uses a new player.
set -euo pipefail
cd "$(dirname "$0")/.."

run="$(date +%s)-$$"

docker compose pull --quiet --policy missing grpcurl

title() { printf '\n== %s\n' "$1"; }

# Sends a request and stops the script when the answer does not contain the expected text.
call() { # method, request, expected text
  local answer
  echo "$1 $2"
  answer=$(docker compose run --rm -T --no-deps grpcurl -plaintext -format-error -emit-defaults \
    -d "$2" walletd:50051 "wallet.v1.WalletService/$1" 2>&1) || true
  echo "$answer"
  grep -qF -- "$3" <<<"$answer" || { echo "expected: $3" >&2; exit 1; }
}

title "A new player deposits 100.00. Amounts are in cents."
call CreateAccount "{\"player_id\": \"player-$run\", \"currency\": \"EUR\"}" '"balance": "0"'
id=$(docker compose run --rm -T --no-deps grpcurl -plaintext \
  -d "{\"player_id\": \"player-$run\", \"currency\": \"EUR\"}" walletd:50051 wallet.v1.WalletService/CreateAccount |
  sed -n 's/.*"id": "\([0-9]*\)".*/\1/p')
money() { # key, amount, other fields
  echo "{\"idempotency_key\": \"$1-$run\", \"account_id\": $id, \"amount\": $2, \"currency\": \"EUR\"${3:-}}"
}
bet() { echo ", \"external_ref\": \"$1-$run\", \"round_id\": \"round-$1-$run\""; }

call Deposit "$(money deposit 10000)" '"balance": "10000"'

title "The same deposit again, as after a lost answer. The money moves only once."
call Deposit "$(money deposit 10000)" '"balance": "10000"'
call GetBalance "{\"account_id\": $id}" '"balance": "10000"'

title "The same key for another amount is refused."
call Deposit "$(money deposit 99900)" IDEMPOTENCY_CONFLICT

title "A bet of 30.00, and a win of 50.00 in its round."
call Bet "$(money bet-1 3000 "$(bet a)")" '"balance": "7000"'
call Win "$(money win-1 5000 ", \"round_id\": \"round-a-$run\"")" '"balance": "12000"'

title "A bet is rolled back, and then rolled back again with another key."
call Bet "$(money bet-2 2000 "$(bet b)")" '"balance": "10000"'
call Rollback "$(money rollback-2 2000 "$(bet b)")" '"balance": "12000"'
call Rollback "$(money rollback-2-again 2000 "$(bet b)")" '"balance": "12000"'

title "A rollback arrives before its bet. The late bet is refused."
call Rollback "$(money rollback-3 1000 "$(bet c)")" '"balance": "12000"'
call Bet "$(money bet-3 1000 "$(bet c)")" BET_ALREADY_ROLLED_BACK

title "More than there is cannot be withdrawn."
call Withdraw "$(money withdraw 12001)" INSUFFICIENT_FUNDS

title "The history of the player, newest first."
call ListEntries "{\"account_id\": $id, \"page_size\": 3}" nextPageToken

title "Do the books still fit together?"
docker compose exec -T walletd /reconcile
