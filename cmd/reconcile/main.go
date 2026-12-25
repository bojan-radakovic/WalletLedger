// Command reconcile checks the books of the ledger. It can run while the server is working.
//
// It exits with 0 when everything is right, 1 when something is off, and 2 when it could not check.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bojan-radakovic/WalletLedger/internal/reconcile"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	problems, err := run(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "could not check the ledger:", err)
		os.Exit(2)
	}
	if problems > 0 {
		fmt.Printf("\nproblems found: %d\n", problems)
		os.Exit(1)
	}
	fmt.Println("\nthe books are right")
}

func run(ctx context.Context) (int, error) {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return 0, fmt.Errorf("DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return 0, err
	}
	defer pool.Close()

	results, err := reconcile.Run(ctx, pool)
	if err != nil {
		return 0, err
	}
	problems := 0
	for _, result := range results {
		problems += result.Problems
		if result.Problems == 0 {
			fmt.Println("ok    ", result.Name)
			continue
		}
		fmt.Println("WRONG ", result.Name)
		for _, example := range result.Examples {
			fmt.Println("       ", example)
		}
		if more := result.Problems - len(result.Examples); more > 0 {
			fmt.Printf("        and %d more\n", more)
		}
	}
	return problems, nil
}
