// Package load tests the ledger with many requests at once, and measures its speed.
package load

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
	"github.com/bojan-radakovic/WalletLedger/internal/reconcile"
	"github.com/bojan-radakovic/WalletLedger/internal/store"
	"github.com/bojan-radakovic/WalletLedger/tests/testdb"
)

var (
	seed = flag.Uint64("seed", 1, "seed of the random operations")

	db      testdb.DB
	wallets *store.Store
	lastID  atomic.Int64
)

func TestMain(m *testing.M) {
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	var err error
	if db, err = testdb.Start(ctx, 64); err != nil {
		log.Fatal(err)
	}
	wallets = store.New(db.App)

	code := m.Run()
	db.Close()
	cancel()
	os.Exit(code)
}

func unique(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, lastID.Add(1))
}

func newAccount(t testing.TB, balance int64) ledger.Account {
	t.Helper()
	account, err := wallets.CreateAccount(t.Context(), unique("player"), "EUR")
	if err != nil {
		t.Fatal(err)
	}
	if balance > 0 {
		if _, err := wallets.Execute(t.Context(), request(ledger.Deposit, account.ID, balance)); err != nil {
			t.Fatal(err)
		}
	}
	return account
}

func request(operation ledger.Operation, accountID, amount int64) ledger.Request {
	return ledger.Request{
		Operation: operation, IdempotencyKey: unique("key"), AccountID: accountID, Amount: amount, Currency: "EUR",
	}
}

func newBet(accountID, amount int64) ledger.Request {
	r := request(ledger.Bet, accountID, amount)
	r.ExternalRef, r.RoundID = unique("bet"), unique("round")
	return r
}

func checkBalance(t *testing.T, accountID, want int64) {
	t.Helper()
	account, err := wallets.GetAccount(t.Context(), accountID)
	if err != nil {
		t.Fatal(err)
	}
	if account.Balance != want {
		t.Errorf("account %d has %d, want %d", accountID, account.Balance, want)
	}
}

func checkBooks(t *testing.T) {
	t.Helper()
	results, err := reconcile.Run(t.Context(), db.App)
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range results {
		if result.Problems > 0 {
			t.Errorf("not true that %s: %v", result.Name, result.Examples)
		}
	}
}

func TestHundredBetsOnMoneyForFifty(t *testing.T) {
	account := newAccount(t, 500_00)

	var succeeded, refused atomic.Int64
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			<-start
			result, err := wallets.Execute(t.Context(), newBet(account.ID, 10_00))
			switch {
			case err == nil && result.Balance >= 0:
				succeeded.Add(1)
			case errors.Is(err, ledger.ErrInsufficientFunds):
				refused.Add(1)
			default:
				t.Errorf("got balance %d and error %v", result.Balance, err)
			}
		})
	}
	close(start)
	wg.Wait()

	if succeeded.Load() != 50 || refused.Load() != 50 {
		t.Errorf("%d bets succeeded and %d were refused, want 50 and 50", succeeded.Load(), refused.Load())
	}
	checkBalance(t, account.ID, 0)
	checkBooks(t)
}

// movements is what the callers were told. It must be what the database has in the end.
type movements struct {
	mu    sync.Mutex
	byTxn map[int64]ledger.Request
}

func (m *movements) add(transactionID int64, r ledger.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byTxn[transactionID] = r
}

// The seed repeats the requests of every worker, but not how the workers get mixed.
func TestRandomOperations(t *testing.T) {
	const operations, workers, players, betsEach = 10_000, 25, 10, 150
	t.Logf("run it again with: go test ./tests/load -run TestRandomOperations -args -seed %d", *seed)

	told := &movements{byTxn: map[int64]ledger.Request{}}
	var accounts []int64
	var bets []ledger.Request // shared by all workers, so they get in each other's way
	random := rand.New(rand.NewPCG(*seed, 0))
	for range players {
		account := newAccount(t, 0)
		accounts = append(accounts, account.ID)
		for round := range betsEach {
			bet := newBet(account.ID, 1+random.Int64N(20_00))
			bet.RoundID = fmt.Sprintf("%d-round-%d", account.ID, round/3) // three bets in a round
			bets = append(bets, bet)
		}
	}

	var wg sync.WaitGroup
	var refused atomic.Int64
	for worker := range workers {
		wg.Go(func() {
			random := rand.New(rand.NewPCG(*seed, uint64(worker)+1))
			var done []ledger.Request
			var results []ledger.Result
			for range operations / workers {
				account := accounts[random.IntN(players)]
				bet := bets[random.IntN(len(bets))]

				var r ledger.Request
				switch random.IntN(8) {
				case 0, 1:
					r = request(ledger.Deposit, account, 1+random.Int64N(50_00))
				case 2:
					r = request(ledger.Withdrawal, account, 1+random.Int64N(50_00))
				case 3, 4:
					r = bet // often sent by another worker too, with the same key
				case 5:
					r = request(ledger.Win, bet.AccountID, 1+random.Int64N(30_00))
					r.RoundID = bet.RoundID
				case 6: // may come before its bet
					r = bet
					r.Operation, r.IdempotencyKey = ledger.Rollback, unique("key")
				case 7: // an earlier request again, sometimes with another amount
					if len(done) == 0 {
						r = request(ledger.Deposit, account, 1_00)
						break
					}
					i := random.IntN(len(done))
					r = done[i]
					if random.IntN(2) == 0 {
						r.Amount++
						if _, err := wallets.Execute(t.Context(), r); !errors.Is(err, ledger.ErrIdempotencyConflict) {
							t.Errorf("changed %s: got %v", r.Operation, err)
						}
						continue
					}
					if again, err := wallets.Execute(t.Context(), r); err != nil || again != results[i] {
						t.Errorf("repeated %s: got %+v and %v, want %+v", r.Operation, again, err, results[i])
					}
					continue
				}

				result, err := wallets.Execute(t.Context(), r)
				switch {
				case err == nil:
					done, results = append(done, r), append(results, result)
					if result.TransactionID != 0 {
						told.add(result.TransactionID, r)
					}
				case errors.Is(err, ledger.ErrInsufficientFunds), errors.Is(err, ledger.ErrBetNotFound),
					errors.Is(err, ledger.ErrBetAlreadyRolledBack):
					refused.Add(1)
				default:
					t.Errorf("%s: %v", r.Operation, err)
				}
			}
		})
	}
	wg.Wait()

	want := map[int64]int64{}
	for _, r := range told.byTxn {
		posting, err := r.Posting()
		if err != nil {
			t.Fatal(err)
		}
		want[r.AccountID] += posting.Player
	}
	for _, account := range accounts {
		checkBalance(t, account, want[account])
	}
	checkBooks(t)
	t.Logf("%d transactions, %d requests refused", len(told.byTxn), refused.Load())
	if len(told.byTxn) < operations/4 || refused.Load() == 0 {
		t.Error("the load was not mixed enough to prove anything")
	}
}
