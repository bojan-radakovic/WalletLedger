package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
	"github.com/bojan-radakovic/WalletLedger/internal/store/db"
)

// GetTransaction returns a transaction with its entries. These never change, so the two reads
// always fit together.
func (s *Store) GetTransaction(ctx context.Context, id int64) (ledger.Transaction, error) {
	q := db.New(s.pool)
	row, err := q.GetTransaction(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ledger.Transaction{}, ledger.ErrTransactionNotFound
	}
	if err != nil {
		return ledger.Transaction{}, fmt.Errorf("read transaction: %w", err)
	}
	entries, err := q.ListEntriesOfTransaction(ctx, id)
	if err != nil {
		return ledger.Transaction{}, fmt.Errorf("read entries: %w", err)
	}

	transaction := ledger.Transaction{
		ID:        row.ID,
		Type:      ledger.Operation(row.Type),
		CreatedAt: row.CreatedAt.Time,
		Entries:   toEntries(entries),
	}
	if row.ExternalRef != nil {
		transaction.ExternalRef = *row.ExternalRef
	}
	if row.RoundID != nil {
		transaction.RoundID = *row.RoundID
	}
	return transaction, nil
}

// GetTransactionByKey finds the transaction of a request. A request that moved no money has none.
func (s *Store) GetTransactionByKey(ctx context.Context, key string) (ledger.Transaction, error) {
	if err := ledger.ValidateID("idempotency_key", key); err != nil {
		return ledger.Transaction{}, err
	}
	request, err := db.New(s.pool).GetRequest(ctx, key)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && request.TransactionID == nil {
		return ledger.Transaction{}, ledger.ErrTransactionNotFound
	}
	if err != nil {
		return ledger.Transaction{}, fmt.Errorf("read request: %w", err)
	}
	return s.GetTransaction(ctx, *request.TransactionID)
}

// ListEntries returns the entries of a player with an id below before, newest first.
func (s *Store) ListEntries(ctx context.Context, accountID, before int64, limit int32) ([]ledger.Entry, error) {
	q := db.New(s.pool)
	if _, err := getAccount(ctx, q, accountID); err != nil {
		return nil, err
	}
	entries, err := q.ListEntriesOfAccount(ctx, db.ListEntriesOfAccountParams{
		AccountID: accountID,
		Before:    before,
		PageSize:  limit,
	})
	if err != nil {
		return nil, fmt.Errorf("read entries: %w", err)
	}
	return toEntries(entries), nil
}

func toEntries(rows []db.Entry) []ledger.Entry {
	entries := make([]ledger.Entry, len(rows))
	for i, row := range rows {
		entries[i] = ledger.Entry{
			ID:            row.ID,
			TransactionID: row.TransactionID,
			AccountID:     row.AccountID,
			Amount:        row.Amount,
			Currency:      row.Currency,
			CreatedAt:     row.CreatedAt.Time,
		}
	}
	return entries
}
