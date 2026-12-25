package integration

import (
	"errors"
	"testing"

	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
)

func TestRepeatedRequestReturnsTheFirstResult(t *testing.T) {
	account := newAccount(t)
	deposit := request(ledger.Deposit, account, 100_00)
	first := execute(t, deposit)
	execute(t, request(ledger.Withdrawal, account, 40_00))

	before := countRows(t)
	if again := execute(t, deposit); again != first {
		t.Errorf("got %+v, want the first result %+v", again, first)
	}
	if after := countRows(t); after != before {
		t.Errorf("a repeated request wrote rows: %+v, before %+v", after, before)
	}
	checkBalance(t, account, 60_00)
}

func TestRepeatedWithdrawalSucceedsWithoutMoney(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 50_00))
	withdrawal := request(ledger.Withdrawal, account, 50_00)
	first := execute(t, withdrawal)

	// The balance is zero now, but the money was already paid out for this key.
	if again := execute(t, withdrawal); again != first {
		t.Errorf("got %+v, want the first result %+v", again, first)
	}
}

func TestConcurrentDuplicatesAreBookedOnce(t *testing.T) {
	account := newAccount(t)

	// Several rounds, because one could pass by luck.
	for round := 1; round <= 20; round++ {
		deposit := request(ledger.Deposit, account, 10_00)
		results, errs := atOnce(5, func(int) (ledger.Result, error) {
			return wallets.Execute(t.Context(), deposit)
		})
		for i := range results {
			if errs[i] != nil {
				t.Fatal(errs[i])
			}
			if results[i] != results[0] {
				t.Fatalf("different results: %+v and %+v", results[i], results[0])
			}
		}
		checkBalance(t, account, int64(round)*10_00)
	}
}

func TestKeyUsedForAnotherRequest(t *testing.T) {
	account, other := newAccount(t), newAccount(t)
	deposit := request(ledger.Deposit, account, 100_00)
	execute(t, deposit)

	changes := map[string]func(*ledger.Request){
		"amount":    func(r *ledger.Request) { r.Amount = 1_00 },
		"operation": func(r *ledger.Request) { r.Operation = ledger.Withdrawal },
		"account":   func(r *ledger.Request) { r.AccountID = other.ID },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			before := countRows(t)
			r := deposit
			change(&r)

			if _, err := wallets.Execute(t.Context(), r); !errors.Is(err, ledger.ErrIdempotencyConflict) {
				t.Errorf("got %v, want an idempotency conflict", err)
			}
			if after := countRows(t); after != before {
				t.Errorf("rows were written: %+v, before %+v", after, before)
			}
		})
	}
	checkBalance(t, account, 100_00)
	checkBalance(t, other, 0)
}
