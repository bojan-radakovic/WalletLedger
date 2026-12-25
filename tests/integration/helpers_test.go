package integration

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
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

type rows struct{ Requests, Transactions, Entries int }

func countRows(t *testing.T) rows {
	t.Helper()
	var r rows
	err := pool.QueryRow(t.Context(), `
		SELECT (SELECT count(*) FROM requests), (SELECT count(*) FROM transactions), (SELECT count(*) FROM entries)`,
	).Scan(&r.Requests, &r.Transactions, &r.Entries)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func checkBooks(t *testing.T) {
	t.Helper()
	var wrongAccounts, wrongTransactions int
	// The context of a test has already ended in its cleanup.
	err := pool.QueryRow(context.WithoutCancel(t.Context()), `
		SELECT
			(SELECT count(*) FROM accounts a
			 WHERE balance <> (SELECT coalesce(sum(amount), 0) FROM entries WHERE account_id = a.id)),
			(SELECT count(*) FROM transactions t
			 WHERE (SELECT count(*) < 2 OR sum(amount) <> 0 FROM entries WHERE transaction_id = t.id))`,
	).Scan(&wrongAccounts, &wrongTransactions)
	if err != nil {
		t.Fatal(err)
	}
	if wrongAccounts > 0 || wrongTransactions > 0 {
		t.Errorf("the books are wrong: %d accounts, %d transactions", wrongAccounts, wrongTransactions)
	}
}
