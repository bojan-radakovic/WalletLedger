package integration

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
)

func TestApplicationCannotChangeHistory(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 10_00))

	statements := []string{
		`UPDATE entries SET amount = amount * 2`,
		`DELETE FROM entries`,
		`TRUNCATE entries`,
		`UPDATE transactions SET type = 'WIN'`,
		`DELETE FROM transactions`,
		`TRUNCATE transactions CASCADE`,
		`UPDATE accounts SET allow_negative = true`,
		`INSERT INTO accounts (owner_type, owner_id, currency, balance) VALUES ('player', 'x', 'EUR', 100)`,
		`INSERT INTO accounts (owner_type, owner_id, currency, allow_negative) VALUES ('player', 'x', 'EUR', true)`,
		`DELETE FROM requests`,
		`DELETE FROM bets`,
		`UPDATE bets SET amount = 1`,
		`UPDATE requests SET request_hash = ''`,
		`ALTER TABLE entries DISABLE TRIGGER ALL`,
		`DROP TABLE entries`,
	}
	for _, statement := range statements {
		t.Run(statement, func(t *testing.T) {
			_, err := pool.Exec(t.Context(), statement)

			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "42501" { // insufficient_privilege
				t.Errorf("got %v, want a missing privilege", err)
			}
		})
	}
}

func TestDatabaseRefusesANegativeBalance(t *testing.T) {
	account := newAccount(t)

	// What a bug in the service would do: a debit without the condition.
	_, err := pool.Exec(t.Context(), `UPDATE accounts SET balance = balance - 1 WHERE id = $1`, account.ID)

	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" { // check_violation
		t.Errorf("got %v, want a violated check", err)
	}
}
