package ledger

import (
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"testing"
)

func valid() Request {
	return Request{Operation: Deposit, IdempotencyKey: "key-1", AccountID: 7, Amount: 10_000, Currency: "EUR"}
}

func validBet() Request {
	r := valid()
	r.Operation, r.ExternalRef, r.RoundID = Bet, "bet-1", "round-1"
	return r
}

func TestValidateReferences(t *testing.T) {
	tests := map[string]struct {
		operation          Operation
		externalRef, round string
		field              string // empty when the request is valid
	}{
		"bet":                    {Bet, "b", "r", ""},
		"bet without ref":        {Bet, "", "r", "external_ref"},
		"bet without round":      {Bet, "b", "", "round_id"},
		"rollback":               {Rollback, "b", "r", ""},
		"rollback without ref":   {Rollback, "", "r", "external_ref"},
		"rollback without round": {Rollback, "b", "", "round_id"},
		"win":                    {Win, "", "r", ""},
		"win without round":      {Win, "", "", "round_id"},
		"win with ref":           {Win, "b", "r", "external_ref"},
		"deposit with ref":       {Deposit, "b", "", "external_ref"},
		"deposit with round":     {Deposit, "", "r", "round_id"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			r := valid()
			r.Operation, r.ExternalRef, r.RoundID = tt.operation, tt.externalRef, tt.round

			err := r.Validate()
			if tt.field == "" {
				if err != nil {
					t.Errorf("a valid request was rejected: %v", err)
				}
				return
			}
			var invalid *ValidationError
			if !errors.As(err, &invalid) || invalid.Field != tt.field {
				t.Errorf("got %v, want an error about %s", err, tt.field)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatalf("a valid request was rejected: %v", err)
	}

	tests := map[string]struct {
		change func(*Request)
		field  string
	}{
		"no key":             {func(r *Request) { r.IdempotencyKey = "" }, "idempotency_key"},
		"long key":           {func(r *Request) { r.IdempotencyKey = strings.Repeat("a", 256) }, "idempotency_key"},
		"key with zero byte": {func(r *Request) { r.IdempotencyKey = "a\x00b" }, "idempotency_key"},
		"key is not UTF-8":   {func(r *Request) { r.IdempotencyKey = "\xff" }, "idempotency_key"},
		"no account":         {func(r *Request) { r.AccountID = 0 }, "account_id"},
		"zero amount":        {func(r *Request) { r.Amount = 0 }, "amount"},
		"negative amount":    {func(r *Request) { r.Amount = -1 }, "amount"},
		"huge amount":        {func(r *Request) { r.Amount = maxAmount + 1 }, "amount"},
		"unknown currency":   {func(r *Request) { r.Currency = "RSD" }, "currency"},
		"lower case":         {func(r *Request) { r.Currency = "eur" }, "currency"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			r := valid()
			tt.change(&r)

			var invalid *ValidationError
			if err := r.Validate(); !errors.As(err, &invalid) || invalid.Field != tt.field {
				t.Errorf("got %v, want an error about %s", err, tt.field)
			}
		})
	}
}

func TestPostingSumsToZero(t *testing.T) {
	tests := map[Operation]struct {
		sign         int64
		counterparty SystemAccount
	}{
		Deposit:    {1, Clearing},
		Withdrawal: {-1, Clearing},
		Bet:        {-1, House},
		Win:        {1, House},
		Rollback:   {1, House},
	}
	for operation, want := range tests {
		for _, amount := range []int64{1, 10_000, math.MaxInt64} {
			r := valid()
			r.Operation, r.Amount = operation, amount

			p, err := r.Posting()
			if err != nil {
				t.Fatal(err)
			}
			if p.Player != want.sign*amount || p.Player+p.Counter != 0 || p.Counterparty != want.counterparty {
				t.Errorf("%s of %d: got %+v", operation, amount, p)
			}
		}
	}

	r := valid()
	r.Operation = "GIFT"
	if _, err := r.Posting(); err == nil {
		t.Error("an unknown operation was accepted")
	}
}

func TestHash(t *testing.T) {
	// Stored hashes are compared with new ones, so this value must never change.
	const want = "8fd2deeb961f031e0d0227d8c5a59d5ac929e6382a907c05bffb33ed97707c60"
	if got := hex.EncodeToString(valid().Hash()); got != want {
		t.Errorf("the hash changed: got %s, want %s", got, want)
	}

	changes := map[string]func(*Request){
		"operation": func(r *Request) { r.Operation = Withdrawal },
		"account":   func(r *Request) { r.AccountID++ },
		"amount":    func(r *Request) { r.Amount++ },
		"currency":  func(r *Request) { r.Currency = "USD" },
	}
	for name, change := range changes {
		r := valid()
		change(&r)
		if string(r.Hash()) == string(valid().Hash()) {
			t.Errorf("another %s gives the same hash", name)
		}
	}

	ref, round, both := validBet(), validBet(), validBet()
	ref.ExternalRef = "bet-2"
	round.RoundID = "round-2"
	both.ExternalRef, both.RoundID = "bet-1r", "ound-1" // the same letters, split elsewhere
	for _, other := range []Request{ref, round, both} {
		if string(other.Hash()) == string(validBet().Hash()) {
			t.Errorf("%+v gives the same hash as another bet", other)
		}
	}
}
