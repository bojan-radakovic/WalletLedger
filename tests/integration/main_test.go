// Package integration tests the wallet against a real PostgreSQL, connected as wallet_app.
package integration

import (
	"context"
	"log"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bojan-radakovic/WalletLedger/internal/store"
	"github.com/bojan-radakovic/WalletLedger/tests/testdb"
)

// All tests share one database, so they do not run in parallel. Each one uses its own players.
var (
	pool    *pgxpool.Pool
	owner   *pgxpool.Pool
	wallets *store.Store
)

func TestMain(m *testing.M) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	db, err := testdb.Start(ctx, 20)
	if err != nil {
		log.Fatal(err)
	}
	pool, owner, wallets = db.App, db.Owner, store.New(db.App)

	code := m.Run()
	db.Close()
	cancel()
	os.Exit(code)
}
