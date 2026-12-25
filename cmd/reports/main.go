// Command reports adds up the events of the wallet per day. Any number of them can run and share the work.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bojan-radakovic/WalletLedger/internal/reports"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, log); err != nil && ctx.Err() == nil {
		log.Error("reports failed", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, log *slog.Logger) error {
	url, brokers := os.Getenv("DATABASE_URL"), os.Getenv("KAFKA_BROKERS")
	if url == "" || brokers == "" {
		return errors.New("DATABASE_URL and KAFKA_BROKERS must be set")
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()

	client, err := reports.NewClient(strings.Split(brokers, ","), reports.Group)
	if err != nil {
		return err
	}
	defer client.CloseAllowingRebalance()

	log.Info("reading events")
	return reports.Run(ctx, pool, client, log)
}
