package integration

import (
	"context"
	"errors"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
)

type outcome struct {
	result ledger.Result
	err    error
}

// start runs a request in the background.
func start(t *testing.T, r ledger.Request) <-chan outcome {
	done := make(chan outcome, 1)
	go func() {
		result, err := wallets.Execute(t.Context(), r)
		done <- outcome{result, err}
	}()
	return done
}

// waitForBlocked waits until this many database sessions wait for a lock.
func waitForBlocked(t *testing.T, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var got int
		err := pool.QueryRow(t.Context(),
			`SELECT count(*) FROM pg_stat_activity WHERE datname = 'wallet' AND wait_event_type = 'Lock'`).Scan(&got)
		if err != nil {
			t.Fatal(err)
		}
		if got == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("never saw %d sessions that wait for a lock", want)
}

// hold opens a transaction that keeps its locks until release is called.
func hold(t *testing.T, sql string, args ...any) (release func()) {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }) // does nothing after a commit
	if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := tx.Commit(t.Context()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Fatal(err)
		}
	}
}

func TestRollbackWaitsForItsBet(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))
	bet := newBet(account, 40_00)

	// The bet has written its row and is stopped before it takes the money.
	release := hold(t, `SELECT FROM accounts WHERE id = $1 FOR NO KEY UPDATE`, account.ID)
	betDone := start(t, bet)
	waitForBlocked(t, 1)
	rollbackDone := start(t, rollbackOf(bet))
	waitForBlocked(t, 2)
	release()

	if got := <-betDone; got.err != nil || got.result.Balance != 60_00 {
		t.Errorf("bet: got %+v", got)
	}
	if got := <-rollbackDone; got.err != nil || got.result.Balance != 100_00 {
		t.Errorf("rollback: got %+v", got)
	}
	checkBalance(t, account, 100_00)
}

func TestBetWaitsForItsRollback(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))
	bet := newBet(account, 40_00)

	// What a rollback writes when it comes first.
	release := hold(t, `
		INSERT INTO bets (external_ref, account_id, round_id, amount, currency, status)
		VALUES ($1, $2, $3, $4, 'EUR', 'rolled_back')`, bet.ExternalRef, account.ID, bet.RoundID, bet.Amount)
	betDone := start(t, bet)
	waitForBlocked(t, 1)
	release()

	if got := <-betDone; !errors.Is(got.err, ledger.ErrBetAlreadyRolledBack) {
		t.Errorf("bet: got %+v", got)
	}
	checkBalance(t, account, 100_00)
}

func TestWinWaitsForARollbackInItsRound(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))
	bet := newBet(account, 40_00)
	execute(t, bet)

	release := hold(t, `SELECT FROM accounts WHERE id = $1 FOR NO KEY UPDATE`, account.ID)
	rollbackDone := start(t, rollbackOf(bet))
	waitForBlocked(t, 1)
	winDone := start(t, winIn(bet, 80_00))
	waitForBlocked(t, 2)
	release()

	if got := <-rollbackDone; got.err != nil {
		t.Errorf("rollback: got %+v", got)
	}
	if got := <-winDone; !errors.Is(got.err, ledger.ErrBetAlreadyRolledBack) {
		t.Errorf("win: got %+v", got)
	}
	checkBalance(t, account, 100_00)
}

func TestBetAndRollbackAtOnce(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))

	betFirst := 0
	for range 200 {
		bet := newBet(account, 40_00)
		requests := []ledger.Request{bet, rollbackOf(bet)}
		_, errs := atOnce(2, func(i int) (ledger.Result, error) {
			return wallets.Execute(t.Context(), requests[i])
		})

		if errs[0] == nil {
			betFirst++
		} else if !errors.Is(errs[0], ledger.ErrBetAlreadyRolledBack) {
			t.Fatalf("bet: %v", errs[0])
		}
		if errs[1] != nil {
			t.Fatalf("rollback: %v", errs[1])
		}
		checkBalance(t, account, 100_00)
	}
	t.Logf("the bet came first %d times out of 200", betFirst)
}

func TestSameBetAtOnce(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))
	bet := newBet(account, 40_00)

	before := countRows(t)
	results, errs := atOnce(5, func(int) (ledger.Result, error) { return wallets.Execute(t.Context(), bet) })
	for i := range results {
		if errs[i] != nil || results[i] != results[0] {
			t.Errorf("got %+v and %v, the first is %+v", results[i], errs[i], results[0])
		}
	}
	if after := countRows(t); after.Transactions != before.Transactions+1 {
		t.Errorf("%d transactions were written", after.Transactions-before.Transactions)
	}
	checkBalance(t, account, 60_00)
}

func TestRollbacksWithDifferentKeysAtOnce(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))

	for range 20 {
		bet := newBet(account, 40_00)
		execute(t, bet)
		results, errs := atOnce(4, func(int) (ledger.Result, error) {
			return wallets.Execute(t.Context(), rollbackOf(bet))
		})
		for i := range results {
			if errs[i] != nil || results[i] != results[0] {
				t.Fatalf("got %+v and %v, the first is %+v", results[i], errs[i], results[0])
			}
		}
		checkBalance(t, account, 100_00)
	}
}

// Everything at once on a few players and few bets. Any error that is not a rule of the ledger
// fails the test, a deadlock included. The books are checked after it.
func TestMixedLoad(t *testing.T) {
	const seed, workers, each = 1, 12, 100
	t.Logf("seed %d", seed)

	accounts := []ledger.Account{newAccount(t), newAccount(t), newAccount(t)}
	var bets []ledger.Request
	for _, account := range accounts {
		execute(t, request(ledger.Deposit, account, 100_00))
		for range 10 {
			round := unique("round")
			for range 3 {
				bet := newBet(account, 5_00)
				bet.RoundID = round
				bets = append(bets, bet)
			}
		}
	}

	expected := []error{
		ledger.ErrInsufficientFunds, ledger.ErrBetNotFound, ledger.ErrBetAlreadyRolledBack, ledger.ErrDuplicateBet,
	}
	_, errs := atOnce(workers, func(worker int) (int, error) {
		random := rand.New(rand.NewPCG(seed, uint64(worker)))
		for range each {
			r := bets[random.IntN(len(bets))]
			switch random.IntN(5) {
			case 0: // the same bet with the same key
			case 1:
				r.IdempotencyKey = unique("key")
			case 2:
				r = rollbackOf(r)
			case 3:
				r = winIn(r, 3_00)
			case 4:
				r = request(ledger.Deposit, accounts[random.IntN(len(accounts))], 1_00)
			}

			_, err := wallets.Execute(t.Context(), r)
			known := err == nil
			for _, e := range expected {
				known = known || errors.Is(err, e)
			}
			if !known {
				return 0, err
			}
		}
		return each, nil
	})
	for _, err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}
