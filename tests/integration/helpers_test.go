package integration

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
	"github.com/bojan-radakovic/WalletLedger/internal/reconcile"
)

var lastID atomic.Int64

// unique returns an id that no other test uses.
func unique(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, lastID.Add(1))
}

func newAccount(t *testing.T) ledger.Account {
	t.Helper()
	account, err := wallets.CreateAccount(t.Context(), unique("player"), "EUR")
	if err != nil {
		t.Fatal(err)
	}
	// Whatever a test does, the books must be right after it.
	t.Cleanup(func() { checkBooks(t) })
	return account
}

func request(operation ledger.Operation, account ledger.Account, amount int64) ledger.Request {
	return ledger.Request{
		Operation:      operation,
		IdempotencyKey: unique("key"),
		AccountID:      account.ID,
		Amount:         amount,
		Currency:       account.Currency,
	}
}

// newBet returns a bet in a round of its own.
func newBet(account ledger.Account, amount int64) ledger.Request {
	r := request(ledger.Bet, account, amount)
	r.ExternalRef, r.RoundID = unique("bet"), unique("round")
	return r
}

// rollbackOf returns a rollback with a key of its own.
func rollbackOf(bet ledger.Request) ledger.Request {
	r := bet
	r.Operation, r.IdempotencyKey = ledger.Rollback, unique("key")
	return r
}

func winIn(bet ledger.Request, amount int64) ledger.Request {
	r := bet
	r.Operation, r.IdempotencyKey, r.ExternalRef, r.Amount = ledger.Win, unique("key"), "", amount
	return r
}

func checkRejected(t *testing.T, r ledger.Request, want error) {
	t.Helper()
	before := countRows(t)
	if _, err := wallets.Execute(t.Context(), r); !errors.Is(err, want) {
		t.Errorf("%s: got %v, want %v", r.Operation, err, want)
	}
	if after := countRows(t); after != before {
		t.Errorf("a rejected %s wrote rows: %+v, before %+v", r.Operation, after, before)
	}
}

func execute(t *testing.T, r ledger.Request) ledger.Result {
	t.Helper()
	result, err := wallets.Execute(t.Context(), r)
	if err != nil {
		t.Fatalf("%s of %d: %v", r.Operation, r.Amount, err)
	}
	return result
}

func checkBalance(t *testing.T, account ledger.Account, want int64) {
	t.Helper()
	got, err := wallets.GetAccount(t.Context(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Balance != want {
		t.Errorf("balance is %d, want %d", got.Balance, want)
	}
}

// atOnce runs the function n times at the same moment and returns every result and error.
func atOnce[T any](n int, f func(i int) (T, error)) ([]T, []error) {
	results, errs := make([]T, n), make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			results[i], errs[i] = f(i)
		})
	}
	close(start)
	wg.Wait()
	return results, errs
}

type rows struct{ Requests, Transactions, Entries, Bets int }

func countRows(t *testing.T) rows {
	t.Helper()
	var r rows
	err := pool.QueryRow(t.Context(), `
		SELECT (SELECT count(*) FROM requests), (SELECT count(*) FROM transactions), (SELECT count(*) FROM entries),
		       (SELECT count(*) FROM bets)`,
	).Scan(&r.Requests, &r.Transactions, &r.Entries, &r.Bets)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func checkBooks(t *testing.T) {
	t.Helper()
	// The context of a test has already ended in its cleanup.
	results, err := reconcile.Run(context.WithoutCancel(t.Context()), pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range results {
		if result.Problems > 0 {
			t.Errorf("not true that %s: %v", result.Name, result.Examples)
		}
	}
}
