package integration

import (
	"errors"
	"testing"

	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
)

func TestDepositAndWithdraw(t *testing.T) {
	account := newAccount(t)

	if got := execute(t, request(ledger.Deposit, account, 100_00)); got.Balance != 100_00 {
		t.Errorf("balance after the deposit is %d", got.Balance)
	}
	if got := execute(t, request(ledger.Withdrawal, account, 30_00)); got.Balance != 70_00 {
		t.Errorf("balance after the withdrawal is %d", got.Balance)
	}
	checkBalance(t, account, 70_00)

	before := countRows(t)
	tooMuch := request(ledger.Withdrawal, account, 80_00)
	if _, err := wallets.Execute(t.Context(), tooMuch); !errors.Is(err, ledger.ErrInsufficientFunds) {
		t.Fatalf("got %v, want insufficient funds", err)
	}
	checkBalance(t, account, 70_00)
	if after := countRows(t); after != before {
		t.Errorf("a rejected withdrawal wrote rows: %+v, before %+v", after, before)
	}

	// The key was not stored, so the same request succeeds once there is enough money.
	execute(t, request(ledger.Deposit, account, 10_00))
	if got := execute(t, tooMuch); got.Balance != 0 {
		t.Errorf("balance after the second try is %d", got.Balance)
	}
}

func TestDepositMovesMoneyFromClearing(t *testing.T) {
	account := newAccount(t)
	result := execute(t, request(ledger.Deposit, account, 25_00))

	var player, clearing int64
	err := pool.QueryRow(t.Context(), `
		SELECT sum(e.amount) FILTER (WHERE a.id = $2),
		       sum(e.amount) FILTER (WHERE a.owner_type = 'system' AND a.owner_id = 'clearing' AND a.currency = 'EUR')
		FROM entries e JOIN accounts a ON a.id = e.account_id
		WHERE e.transaction_id = $1`, result.TransactionID, account.ID,
	).Scan(&player, &clearing)
	if err != nil {
		t.Fatal(err)
	}
	if player != 25_00 || clearing != -25_00 {
		t.Errorf("player got %d and clearing %d", player, clearing)
	}
}

func TestConcurrentWithdrawalsNeverOverdraw(t *testing.T) {
	account := newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))

	_, errs := atOnce(30, func(int) (ledger.Result, error) {
		return wallets.Execute(t.Context(), request(ledger.Withdrawal, account, 10_00))
	})

	succeeded := 0
	for _, err := range errs {
		switch {
		case err == nil:
			succeeded++
		case !errors.Is(err, ledger.ErrInsufficientFunds):
			t.Errorf("unexpected error: %v", err)
		}
	}
	if succeeded != 10 {
		t.Errorf("%d withdrawals succeeded, want 10", succeeded)
	}
	checkBalance(t, account, 0)
}

func TestRejectedRequestsWriteNothing(t *testing.T) {
	account := newAccount(t)
	var clearingID int64
	err := pool.QueryRow(t.Context(),
		`SELECT id FROM accounts WHERE owner_id = 'clearing' AND currency = 'EUR'`).Scan(&clearingID)
	if err != nil {
		t.Fatal(err)
	}

	isInvalid := func(err error) bool {
		var invalid *ledger.ValidationError
		return errors.As(err, &invalid)
	}
	isNotFound := func(err error) bool { return errors.Is(err, ledger.ErrAccountNotFound) }

	tests := map[string]struct {
		change func(*ledger.Request)
		want   func(error) bool
	}{
		"other currency": {func(r *ledger.Request) { r.Currency = "USD" }, isInvalid},
		"zero amount":    {func(r *ledger.Request) { r.Amount = 0 }, isInvalid},
		"no such player": {func(r *ledger.Request) { r.AccountID = 1 << 60 }, isNotFound},
		"system account": {func(r *ledger.Request) { r.AccountID = clearingID }, isNotFound},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			before := countRows(t)
			r := request(ledger.Deposit, account, 10_00)
			tt.change(&r)

			if _, err := wallets.Execute(t.Context(), r); !tt.want(err) {
				t.Errorf("got %v", err)
			}
			if after := countRows(t); after != before {
				t.Errorf("rows were written: %+v, before %+v", after, before)
			}
		})
	}
	checkBalance(t, account, 0)
}

func TestCreateAccount(t *testing.T) {
	player := unique("player")

	accounts, errs := atOnce(10, func(int) (ledger.Account, error) {
		return wallets.CreateAccount(t.Context(), player, "EUR")
	})
	for i := range accounts {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if accounts[i] != accounts[0] {
			t.Errorf("got another account: %+v and %+v", accounts[i], accounts[0])
		}
	}

	dollars, err := wallets.CreateAccount(t.Context(), player, "USD")
	if err != nil {
		t.Fatal(err)
	}
	if dollars.ID == accounts[0].ID {
		t.Error("two currencies share one account")
	}
}
