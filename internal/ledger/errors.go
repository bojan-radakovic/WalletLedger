package ledger

import (
	"errors"
	"fmt"
)

// The reasons to reject a valid request. A rejected request writes nothing.
var (
	ErrAccountNotFound     = errors.New("account not found")
	ErrTransactionNotFound = errors.New("transaction not found")
	ErrInsufficientFunds   = errors.New("insufficient funds")
	ErrIdempotencyConflict = errors.New("idempotency key was used for a different request")

	ErrDuplicateBet         = errors.New("bet was already placed with another idempotency key")
	ErrBetNotFound          = errors.New("no bet in this round")
	ErrBetAlreadyRolledBack = errors.New("bet was already rolled back")
	ErrRollbackMismatch     = errors.New("rollback does not match its bet")
)

// ValidationError says which field of a request is wrong.
type ValidationError struct {
	Field   string
	Problem string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%s %s", e.Field, e.Problem)
}
