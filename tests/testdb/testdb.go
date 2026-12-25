// Package testdb starts a real PostgreSQL for tests, set up the same way as in Docker Compose.
package testdb

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"runtime"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/bojan-radakovic/WalletLedger/migrations"
)

// DB is a migrated database in a container of its own.
type DB struct {
	App     *pgxpool.Pool // connected as wallet_app, like walletd
	Relay   *pgxpool.Pool // connected as wallet_relay
	Reports *pgxpool.Pool // connected as wallet_reports
	Owner   *pgxpool.Pool // connected as wallet_owner, to change what the services cannot
	Close   func()
}

// Start returns a database with this many connections for the application. The default size of a
// pool depends on the number of CPUs, and tests of races need several.
func Start(ctx context.Context, connections int) (db DB, err error) {
	_, file, _, _ := runtime.Caller(0)
	initScript := filepath.Join(filepath.Dir(file), "../../scripts/init-db.sh")

	container, err := postgres.Run(ctx, "postgres:19",
		postgres.WithInitScripts(initScript),
		testcontainers.WithEnv(map[string]string{
			"WALLET_OWNER_PASSWORD":   "owner",
			"WALLET_APP_PASSWORD":     "app",
			"WALLET_RELAY_PASSWORD":   "relay",
			"WALLET_REPORTS_PASSWORD": "reports",
		}),
		postgres.BasicWaitStrategies(),
	)
	db.Close = func() {
		for _, pool := range []*pgxpool.Pool{db.App, db.Relay, db.Reports, db.Owner} {
			if pool != nil {
				pool.Close()
			}
		}
		if err := testcontainers.TerminateContainer(container); err != nil {
			log.Print(err)
		}
	}
	defer func() {
		if err != nil {
			db.Close()
		}
	}()
	if err != nil {
		return db, fmt.Errorf("start PostgreSQL: %w", err)
	}

	address, err := container.PortEndpoint(ctx, "5432/tcp", "")
	if err != nil {
		return db, err
	}
	url := func(role, password string) string {
		return fmt.Sprintf("postgres://%s:%s@%s/wallet?sslmode=disable", role, password, address)
	}

	if _, err = migrations.Up(ctx, url("wallet_owner", "owner")); err != nil {
		return db, err
	}
	// A second start of cmd/migrate must find nothing to do.
	applied, err := migrations.Up(ctx, url("wallet_owner", "owner"))
	if err != nil {
		return db, err
	}
	if applied != 0 {
		return db, fmt.Errorf("the second migration applied %d files", applied)
	}

	if db.App, err = pgxpool.New(ctx, fmt.Sprintf("%s&pool_max_conns=%d", url("wallet_app", "app"), connections)); err != nil {
		return db, err
	}
	if db.Relay, err = pgxpool.New(ctx, url("wallet_relay", "relay")); err != nil {
		return db, err
	}
	if db.Reports, err = pgxpool.New(ctx, url("wallet_reports", "reports")); err != nil {
		return db, err
	}
	db.Owner, err = pgxpool.New(ctx, url("wallet_owner", "owner"))
	return db, err
}
