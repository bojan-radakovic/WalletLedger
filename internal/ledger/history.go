package ledger

import "time"

// Entry is one side of a transaction. The amount is negative when money leaves the account.
type Entry struct {
	ID            int64
	TransactionID int64
	AccountID     int64
	Amount        int64
	Currency      string
	CreatedAt     time.Time
}

// Transaction is a stored movement of money with all its entries.
type Transaction struct {
	ID          int64
	Type        Operation
	ExternalRef string // empty when the type has none
	RoundID     string // empty when the type has none
	CreatedAt   time.Time
	Entries     []Entry
}
