package integration

import (
	"context"
	"slices"
	"testing"

	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
	"github.com/bojan-radakovic/WalletLedger/internal/reconcile"
)

const (
	balances     = "every balance is the sum of its entries"
	transactions = "every transaction sums to zero"
	currencies   = "every currency sums to zero"
	sameCurrency = "every entry has the currency of its account"
	betsMatch    = "every bet matches its transactions"
)

func TestReconcileFindsDamage(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))
	bet := newBet(account, 10_00)
	taken := execute(t, bet)
	returned := newBet(account, 10_00)
	execute(t, returned)
	execute(t, rollbackOf(returned))

	tests := map[string]struct {
		sql  string
		args []any
		want []string
	}{
		"changed balance": {
			`UPDATE accounts SET balance = balance + 1 WHERE id = $1`, []any{account.ID},
			[]string{balances},
		},
		"changed entry": {
			`UPDATE entries SET amount = amount + 1 WHERE transaction_id = $1 AND account_id = $2`,
			[]any{taken.TransactionID, account.ID},
			[]string{balances, transactions, currencies},
		},
		"transaction without entries": {
			`INSERT INTO transactions (type) VALUES ('DEPOSIT')`, nil,
			[]string{transactions},
		},
		"both entries in another currency": {
			`UPDATE entries SET currency = 'USD' WHERE transaction_id = $1`, []any{taken.TransactionID},
			[]string{sameCurrency},
		},
		"bet marked as rolled back, money not returned": {
			`UPDATE bets SET status = 'rolled_back' WHERE external_ref = $1`, []any{bet.ExternalRef},
			[]string{betsMatch},
		},
		"returned bet marked as placed": {
			`UPDATE bets SET status = 'placed' WHERE external_ref = $1`, []any{returned.ExternalRef},
			[]string{betsMatch},
		},
		"lost bet": {
			`DELETE FROM bets WHERE external_ref = $1`, []any{bet.ExternalRef},
			[]string{betsMatch},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			tx, err := owner.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }() // undoes the damage
			tag, err := tx.Exec(t.Context(), tt.sql, tt.args...)
			if err != nil || tag.RowsAffected() == 0 {
				t.Fatalf("nothing was damaged: %v", err)
			}

			results, err := reconcile.Check(t.Context(), tx)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, result := range results {
				if result.Problems > 0 {
					got = append(got, result.Name)
					t.Log(result.Examples)
				}
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestReconcileDuringLoad(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))

	stop := make(chan struct{})
	loadDone := make(chan []error, 1)
	go func() {
		_, errs := atOnce(8, func(int) (int, error) {
			for n := 0; ; n++ {
				select {
				case <-stop:
					return n, nil
				default:
				}
				bet := newBet(account, 1_00)
				for _, r := range []ledger.Request{bet, winIn(bet, 50), rollbackOf(bet)} {
					if _, err := wallets.Execute(t.Context(), r); err != nil {
						return n, err
					}
				}
			}
		})
		loadDone <- errs
	}()

	before := countRows(t)
	for range 30 {
		checkBooks(t)
	}
	after := countRows(t)
	close(stop)
	for _, err := range <-loadDone {
		if err != nil {
			t.Error(err)
		}
	}
	if after.Transactions == before.Transactions {
		t.Error("there was no load during the checks")
	}
}
