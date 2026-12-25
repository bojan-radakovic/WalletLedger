// Package store moves money in PostgreSQL, one database transaction per request.
package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
	"github.com/bojan-radakovic/WalletLedger/internal/store/db"
)

// Store is safe for concurrent use.
type Store struct {
	pool *pgxpool.Pool
}

// New returns a store on a pool that is connected as wallet_app.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// CreateAccount opens a wallet, or returns the one the player already has in this currency.
func (s *Store) CreateAccount(ctx context.Context, playerID, currency string) (ledger.Account, error) {
	if err := ledger.ValidateID("player_id", playerID); err != nil {
		return ledger.Account{}, err
	}
	if err := ledger.ValidateCurrency(currency); err != nil {
		return ledger.Account{}, err
	}

	q := db.New(s.pool)
	err := q.InsertPlayerAccount(ctx, db.InsertPlayerAccountParams{PlayerID: playerID, Currency: currency})
	if err != nil {
		return ledger.Account{}, fmt.Errorf("insert account: %w", err)
	}
	row, err := q.GetPlayerAccountByOwner(ctx, db.GetPlayerAccountByOwnerParams{PlayerID: playerID, Currency: currency})
	if err != nil {
		return ledger.Account{}, fmt.Errorf("read account: %w", err)
	}
	return ledger.Account{ID: row.ID, PlayerID: row.OwnerID, Currency: row.Currency, Balance: row.Balance}, nil
}

// GetAccount returns the account of a player with its balance.
func (s *Store) GetAccount(ctx context.Context, id int64) (ledger.Account, error) {
	return getAccount(ctx, db.New(s.pool), id)
}

// Execute moves the money of one request. The same request with the same key moves it only once
// and returns the first result again.
func (s *Store) Execute(ctx context.Context, r ledger.Request) (ledger.Result, error) {
	if err := r.Validate(); err != nil {
		return ledger.Result{}, err
	}

	var result ledger.Result
	// Every error rolls everything back, also the idempotency key.
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		result, err = execute(ctx, db.New(tx), r)
		return err
	})
	if err != nil {
		return ledger.Result{}, err
	}
	return result, nil
}

// execute takes its locks in the order that the spec describes under "Concurrency":
// the request, the bets, the player, and last the system account, which all players share.
func execute(ctx context.Context, q *db.Queries, r ledger.Request) (ledger.Result, error) {
	inserted, err := q.InsertRequest(ctx, db.InsertRequestParams{
		IdempotencyKey: r.IdempotencyKey,
		Operation:      string(r.Operation),
		RequestHash:    r.Hash(),
	})
	if err != nil {
		return ledger.Result{}, fmt.Errorf("insert request: %w", err)
	}
	if inserted == 0 {
		return repeat(ctx, q, r)
	}

	account, err := getAccount(ctx, q, r.AccountID)
	if err != nil {
		return ledger.Result{}, err
	}
	if account.Currency != r.Currency {
		return ledger.Result{}, &ledger.ValidationError{Field: "currency", Problem: "is not the currency of the account"}
	}

	result, err := apply(ctx, q, r)
	if err != nil {
		return ledger.Result{}, err
	}

	err = q.CompleteRequest(ctx, db.CompleteRequestParams{
		IdempotencyKey: r.IdempotencyKey,
		TransactionID:  nullIfZero(result.TransactionID),
		BalanceAfter:   &result.Balance,
	})
	if err != nil {
		return ledger.Result{}, fmt.Errorf("store result: %w", err)
	}
	return result, nil
}

// apply checks the bets that the request is about, and moves the money.
func apply(ctx context.Context, q *db.Queries, r ledger.Request) (ledger.Result, error) {
	switch r.Operation {
	case ledger.Bet:
		if err := placeBet(ctx, q, r); err != nil {
			return ledger.Result{}, err
		}
	case ledger.Win:
		if err := lockRound(ctx, q, r); err != nil {
			return ledger.Result{}, err
		}
	case ledger.Rollback:
		moneyToReturn, err := rollBackBet(ctx, q, r)
		if err != nil {
			return ledger.Result{}, err
		}
		if !moneyToReturn {
			return resultWithoutMoney(ctx, q, r)
		}
	}
	return moveMoney(ctx, q, r)
}

// moveMoney writes the transaction with its entries and its event, and updates both balances.
func moveMoney(ctx context.Context, q *db.Queries, r ledger.Request) (ledger.Result, error) {
	posting, err := r.Posting()
	if err != nil {
		return ledger.Result{}, err
	}
	counterpartyID, err := q.GetSystemAccountID(ctx, db.GetSystemAccountIDParams{
		OwnerID:  string(posting.Counterparty),
		Currency: r.Currency,
	})
	if err != nil {
		return ledger.Result{}, fmt.Errorf("find system account %s: %w", posting.Counterparty, err)
	}

	balance, err := changeBalance(ctx, q, r.AccountID, posting.Player)
	if err != nil {
		return ledger.Result{}, err
	}

	transactionID, err := q.InsertTransaction(ctx, db.InsertTransactionParams{
		Type:        string(r.Operation),
		ExternalRef: nullIfZero(r.ExternalRef),
		RoundID:     nullIfZero(r.RoundID),
	})
	if err != nil {
		return ledger.Result{}, fmt.Errorf("insert transaction: %w", err)
	}
	for _, entry := range []db.InsertEntryParams{
		{TransactionID: transactionID, AccountID: r.AccountID, Amount: posting.Player, Currency: r.Currency},
		{TransactionID: transactionID, AccountID: counterpartyID, Amount: posting.Counter, Currency: r.Currency},
	} {
		if err := q.InsertEntry(ctx, entry); err != nil {
			return ledger.Result{}, fmt.Errorf("insert entry: %w", err)
		}
	}

	// In the same database transaction as the money, so no event can be lost or made up.
	if err := q.InsertOutbox(ctx, transactionID); err != nil {
		return ledger.Result{}, fmt.Errorf("insert outbox: %w", err)
	}

	err = q.AddToSystemAccount(ctx, db.AddToSystemAccountParams{ID: counterpartyID, Amount: posting.Counter})
	if err != nil {
		return ledger.Result{}, fmt.Errorf("update system account: %w", err)
	}
	return ledger.Result{TransactionID: transactionID, Balance: balance}, nil
}

// repeat returns the result of an earlier request with the same key.
func repeat(ctx context.Context, q *db.Queries, r ledger.Request) (ledger.Result, error) {
	earlier, err := q.GetRequest(ctx, r.IdempotencyKey)
	if err != nil {
		return ledger.Result{}, fmt.Errorf("read earlier request: %w", err)
	}
	if !bytes.Equal(earlier.RequestHash, r.Hash()) {
		return ledger.Result{}, ledger.ErrIdempotencyConflict
	}
	if earlier.BalanceAfter == nil {
		return ledger.Result{}, fmt.Errorf("request %q has no result", r.IdempotencyKey)
	}
	result := ledger.Result{Balance: *earlier.BalanceAfter}
	if earlier.TransactionID != nil {
		result.TransactionID = *earlier.TransactionID
	}
	return result, nil
}

// changeBalance returns the new balance of a player. The amount is negative for a debit.
func changeBalance(ctx context.Context, q *db.Queries, id, amount int64) (int64, error) {
	if amount < 0 {
		balance, err := q.DebitIfEnough(ctx, db.DebitIfEnoughParams{ID: id, Amount: -amount})
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ledger.ErrInsufficientFunds
		}
		if err != nil {
			return 0, fmt.Errorf("debit player: %w", err)
		}
		return balance, nil
	}

	balance, err := q.Credit(ctx, db.CreditParams{ID: id, Amount: amount})
	if err != nil {
		return 0, fmt.Errorf("credit player: %w", err)
	}
	return balance, nil
}

func getAccount(ctx context.Context, q *db.Queries, id int64) (ledger.Account, error) {
	row, err := q.GetPlayerAccount(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ledger.Account{}, ledger.ErrAccountNotFound
	}
	if err != nil {
		return ledger.Account{}, fmt.Errorf("read account: %w", err)
	}
	return ledger.Account{ID: row.ID, PlayerID: row.OwnerID, Currency: row.Currency, Balance: row.Balance}, nil
}

// nullIfZero stores an empty value as NULL.
func nullIfZero[T comparable](value T) *T {
	var zero T
	if value == zero {
		return nil
	}
	return &value
}
