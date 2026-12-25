#!/usr/bin/env bash
# Runs the checks of the project. Needs Go, a C compiler (for -race) and Docker.
#   scripts/check.sh          all of them at the same time
#   scripts/check.sh <name>   one of them: style, generated, vulnerable, test or compose
# CI runs the same checks, each on its own machine.
set -euo pipefail
cd "$(dirname "$0")/.."

checks="style generated vulnerable test compose"

tool() { go tool -modfile=tools/go.mod "$@"; }

style() {
  local unformatted
  unformatted=$(gofmt -l .)
  if [ -n "$unformatted" ]; then
    printf 'not formatted, run gofmt -w .\n%s\n' "$unformatted"
    return 1
  fi
  go vet ./...
  go mod tidy -diff
  tool buf lint
  tool buf format --diff --exit-code
}

# The generated code is committed, so it must match the queries, the migrations and the proto files.
generated() {
  tool sqlc diff
  local fresh
  fresh=$(mktemp -d)
  tool buf generate --output "$fresh"
  diff -r "$fresh/gen" gen || { echo "run go tool -modfile=tools/go.mod buf generate"; return 1; }
}

vulnerable() { tool govulncheck -test ./...; }

# The benchmark runs only a few times here, to see that it works. Its numbers mean nothing.
test() {
  go build ./...
  go test -race -count=1 ./...
  go test -run '^$' -bench . -benchtime 20x ./tests/load
}

# Starts the whole system on an empty database, with a project and ports of its own.
compose() (
  export POSTGRES_PASSWORD=check WALLET_OWNER_PASSWORD=owner WALLET_APP_PASSWORD=app
  export WALLET_RELAY_PASSWORD=relay WALLET_REPORTS_PASSWORD=reports POSTGRES_PORT=0 WALLETD_PORT=0
  export COMPOSE_PROJECT_NAME="walletledger-check-$$" COMPOSE_ENV_FILES=/dev/null
  trap 'docker compose --profile tools down --volumes >/dev/null 2>&1; docker image rm "$COMPOSE_PROJECT_NAME-app" >/dev/null 2>&1' EXIT

  docker compose up --build --detach --wait --quiet-pull walletd relay reports || { docker compose logs; exit 1; }
  scripts/demo.sh || { docker compose logs walletd; exit 1; }

  echo "== nothing is lost when every part is killed"
  scripts/crash.sh || { docker compose logs --tail 50 walletd relay reports; exit 1; }

  echo "== a confirmed event must be on the disk"
  docker compose exec -T redpanda rpk topic describe wallet.transactions -c | grep -E '^write.caching +false'

  echo "== every event delivered again must change nothing"
  lag() { docker compose exec -T redpanda rpk group describe wallet-reports | awk '/^TOTAL-LAG/ { print $2 }'; }
  docker compose stop reports
  docker compose exec -T redpanda rpk group seek wallet-reports --to start
  again=$(lag)
  [ "$again" -gt 0 ] || { echo "nothing will be delivered again, so this proves nothing"; exit 1; }
  docker compose start reports
  for _ in {1..60}; do
    left=$(lag)
    [ "$left" = 0 ] && break
    sleep 1
  done
  [ "$left" = 0 ] || { echo "the reports did not catch up"; exit 1; }
  different=$(docker compose exec -T postgres psql -U postgres -d wallet -qtA <scripts/reports.sql)
  [ -z "$different" ] || { echo "$different"; exit 1; }
  echo "$again events were delivered again"

  echo "== reconcile must notice a changed balance"
  docker compose exec -T postgres psql -U postgres -d wallet -qc \
    "UPDATE accounts SET balance = balance + 1 WHERE owner_type = 'player'"
  code=0
  docker compose exec -T walletd /reconcile || code=$?
  [ "$code" = 1 ] || { echo "reconcile exited with $code, want 1"; exit 1; }

  echo "== reconcile must say when it cannot check"
  code=0
  docker compose exec -T -e DATABASE_URL=postgres://nobody@postgres:5432/wallet walletd /reconcile || code=$?
  [ "$code" = 2 ] || { echo "reconcile exited with $code, want 2"; exit 1; }

  echo "== reports must stop at an event that it cannot read"
  echo nonsense | docker compose exec -T redpanda rpk topic produce wallet.transactions
  for _ in {1..30}; do
    docker compose logs reports | grep -q 'reports failed.*offset' && break
    sleep 1
  done
  docker compose logs reports | grep 'reports failed.*offset' | head -1 | grep . || { echo "it did not"; exit 1; }

  echo "== the services must stop cleanly"
  docker compose stop walletd relay
  for service in walletd relay; do
    code=$(docker inspect --format '{{.State.ExitCode}}' "$(docker compose ps --all --quiet "$service")")
    [ "$code" = 0 ] || { echo "$service exited with $code"; exit 1; }
  done
)

case " $checks " in
  *" ${1:-all} "*) "$1"; exit ;;
esac
[ $# -eq 0 ] || { echo "usage: scripts/check.sh [${checks// /|}]" >&2; exit 2; }
docker info >/dev/null 2>&1 || { echo "Docker is not running." >&2; exit 2; }

logs=$(mktemp -d)
pids=()
for check in $checks; do
  scripts/check.sh "$check" >"$logs/$check.log" 2>&1 &
  pids+=($!)
done

failed=0
for check in $checks; do
  if wait "${pids[0]}"; then
    echo "PASS  $check"
  else
    failed=1
    echo "FAIL  $check   full log: $logs/$check.log"
    tail -25 "$logs/$check.log"
  fi
  pids=("${pids[@]:1}")
done
exit $failed
