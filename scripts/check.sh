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
}

# The generated code is committed, so it must match the queries and the migrations.
generated() { tool sqlc diff; }

vulnerable() { tool govulncheck ./...; }

test() { go build ./... && go test -race -count=1 ./...; }

# Starts the Compose file on an empty database, with a project and a port of its own.
compose() (
  export POSTGRES_PASSWORD=check WALLET_OWNER_PASSWORD=owner WALLET_APP_PASSWORD=app POSTGRES_PORT=0
  project="walletledger-check-$$"
  in_project() { docker compose --env-file /dev/null --project-name "$project" "$@"; }
  trap 'in_project down --volumes --rmi local >/dev/null 2>&1' EXIT

  in_project up --build --detach --quiet-pull
  # Not "docker compose wait", which fails when the container has already ended.
  [ "$(docker wait "$(in_project ps --all --quiet migrate)")" = 0 ] || { in_project logs; exit 1; }
  # The application role can log in and sees the system accounts.
  count=$(in_project exec -T -e PGPASSWORD=app postgres \
    psql -h 127.0.0.1 -U wallet_app -d wallet -Atc "SELECT count(*) FROM accounts WHERE owner_type = 'system'")
  [ "$count" = 4 ] || { echo "found $count system accounts, want 4"; exit 1; }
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
