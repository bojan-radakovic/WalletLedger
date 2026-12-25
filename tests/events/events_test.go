package events

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"

	eventsv1 "github.com/bojan-radakovic/WalletLedger/gen/wallet/events/v1"
	"github.com/bojan-radakovic/WalletLedger/internal/events"
	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
	"github.com/bojan-radakovic/WalletLedger/internal/reports"
)

func TestFromTheWalletToTheReports(t *testing.T) {
	startRelay(t, newPublisher(t, 0))
	startReports(t)
	checkReports(t) // from the other tests
	const revenue = `SELECT coalesce(sum(turnover * 1000000 + paid_out * 1000 + revenue), 0)::bigint FROM reports.daily_revenue`
	before := number(t, revenue)

	account := newAccount(t, "EUR")
	execute(t, request(ledger.Deposit, account, 500))
	lost := request(ledger.Bet, account, 100)
	execute(t, lost)
	returned := request(ledger.Bet, account, 50)
	execute(t, returned)
	rollback := returned
	rollback.Operation, rollback.IdempotencyKey = ledger.Rollback, unique("key")
	rollbackID := execute(t, rollback)
	win := request(ledger.Win, account, 30)
	win.RoundID = lost.RoundID
	execute(t, win)
	execute(t, request(ledger.Withdrawal, account, 80))
	if _, err := wallets.Execute(t.Context(), request(ledger.Bet, account, 1_000)); !errors.Is(err, ledger.ErrInsufficientFunds) {
		t.Fatalf("got %v, want insufficient funds", err)
	}

	checkReports(t)
	// 100 were bet, 30 paid out, and 70 stay with the operator.
	if got := number(t, revenue) - before; got != 100_030_070 {
		t.Errorf("turnover, paid out and revenue changed by %d, want 100 030 070", got)
	}
	eventually(t, "the outbox is empty", func() bool { return waiting(t) == 0 })

	var ofAccount []*eventsv1.TransactionCommitted
	for _, event := range readTopic(t, allTransactions(t)...) {
		if event.GetAccountId() == account {
			ofAccount = append(ofAccount, event)
		}
	}
	var amounts []int64
	for _, event := range ofAccount {
		amounts = append(amounts, event.GetAmount())
	}
	if want := []int64{500, -100, -50, 50, 30, -80}; !slices.Equal(amounts, want) {
		t.Fatalf("the events of the player are %v, want %v: complete and in order", amounts, want)
	}
	event := ofAccount[3]
	if event.GetTransactionId() != rollbackID || events.TypeName(event.GetType()) != "ROLLBACK" ||
		event.GetExternalRef() != returned.ExternalRef || event.GetRoundId() != returned.RoundID || event.GetCurrency() != "EUR" {
		t.Errorf("the event of the rollback is %v", event)
	}
}

func TestRelayDiesAfterPublishing(t *testing.T) {
	ids := deposits(t, 20)
	startReports(t)
	p := newPublisher(t, 1)
	startRelay(t, p)
	eventually(t, "the outbox is empty", func() bool { return waiting(t) == 0 })

	copies := 0
	for _, event := range readTopic(t, ids...) {
		if event.GetTransactionId() == ids[0] {
			copies++
		}
	}
	if copies != 2 {
		t.Errorf("the event is in the topic %d times, want 2", copies)
	}
	// One more event for the same player, behind all copies: once it is counted, so are they.
	checkReports(t)
	deposits(t, 1)
	checkReports(t)
}

func TestWalletWorksWithoutRedpanda(t *testing.T) {
	nowhere, err := kgo.NewClient(kgo.SeedBrokers("127.0.0.1:1"), kgo.RecordDeliveryTimeout(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer nowhere.Close()
	stop := startRelay(t, nowhere)

	before := waiting(t)
	ids := deposits(t, 5)
	time.Sleep(2500 * time.Millisecond) // it has failed at least once
	if got := waiting(t); got != before+5 {
		t.Errorf("%d events wait, want %d", got, before+5)
	}
	stop()

	startRelay(t, newPublisher(t, 0))
	startReports(t)
	readTopic(t, ids...)
	checkReports(t)
}

func TestOneRelayAtATime(t *testing.T) {
	startReports(t)
	first, second := newPublisher(t, 0), newPublisher(t, 0)
	stopFirst := startRelay(t, first)
	deposits(t, 10)
	eventually(t, "the first relay works", func() bool { return waiting(t) == 0 })
	startRelay(t, second)
	deposits(t, 10)
	time.Sleep(1500 * time.Millisecond) // the second one has asked for the lock at least once
	eventually(t, "the outbox is empty", func() bool { return waiting(t) == 0 })
	if n := second.records.Load(); n != 0 {
		t.Errorf("the second relay published %d events while the first one was active", n)
	}

	stopFirst()
	deposits(t, 10)
	eventually(t, "the second relay takes over", func() bool { return waiting(t) == 0 })
	if second.records.Load() == 0 {
		t.Error("nobody took over")
	}

	// A relay that loses its database connection loses the lock, and has to start over.
	if killed := kill(t); killed != 1 {
		t.Errorf("%d connections had the lock, want 1", killed)
	}
	deposits(t, 10)
	eventually(t, "it comes back", func() bool { return waiting(t) == 0 })
	checkReports(t)
}

// kill ends the connection that has the lock of the relay.
func kill(t *testing.T) (killed int64) {
	t.Helper()
	err := db.Relay.QueryRow(t.Context(), `
		SELECT count(pg_terminate_backend(pid)) FROM pg_locks WHERE locktype = 'advisory' AND granted`).Scan(&killed)
	if err != nil {
		t.Fatal(err)
	}
	return killed
}

// The ids of two players are not always committed in their order.
func TestLowerIDIsCommittedLater(t *testing.T) {
	startRelay(t, newPublisher(t, 0))
	startReports(t)
	slow, err := wallets.CreateAccount(t.Context(), unique("player"), "USD")
	if err != nil {
		t.Fatal(err)
	}
	// Stops the deposit in USD after it has its id, and lets EUR pass.
	tx, err := db.Owner.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `SELECT FROM accounts WHERE owner_type = 'system' AND currency = 'USD' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	low := make(chan int64, 1)
	go func() {
		r := request(ledger.Deposit, slow.ID, 100)
		r.Currency = "USD"
		result, err := wallets.Execute(t.Context(), r)
		if err != nil {
			t.Error(err)
		}
		low <- result.TransactionID
	}()
	eventually(t, "the deposit waits", func() bool { return number(t, `SELECT count(*) FROM pg_locks WHERE NOT granted`) > 0 })

	high := deposits(t, 1)[0]
	readTopic(t, high)
	eventually(t, "the higher id is gone", func() bool { return waiting(t) == 0 })
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	lowID := <-low
	if lowID >= high {
		t.Fatalf("the test is wrong: %d is not below %d", lowID, high)
	}
	readTopic(t, lowID)
	checkReports(t)
}

func TestSameEventsAtTheSameTime(t *testing.T) {
	stop := startRelay(t, newPublisher(t, 0))
	ids := deposits(t, 200)
	batch := readTopic(t, allTransactions(t)...)
	stop()
	batch = append(batch, batch...) // and twice in the batch

	var workers sync.WaitGroup
	for worker := range 8 {
		workers.Go(func() {
			mine := slices.Clone(batch)
			if worker%2 == 1 {
				slices.Reverse(mine)
			}
			if err := reports.Add(t.Context(), db.Reports, mine); err != nil {
				t.Error(err)
			}
		})
	}
	workers.Wait()
	if n := number(t, `SELECT count(*) FROM reports.processed_events WHERE transaction_id = ANY($1)`, ids); n != 200 {
		t.Errorf("%d events are stored, want 200", n)
	}
	if n := differences(t); n != 0 {
		t.Errorf("the reports differ from the ledger in %d places", n)
	}
}

// The database refuses the totals for a while. Events must neither be skipped nor counted twice, also
// when the reports are restarted in that time.
func TestReportsCannotStore(t *testing.T) {
	startRelay(t, newPublisher(t, 0))
	var refused, refusedAgain warnings
	stop := startReportsWithLog(t, refused.logger())
	deposits(t, 1)
	checkReports(t)

	owner(t, `REVOKE INSERT ON reports.daily_totals FROM wallet_reports`)
	defer owner(t, `GRANT INSERT ON reports.daily_totals TO wallet_reports`)
	deposits(t, 20)
	eventually(t, "the outbox is empty", func() bool { return waiting(t) == 0 })
	eventually(t, "it was refused, and tried again", func() bool { return refused.Load() >= 2 })
	if n := number(t, `SELECT count(*) FROM transactions`) - number(t, `SELECT count(*) FROM reports.processed_events`); n != 20 {
		t.Errorf("%d events wait for the reports, want 20", n)
	}
	stop()
	startReportsWithLog(t, refusedAgain.logger())
	deposits(t, 20)
	eventually(t, "the next one was refused too", func() bool { return refusedAgain.Load() >= 1 })

	owner(t, `GRANT INSERT ON reports.daily_totals TO wallet_reports`)
	deposits(t, 5)
	checkReports(t)
}

func owner(t *testing.T, sql string) {
	t.Helper()
	if _, err := db.Owner.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func TestPrivileges(t *testing.T) {
	for _, c := range []struct {
		name string
		pool *pgxpool.Pool
		sql  string
	}{
		{"walletd deletes an event", db.App, `DELETE FROM outbox`},
		{"walletd changes a report", db.App, `UPDATE reports.daily_totals SET amount = 0`},
		{"relay changes a balance", db.Relay, `UPDATE accounts SET balance = 0`},
		{"relay reads a balance", db.Relay, `SELECT balance FROM accounts`},
		{"relay adds an entry", db.Relay, `INSERT INTO entries (transaction_id, account_id, amount, currency) VALUES (1, 1, 1, 'EUR')`},
		{"reports read the wallet", db.Reports, `SELECT * FROM entries`},
		{"reports read the outbox", db.Reports, `SELECT * FROM outbox`},
		{"reports forget an event", db.Reports, `DELETE FROM reports.processed_events`},
	} {
		_, err := c.pool.Exec(t.Context(), c.sql)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" { // insufficient_privilege
			t.Errorf("%s: got %v, want permission denied", c.name, err)
		}
	}
}
