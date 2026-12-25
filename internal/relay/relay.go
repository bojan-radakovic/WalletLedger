// Package relay publishes the events that wait in the outbox.
//
// An event is deleted from the outbox only after Redpanda has confirmed it. When the relay dies in
// between, the next one publishes the event again. So an event can arrive twice, but is never lost.
package relay

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/types/known/timestamppb"

	eventsv1 "github.com/bojan-radakovic/WalletLedger/gen/wallet/events/v1"
	"github.com/bojan-radakovic/WalletLedger/internal/events"
)

const (
	// The lock that only one relay holds. The number has no meaning, it only has to be the same in all.
	lockID = 7_305_001

	batchSize = 500
	idle      = 100 * time.Millisecond
	pause     = time.Second // after an error, and between two tries to get the lock
)

// Publisher sends records and waits until all of them are confirmed. *kgo.Client is one.
type Publisher interface {
	ProduceSync(ctx context.Context, records ...*kgo.Record) kgo.ProduceResults
}

// Run publishes until the context ends. After an error it starts over.
func Run(ctx context.Context, pool *pgxpool.Pool, publisher Publisher, log *slog.Logger) {
	for ctx.Err() == nil {
		if err := lead(ctx, pool, publisher, log); err != nil && ctx.Err() == nil {
			log.Warn("starting over", "error", err)
			sleep(ctx, pause)
		}
	}
}

// lead waits until no other relay is active and then publishes until something fails.
//
// The lock belongs to the database connection, and everything runs on that one connection. A relay
// that loses it loses the lock too, and cannot delete anything any more.
func lead(ctx context.Context, pool *pgxpool.Pool, publisher Publisher, log *slog.Logger) error {
	acquired, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	conn := acquired.Hijack()
	defer func() {
		// Closing the connection gives the lock back, also after the context has ended.
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pause)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()

	for waiting := false; ; waiting = true {
		var leader bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, lockID).Scan(&leader); err != nil {
			return fmt.Errorf("take the lock: %w", err)
		}
		if leader {
			break
		}
		if !waiting {
			log.Info("another relay is active, waiting")
		}
		if !sleep(ctx, pause) {
			return ctx.Err()
		}
	}
	log.Info("publishing")

	for {
		published, err := publishBatch(ctx, conn, publisher)
		if err != nil {
			return err
		}
		if published < batchSize && !sleep(ctx, idle) {
			return ctx.Err()
		}
	}
}

// publishBatch has no database transaction open while it waits for Redpanda. An open one would keep
// PostgreSQL from removing old versions of the busy rows.
func publishBatch(ctx context.Context, conn *pgx.Conn, publisher Publisher) (int, error) {
	ids, records, err := nextEvents(ctx, conn)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	if err := publisher.ProduceSync(ctx, records...).FirstErr(); err != nil {
		return 0, fmt.Errorf("publish: %w", err)
	}
	// Exactly these ids. A transaction with a lower id may have been committed in the meantime.
	if _, err := conn.Exec(ctx, `DELETE FROM outbox WHERE transaction_id = ANY($1)`, ids); err != nil {
		return 0, fmt.Errorf("delete published events: %w", err)
	}
	return len(ids), nil
}

func nextEvents(ctx context.Context, conn *pgx.Conn) (ids []int64, records []*kgo.Record, err error) {
	// The entry of the player says whose money moved and how much.
	rows, err := conn.Query(ctx, `
		SELECT t.id, t.type, e.account_id, e.amount, e.currency,
		       coalesce(t.external_ref, ''), coalesce(t.round_id, ''), t.created_at
		FROM (SELECT transaction_id FROM outbox ORDER BY transaction_id LIMIT $1) o
		JOIN transactions t ON t.id = o.transaction_id
		JOIN entries e ON e.transaction_id = t.id
		JOIN accounts a ON a.id = e.account_id AND a.owner_type = 'player'
		ORDER BY t.id`, batchSize)
	if err != nil {
		return nil, nil, fmt.Errorf("read the outbox: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			event     eventsv1.TransactionCommitted
			typeName  string
			createdAt time.Time
		)
		if err := rows.Scan(&event.TransactionId, &typeName, &event.AccountId, &event.Amount, &event.Currency,
			&event.ExternalRef, &event.RoundId, &createdAt); err != nil {
			return nil, nil, fmt.Errorf("read the outbox: %w", err)
		}
		event.CreateTime = timestamppb.New(createdAt)
		if event.Type, err = events.Type(typeName); err != nil {
			return nil, nil, err
		}
		record, err := events.Encode(&event)
		if err != nil {
			return nil, nil, fmt.Errorf("encode event %d: %w", event.TransactionId, err)
		}
		ids, records = append(ids, event.TransactionId), append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the outbox: %w", err)
	}
	return ids, records, nil
}

// sleep returns false when the context ended.
func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// NewClient returns a client for Run. It creates the topic, and waits for Redpanda if it has to.
func NewClient(ctx context.Context, brokers []string, log *slog.Logger) (*kgo.Client, error) {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		// Without this, publishing would wait for ever, and nobody would see an error.
		kgo.RecordDeliveryTimeout(10*time.Second),
	)
	if err != nil {
		return nil, err
	}
	for {
		tryCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := events.CreateTopic(tryCtx, client)
		cancel()
		if err == nil {
			return client, nil
		}
		if ctx.Err() == nil {
			log.Warn("Redpanda is not ready", "error", err)
		}
		if !sleep(ctx, pause) {
			client.Close()
			return nil, errors.Join(ctx.Err(), err)
		}
	}
}
