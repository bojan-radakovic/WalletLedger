package ledger

import "fmt"

// SystemAccount is the owner of an account that is not a player's. There is one per currency.
type SystemAccount string

// Clearing holds money in transit from or to a payment provider.
const Clearing SystemAccount = "clearing"

// Posting says where the money of a request goes. The two amounts always sum to zero.
type Posting struct {
	Player       int64
	Counterparty SystemAccount
	Counter      int64
}

// Posting applies the double-entry rules to the request.
func (r Request) Posting() (Posting, error) {
	switch r.Operation {
	case Deposit:
		return Posting{Player: r.Amount, Counterparty: Clearing, Counter: -r.Amount}, nil
	case Withdrawal:
		return Posting{Player: -r.Amount, Counterparty: Clearing, Counter: r.Amount}, nil
	default:
		return Posting{}, fmt.Errorf("unknown operation %q", r.Operation)
	}
}
