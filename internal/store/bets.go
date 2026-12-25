package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
	"github.com/bojan-radakovic/WalletLedger/internal/store/db"
)

const (
	placed     = "placed"
	rolledBack = "rolled_back"
)

// placeBet records the bet, unless it is already there.
func placeBet(ctx context.Context, q *db.Queries, r ledger.Request) error {
	isNew, err := insertBet(ctx, q, r, placed)
	if err != nil || isNew {
		return err
	}
	bet, err := q.LockBet(ctx, r.ExternalRef)
	if err != nil {
		return fmt.Errorf("lock bet: %w", err)
	}
	if bet.Status == rolledBack {
		return ledger.ErrBetAlreadyRolledBack
	}
	return ledger.ErrDuplicateBet
}

// rollBackBet marks the bet as rolled back, also when it has not arrived yet. It returns false
// when there is no money to give back: the bet never took any, or it was already returned.
func rollBackBet(ctx context.Context, q *db.Queries, r ledger.Request) (bool, error) {
	isNew, err := insertBet(ctx, q, r, rolledBack)
	if err != nil || isNew {
		return false, err
	}
	bet, err := q.LockBet(ctx, r.ExternalRef)
	if err != nil {
		return false, fmt.Errorf("lock bet: %w", err)
	}
	if bet.AccountID != r.AccountID || bet.RoundID != r.RoundID || bet.Amount != r.Amount || bet.Currency != r.Currency {
		return false, ledger.ErrRollbackMismatch
	}
	if bet.Status == rolledBack {
		return false, nil
	}
	if err := q.MarkBetRolledBack(ctx, r.ExternalRef); err != nil {
		return false, fmt.Errorf("mark bet as rolled back: %w", err)
	}
	return true, nil
}

// insertBet returns false when the bet already has a row. A bet and a rollback at the same moment
// both insert it, so the second one waits here until the first one has ended.
func insertBet(ctx context.Context, q *db.Queries, r ledger.Request, status string) (bool, error) {
	inserted, err := q.InsertBet(ctx, db.InsertBetParams{
		ExternalRef: r.ExternalRef,
		AccountID:   r.AccountID,
		RoundID:     r.RoundID,
		Amount:      r.Amount,
		Currency:    r.Currency,
		Status:      status,
	})
	if err != nil {
		return false, fmt.Errorf("insert bet: %w", err)
	}
	return inserted == 1, nil
}

// lockRound checks that the round of a win has a bet that still counts, and keeps it that way.
func lockRound(ctx context.Context, q *db.Queries, r ledger.Request) error {
	statuses, err := q.LockBetsOfRound(ctx, db.LockBetsOfRoundParams{AccountID: r.AccountID, RoundID: r.RoundID})
	if err != nil {
		return fmt.Errorf("lock bets of round: %w", err)
	}
	if len(statuses) == 0 {
		return ledger.ErrBetNotFound
	}
	if !slices.Contains(statuses, placed) {
		return ledger.ErrBetAlreadyRolledBack
	}
	return nil
}

// resultWithoutMoney answers a rollback that had nothing to return. If an earlier one did, the
// result names its transaction.
func resultWithoutMoney(ctx context.Context, q *db.Queries, r ledger.Request) (ledger.Result, error) {
	transactionID, err := q.GetRollbackID(ctx, r.ExternalRef)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return ledger.Result{}, fmt.Errorf("find earlier rollback: %w", err)
	}
	account, err := getAccount(ctx, q, r.AccountID)
	if err != nil {
		return ledger.Result{}, err
	}
	return ledger.Result{TransactionID: transactionID, Balance: account.Balance}, nil
}
