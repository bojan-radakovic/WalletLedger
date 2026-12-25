// Package integration tests the store against a real PostgreSQL, connected as wallet_app.
package integration

import (
	"context"
	"fmt"
	"log"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/bojan-radakovic/WalletLedger/internal/store"
	"github.com/bojan-radakovic/WalletLedger/migrations"
)

// All tests share one database, so they do not run in parallel. Each one uses its own players.
var (
	pool    *pgxpool.Pool // connected as wallet_app
	owner   *pgxpool.Pool // connected as wallet_owner, to damage data
	wallets *store.Store
)

func TestMain(m *testing.M) {
	code, err := run(m)
	if err != nil {
		log.Print(err)
		code = 1
	}
	os.Exit(code)
}

func run(m *testing.M) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	container, err := postgres.Run(ctx, "postgres:19",
		postgres.WithInitScripts("../../scripts/init-db.sh"),
		testcontainers.WithEnv(map[string]string{
			"WALLET_OWNER_PASSWORD": "owner",
			"WALLET_APP_PASSWORD":   "app",
		}),
		postgres.BasicWaitStrategies(),
	)
	defer func() {
		if err := testcontainers.TerminateContainer(container); err != nil {
			log.Print(err)
		}
	}()
	if err != nil {
		return 0, fmt.Errorf("start PostgreSQL: %w", err)
	}

	address, err := container.PortEndpoint(ctx, "5432/tcp", "")
	if err != nil {
		return 0, err
	}
	url := func(role, password string) string {
		return fmt.Sprintf("postgres://%s:%s@%s/wallet?sslmode=disable", role, password, address)
	}

	if _, err := migrations.Up(ctx, url("wallet_owner", "owner")); err != nil {
		return 0, err
	}
	// A second start of cmd/migrate must find nothing to do.
	if applied, err := migrations.Up(ctx, url("wallet_owner", "owner")); err != nil || applied != 0 {
		return 0, fmt.Errorf("second migration: applied %d, error %v", applied, err)
	}

	// The default size depends on the number of CPUs, and the races need several connections.
	pool, err = pgxpool.New(ctx, url("wallet_app", "app")+"&pool_max_conns=20")
	if err != nil {
		return 0, err
	}
	defer pool.Close()
	wallets = store.New(pool)

	owner, err = pgxpool.New(ctx, url("wallet_owner", "owner"))
	if err != nil {
		return 0, err
	}
	defer owner.Close()

	return m.Run(), nil
}
