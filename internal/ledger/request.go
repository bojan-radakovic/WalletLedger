// Package ledger holds the rules for moving money. It does not know about the database.
package ledger

import (
	"crypto/sha256"
	"fmt"
	"strconv"
)

// Operation is a kind of request that moves money. It is also the type of its transaction.
type Operation string

const (
	Deposit    Operation = "DEPOSIT"
	Withdrawal Operation = "WITHDRAWAL"
)

// Request asks to move money to or from the account of a player.
type Request struct {
	Operation      Operation
	IdempotencyKey string
	AccountID      int64
	Amount         int64 // in minor units, always above zero
	Currency       string
}

// Result is what the caller gets, also when it repeats the request later.
type Result struct {
	TransactionID int64
	Balance       int64 // of the player, right after the transaction
}

// Account is the wallet of one player in one currency.
type Account struct {
	ID       int64
	PlayerID string
	Currency string
	Balance  int64
}

// Validate checks everything that can be checked without the database.
func (r Request) Validate() error {
	if err := ValidateID("idempotency_key", r.IdempotencyKey); err != nil {
		return err
	}
	if r.AccountID <= 0 {
		return &ValidationError{"account_id", "is required"}
	}
	if r.Amount <= 0 {
		return &ValidationError{"amount", "must be greater than zero"}
	}
	if r.Amount > maxAmount {
		return &ValidationError{"amount", "is too large"}
	}
	return ValidateCurrency(r.Currency)
}

// Hash identifies the content of the request, to notice a key that is used for something else.
// Hashes are stored, so the same request must always give the same one.
func (r Request) Hash() []byte {
	h := sha256.New()
	for _, field := range []string{
		string(r.Operation),
		strconv.FormatInt(r.AccountID, 10),
		strconv.FormatInt(r.Amount, 10),
		r.Currency,
	} {
		// With its length, so the end of one field cannot be read as the start of the next.
		fmt.Fprintf(h, "%d:%s", len(field), field)
	}
	return h.Sum(nil)
}
