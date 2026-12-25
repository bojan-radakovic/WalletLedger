// Package events tests the way of an event from the wallet to the reports, with a real PostgreSQL
// and a real Redpanda.
package events

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/twmb/franz-go/pkg/kgo"

	eventsv1 "github.com/bojan-radakovic/WalletLedger/gen/wallet/events/v1"
	"github.com/bojan-radakovic/WalletLedger/internal/events"
	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
	"github.com/bojan-radakovic/WalletLedger/internal/relay"
	"github.com/bojan-radakovic/WalletLedger/internal/reports"
	"github.com/bojan-radakovic/WalletLedger/internal/store"
	"github.com/bojan-radakovic/WalletLedger/tests/testdb"
)

// All tests share one database and one topic, so they do not run in parallel.
var (
	db      testdb.DB
	wallets *store.Store
	brokers []string
	quiet   = slog.New(slog.NewTextHandler(io.Discard, nil))
)

func TestMain(m *testing.M) { os.Exit(run(m)) }

func run(m *testing.M) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	type started struct {
		container *redpanda.Container
		err       error
	}
	broker := make(chan started, 1)
	go func() {
		container, err := redpanda.Run(ctx, "redpandadata/redpanda:v26.2.2",
			redpanda.WithBootstrapConfig("group_initial_rebalance_delay", 0)) // consumers start at once
		broker <- started{container, err}
	}()
	var err error
	db, err = testdb.Start(ctx, 20)
	rp := <-broker
	defer func() {
		if err := testcontainers.TerminateContainer(rp.container); err != nil {
			log.Print(err)
		}
	}()
	if err != nil {
		log.Print(err)
		return 1
	}
	defer db.Close()
	if rp.err != nil {
		log.Print(rp.err)
		return 1
	}
	address, err := rp.container.KafkaSeedBroker(ctx)
	if err != nil {
		log.Print(err)
		return 1
	}
	brokers, wallets = []string{address}, store.New(db.App)
	return m.Run()
}

var lastID atomic.Int64

func unique(name string) string { return fmt.Sprintf("%s-%d", name, lastID.Add(1)) }

func newAccount(t *testing.T, currency string) int64 {
	t.Helper()
	account, err := wallets.CreateAccount(t.Context(), unique("player"), currency)
	if err != nil {
		t.Fatal(err)
	}
	return account.ID
}

func request(operation ledger.Operation, accountID, amount int64) ledger.Request {
	r := ledger.Request{
		Operation: operation, IdempotencyKey: unique("key"), AccountID: accountID, Amount: amount, Currency: "EUR",
	}
	if operation == ledger.Bet {
		r.ExternalRef, r.RoundID = unique("bet"), unique("round")
	}
	return r
}

func execute(t *testing.T, r ledger.Request) int64 {
	t.Helper()
	result, err := wallets.Execute(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	return result.TransactionID
}

// deposits makes some transactions and returns their ids.
func deposits(t *testing.T, count int) []int64 {
	t.Helper()
	account := newAccount(t, "EUR")
	var ids []int64
	for range count {
		ids = append(ids, execute(t, request(ledger.Deposit, account, 100)))
	}
	return ids
}

// publisher counts what it publishes, and can fail after it has published.
type publisher struct {
	relay.Publisher
	records  atomic.Int64
	failures atomic.Int64 // how many times to fail
}

func (p *publisher) ProduceSync(ctx context.Context, records ...*kgo.Record) kgo.ProduceResults {
	results := p.Publisher.ProduceSync(ctx, records...)
	if results.FirstErr() == nil {
		p.records.Add(int64(len(records)))
		if p.failures.Add(-1) >= 0 {
			return kgo.ProduceResults{{Err: fmt.Errorf("the relay died after publishing")}}
		}
	}
	return results
}

func newPublisher(t *testing.T, failures int64) *publisher {
	t.Helper()
	client, err := relay.NewClient(t.Context(), brokers, quiet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	p := &publisher{Publisher: client}
	p.failures.Store(failures)
	return p
}

// startRelay returns a function that stops the relay. It also stops at the end of the test.
func startRelay(t *testing.T, p relay.Publisher) (stop func()) {
	t.Helper()
	return start(t, func(ctx context.Context) { relay.Run(ctx, db.Relay, p, quiet) })
}

func startReports(t *testing.T) (stop func()) {
	t.Helper()
	return startReportsWithLog(t, quiet)
}

func startReportsWithLog(t *testing.T, log *slog.Logger) (stop func()) {
	t.Helper()
	client, err := reports.NewClient(brokers, reports.Group)
	if err != nil {
		t.Fatal(err)
	}
	return start(t, func(ctx context.Context) {
		defer client.CloseAllowingRebalance()
		if err := reports.Run(ctx, db.Reports, client, log); err != nil {
			t.Error(err)
		}
	})
}

func start(t *testing.T, run func(context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return stop
}

func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if check() {
			return
		}
	}
	t.Fatalf("it did not happen in 30 seconds: %s", what)
}

func number(t *testing.T, sql string, args ...any) (n int64) {
	t.Helper()
	if err := db.Owner.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// warnings counts the lines of a log.
type warnings struct{ atomic.Int64 }

func (w *warnings) Write(line []byte) (int, error) {
	w.Add(1)
	return len(line), nil
}

func (w *warnings) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

func waiting(t *testing.T) int64 { return number(t, `SELECT count(*) FROM outbox`) }

// differences counts the days, currencies and types where the reports are not what the ledger says.
func differences(t *testing.T) int64 {
	return number(t, `
		SELECT count(*)
		FROM (SELECT (t.created_at AT TIME ZONE 'UTC')::date AS day, e.currency, t.type,
		             count(*) AS transactions, sum(e.amount) AS amount
		      FROM transactions t
		      JOIN entries e ON e.transaction_id = t.id
		      JOIN accounts a ON a.id = e.account_id AND a.owner_type = 'player'
		      GROUP BY 1, 2, 3) l
		FULL JOIN reports.daily_totals r USING (day, currency, type)
		WHERE (l.transactions, l.amount) IS DISTINCT FROM (r.transactions, r.amount)`)
}

// checkReports waits until every event has arrived, and then compares the reports with the ledger.
func checkReports(t *testing.T) {
	t.Helper()
	eventually(t, "the reports have every transaction", func() bool {
		return number(t, `SELECT count(*) FROM transactions t
			WHERE NOT EXISTS (SELECT FROM reports.processed_events p WHERE p.transaction_id = t.id)`) == 0
	})
	if n := differences(t); n != 0 {
		t.Errorf("the reports differ from the ledger in %d places", n)
	}
}

// readTopic returns all events in the topic, in the order of each partition, once it has these ids.
func readTopic(t *testing.T, ids ...int64) []*eventsv1.TransactionCommitted {
	t.Helper()
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(events.Topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	missing := map[int64]bool{}
	for _, id := range ids {
		missing[id] = true
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var all []*eventsv1.TransactionCommitted
	for len(missing) > 0 {
		fetches := client.PollFetches(ctx)
		if ctx.Err() != nil {
			t.Fatalf("%d events did not arrive", len(missing))
		}
		for _, record := range fetches.Records() {
			event, err := events.Decode(record.Value)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, event)
			delete(missing, event.GetTransactionId())
		}
	}
	return all
}

func allTransactions(t *testing.T) []int64 {
	t.Helper()
	rows, err := db.Owner.Query(t.Context(), `SELECT id FROM transactions`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}
