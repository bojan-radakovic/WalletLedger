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
  export POSTGRES_PASSWORD=check WALLET_OWNER_PASSWORD=owner WALLET_APP_PASSWORD=app POSTGRES_PORT=0 WALLETD_PORT=0
  export COMPOSE_PROJECT_NAME="walletledger-check-$$" COMPOSE_ENV_FILES=/dev/null
  trap 'docker compose --profile tools down --volumes >/dev/null 2>&1; docker image rm "$COMPOSE_PROJECT_NAME-app" >/dev/null 2>&1' EXIT

  docker compose up --build --detach --wait --quiet-pull walletd || { docker compose logs; exit 1; }
  scripts/demo.sh || { docker compose logs walletd; exit 1; }

  echo "== no money is lost when the database and then the server are killed"
  scripts/crash.sh || { docker compose logs --tail 50 walletd; exit 1; }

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

  echo "== walletd must stop cleanly"
  docker compose stop walletd
  code=$(docker inspect --format '{{.State.ExitCode}}' "$(docker compose ps --all --quiet walletd)")
  [ "$code" = 0 ] || { echo "walletd exited with $code"; exit 1; }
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
