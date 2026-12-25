// Package reports adds up the events of the wallet per day, currency and type.
//
// Redpanda can deliver an event more than once. The id of the event and the totals are stored in one
// database transaction, so an event that arrives again changes nothing.
package reports

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"

	eventsv1 "github.com/bojan-radakovic/WalletLedger/gen/wallet/events/v1"
	"github.com/bojan-radakovic/WalletLedger/internal/events"
)

// Group is the consumer group of the reports.
const Group = "wallet-reports"

const (
	batchSize = 1000
	pause     = time.Second
)

// NewClient returns a client for Run.
func NewClient(brokers []string, group string) (*kgo.Client, error) {
	return kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(events.Topic),
		// Start with the first event, also when the stored position does not exist any more. Reading
		// events again is harmless, and missing one is not.
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		// Run commits, after the database did.
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
		// When a consumer is killed, the next one gets its partitions after this time.
		kgo.SessionTimeout(10*time.Second),
	)
}

// Run adds events to the totals until the context ends. It returns an error only for an event that it
// cannot understand: to skip it would make the totals wrong without a sign.
func Run(ctx context.Context, pool *pgxpool.Pool, client *kgo.Client, log *slog.Logger) error {
	for {
		fetches := client.PollRecords(ctx, batchSize)
		if ctx.Err() != nil {
			return nil
		}
		fetches.EachError(func(topic string, partition int32, err error) {
			log.Warn("cannot read events", "topic", topic, "partition", partition, "error", err)
		})

		records := fetches.Records()
		batch, err := decode(records)
		if err != nil {
			return err
		}
		// The same batch until it works. To poll again would move on without it.
		for {
			err := Add(ctx, pool, batch)
			if err == nil {
				break
			}
			if ctx.Err() == nil {
				log.Warn("cannot store events, trying again", "error", err)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(pause):
			}
		}
		// If this fails, the events arrive again and change nothing.
		if err := client.CommitRecords(ctx, records...); err != nil && ctx.Err() == nil {
			log.Warn("cannot commit the position", "error", err)
		}
		client.AllowRebalance()
	}
}

func decode(records []*kgo.Record) ([]*eventsv1.TransactionCommitted, error) {
	batch := make([]*eventsv1.TransactionCommitted, 0, len(records))
	for _, record := range records {
		event, err := events.Decode(record.Value)
		if err != nil {
			return nil, fmt.Errorf("event at partition %d, offset %d: %w", record.Partition, record.Offset, err)
		}
		batch = append(batch, event)
	}
	return batch, nil
}

type group struct {
	day            time.Time
	currency, name string
}

type total struct{ transactions, amount int64 }

// Add adds the events that were not added before to the totals.
func Add(ctx context.Context, pool *pgxpool.Pool, batch []*eventsv1.TransactionCommitted) error {
	if len(batch) == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		isNew, err := markProcessed(ctx, tx, batch)
		if err != nil {
			return err
		}

		totals := map[group]total{}
		for _, event := range batch {
			if !isNew[event.GetTransactionId()] {
				continue
			}
			delete(isNew, event.GetTransactionId()) // it can be in the batch twice
			key := group{
				day:      event.GetCreateTime().AsTime().Truncate(24 * time.Hour), // in UTC
				currency: event.GetCurrency(),
				name:     events.TypeName(event.GetType()),
			}
			t := totals[key]
			totals[key] = total{t.transactions + 1, t.amount + event.GetAmount()}
		}
		return addTotals(ctx, tx, totals)
	})
}

// markProcessed returns the ids that are new. If another consumer stores the same event right now, it
// waits for that one. The order of the ids keeps two consumers from waiting for each other.
func markProcessed(ctx context.Context, tx pgx.Tx, batch []*eventsv1.TransactionCommitted) (map[int64]bool, error) {
	ids := make([]int64, 0, len(batch))
	for _, event := range batch {
		ids = append(ids, event.GetTransactionId())
	}
	slices.Sort(ids)
	rows, err := tx.Query(ctx, `
		INSERT INTO reports.processed_events (transaction_id)
		SELECT unnest($1::bigint[])
		ON CONFLICT DO NOTHING
		RETURNING transaction_id`, slices.Compact(ids))
	if err != nil {
		return nil, fmt.Errorf("store event ids: %w", err)
	}
	newIDs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("store event ids: %w", err)
	}
	isNew := make(map[int64]bool, len(newIDs))
	for _, id := range newIDs {
		isNew[id] = true
	}
	return isNew, nil
}

func addTotals(ctx context.Context, tx pgx.Tx, totals map[group]total) error {
	groups := make([]group, 0, len(totals))
	for g := range totals {
		groups = append(groups, g)
	}
	slices.SortFunc(groups, func(a, b group) int {
		return cmp.Or(a.day.Compare(b.day), cmp.Compare(a.currency, b.currency), cmp.Compare(a.name, b.name))
	})
	for _, g := range groups {
		_, err := tx.Exec(ctx, `
			INSERT INTO reports.daily_totals AS t (day, currency, type, transactions, amount)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (day, currency, type) DO UPDATE
			SET transactions = t.transactions + excluded.transactions, amount = t.amount + excluded.amount`,
			g.day, g.currency, g.name, totals[g].transactions, totals[g].amount)
		if err != nil {
			return fmt.Errorf("add to the totals: %w", err)
		}
	}
	return nil
}
