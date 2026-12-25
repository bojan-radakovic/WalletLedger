package integration

import (
	"testing"

	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
)

func TestBetAndWin(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))

	bet := newBet(account, 40_00)
	if got := execute(t, bet); got.Balance != 60_00 {
		t.Errorf("balance after the bet is %d", got.Balance)
	}
	if got := execute(t, winIn(bet, 90_00)); got.Balance != 150_00 {
		t.Errorf("balance after the win is %d", got.Balance)
	}
	// A round can pay more than once.
	if got := execute(t, winIn(bet, 5_00)); got.Balance != 155_00 {
		t.Errorf("balance after the second win is %d", got.Balance)
	}
}

func TestBetWithoutEnoughMoney(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 10_00))
	bet := newBet(account, 10_01)
	checkRejected(t, bet, ledger.ErrInsufficientFunds)

	// The bet left no row behind, so it can be sent again.
	execute(t, request(ledger.Deposit, account, 1))
	if got := execute(t, bet); got.Balance != 0 {
		t.Errorf("balance is %d", got.Balance)
	}
}

func TestRepeatedBetReturnsTheFirstBalance(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))
	bet := newBet(account, 40_00)
	first := execute(t, bet)
	execute(t, request(ledger.Deposit, account, 5_00))
	execute(t, rollbackOf(bet))

	if again := execute(t, bet); again != first {
		t.Errorf("got %+v, want the first result %+v", again, first)
	}
	checkBalance(t, account, 105_00)

	changed := bet
	changed.Amount++
	checkRejected(t, changed, ledger.ErrIdempotencyConflict)
	changed = bet
	changed.RoundID = "other"
	checkRejected(t, changed, ledger.ErrIdempotencyConflict)
}

func TestSameBetWithAnotherKey(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))
	bet := newBet(account, 10_00)
	execute(t, bet)

	bet.IdempotencyKey = unique("key")
	checkRejected(t, bet, ledger.ErrDuplicateBet)
	checkBalance(t, account, 90_00)
}

func TestRollback(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))
	bet := newBet(account, 40_00)
	execute(t, bet)

	rollback := rollbackOf(bet)
	first := execute(t, rollback)
	if first.Balance != 100_00 || first.TransactionID == 0 {
		t.Errorf("got %+v", first)
	}
	execute(t, request(ledger.Withdrawal, account, 30_00))

	if again := execute(t, rollback); again != first {
		t.Errorf("same key: got %+v, want %+v", again, first)
	}
	want := ledger.Result{TransactionID: first.TransactionID, Balance: 70_00}
	if again := execute(t, rollbackOf(bet)); again != want {
		t.Errorf("new key: got %+v, want %+v", again, want)
	}
	checkBalance(t, account, 70_00)
}

func TestRollbackBeforeBet(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))
	bet := newBet(account, 40_00)

	rollback := rollbackOf(bet)
	want := ledger.Result{TransactionID: 0, Balance: 100_00}
	for range 2 { // the second time with the same key
		if got := execute(t, rollback); got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}
	if got := execute(t, rollbackOf(bet)); got != want {
		t.Errorf("new key: got %+v, want %+v", got, want)
	}

	checkRejected(t, bet, ledger.ErrBetAlreadyRolledBack)
	checkBalance(t, account, 100_00)
}

func TestRollbackMustMatchItsBet(t *testing.T) {
	account, other := newAccount(t), newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))
	bet := newBet(account, 40_00)
	execute(t, bet)

	changes := map[string]func(*ledger.Request){
		"amount":  func(r *ledger.Request) { r.Amount++ },
		"round":   func(r *ledger.Request) { r.RoundID = "other" },
		"account": func(r *ledger.Request) { r.AccountID = other.ID },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			rollback := rollbackOf(bet)
			change(&rollback)
			checkRejected(t, rollback, ledger.ErrRollbackMismatch)
		})
	}
	checkBalance(t, account, 60_00)
	checkBalance(t, other, 0)
}

func TestWinNeedsABet(t *testing.T) {
	account, other := newAccount(t), newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))
	first := newBet(account, 10_00)
	checkRejected(t, winIn(first, 20_00), ledger.ErrBetNotFound)

	execute(t, first)
	second := newBet(account, 10_00)
	second.RoundID = first.RoundID
	execute(t, second)

	stolen := winIn(first, 20_00)
	stolen.AccountID = other.ID
	checkRejected(t, stolen, ledger.ErrBetNotFound)

	// One bet that still counts is enough.
	execute(t, rollbackOf(first))
	execute(t, winIn(first, 20_00))
	execute(t, rollbackOf(second))
	checkRejected(t, winIn(first, 20_00), ledger.ErrBetAlreadyRolledBack)

	// The win stays: only the bets were reversed.
	checkBalance(t, account, 120_00)
}
