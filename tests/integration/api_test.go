package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	walletv1 "github.com/bojan-radakovic/WalletLedger/gen/wallet/v1"
	"github.com/bojan-radakovic/WalletLedger/internal/api"
	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
	"github.com/bojan-radakovic/WalletLedger/internal/store"
)

type server struct {
	walletv1.WalletServiceClient
	stop func()       // asks the server to shut down
	done <-chan error // gets the result of Serve
	logs *safeBuffer
}

// startServer runs a real server on a free port and returns a client for it.
func startServer(t *testing.T, db *pgxpool.Pool, options api.Options) server {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.WithoutCancel(t.Context()))
	logs := &safeBuffer{}
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		done <- api.Serve(ctx, listener, store.New(db), slog.New(slog.NewJSONHandler(logs, nil)), options)
		close(finished)
	}()
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		stop()
		<-finished
	})
	return server{walletv1.NewWalletServiceClient(conn), stop, done, logs}
}

type safeBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func checkCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Errorf("got %v, want %s", err, want)
	}
}

func checkReason(t *testing.T, err error, want string) {
	t.Helper()
	checkCode(t, err, codes.FailedPrecondition)
	for _, detail := range status.Convert(err).Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok && info.GetReason() == want && info.GetDomain() == "wallet.v1" {
			return
		}
	}
	t.Errorf("no reason %s in %v", want, status.Convert(err).Proto())
}

func TestAPI(t *testing.T) {
	s, ctx := startServer(t, pool, api.Options{}), t.Context()
	t.Cleanup(func() { checkBooks(t) })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	player := unique("player")
	created, err := s.CreateAccount(ctx, &walletv1.CreateAccountRequest{PlayerId: player, Currency: "EUR"})
	must(err)
	account := created.GetAccount()
	if account.GetId() == 0 || account.GetPlayerId() != player || account.GetCurrency() != "EUR" || account.GetBalance() != 0 {
		t.Errorf("got %v", account)
	}
	id := account.GetId()

	deposit := &walletv1.DepositRequest{IdempotencyKey: unique("key"), AccountId: id, Amount: 100_00, Currency: "EUR"}
	deposited, err := s.Deposit(ctx, deposit)
	must(err)
	withdrawn, err := s.Withdraw(ctx, &walletv1.WithdrawRequest{IdempotencyKey: unique("key"), AccountId: id, Amount: 20_00, Currency: "EUR"})
	must(err)
	bet := &walletv1.BetRequest{
		IdempotencyKey: unique("key"), AccountId: id, Amount: 30_00, Currency: "EUR",
		ExternalRef: unique("bet"), RoundId: unique("round"),
	}
	placed, err := s.Bet(ctx, bet)
	must(err)
	won, err := s.Win(ctx, &walletv1.WinRequest{IdempotencyKey: unique("key"), AccountId: id, Amount: 5_00, Currency: "EUR", RoundId: bet.GetRoundId()})
	must(err)
	rollback := &walletv1.RollbackRequest{
		IdempotencyKey: unique("key"), AccountId: id, Amount: 30_00, Currency: "EUR",
		ExternalRef: bet.GetExternalRef(), RoundId: bet.GetRoundId(),
	}
	returned, err := s.Rollback(ctx, rollback)
	must(err)

	got := []int64{deposited.GetBalance(), withdrawn.GetBalance(), placed.GetBalance(), won.GetBalance(), returned.GetBalance()}
	if want := []int64{100_00, 80_00, 50_00, 55_00, 85_00}; !slices.Equal(got, want) {
		t.Errorf("balances are %v, want %v", got, want)
	}
	again, err := s.Deposit(ctx, deposit)
	must(err)
	if again.GetTransactionId() != deposited.GetTransactionId() || again.GetBalance() != 100_00 {
		t.Errorf("the repeated deposit returned %v", again)
	}
	balance, err := s.GetBalance(ctx, &walletv1.GetBalanceRequest{AccountId: id})
	must(err)
	if balance.GetBalance() != 85_00 || balance.GetCurrency() != "EUR" {
		t.Errorf("got %v", balance)
	}

	// The transaction, found both ways.
	byID, err := s.GetTransaction(ctx, &walletv1.GetTransactionRequest{
		Lookup: &walletv1.GetTransactionRequest_TransactionId{TransactionId: placed.GetTransactionId()}})
	must(err)
	byKey, err := s.GetTransaction(ctx, &walletv1.GetTransactionRequest{
		Lookup: &walletv1.GetTransactionRequest_IdempotencyKey{IdempotencyKey: bet.GetIdempotencyKey()}})
	must(err)
	if byID.String() != byKey.String() {
		t.Errorf("by id %v, by key %v", byID, byKey)
	}
	stored := byID.GetTransaction()
	if stored.GetType() != walletv1.TransactionType_TRANSACTION_TYPE_BET || stored.GetExternalRef() != bet.GetExternalRef() ||
		stored.GetRoundId() != bet.GetRoundId() || time.Since(stored.GetCreateTime().AsTime()).Abs() > time.Minute {
		t.Errorf("got %v", stored)
	}
	if e := stored.GetEntries(); len(e) != 2 || e[0].GetAccountId() != id || e[0].GetAmount() != -30_00 || e[1].GetAmount() != 30_00 {
		t.Errorf("entries are %v", e)
	}

	// The history in pages of two, newest first.
	var amounts []int64
	var pages int
	for token := ""; pages == 0 || token != ""; pages++ {
		page, err := s.ListEntries(ctx, &walletv1.ListEntriesRequest{AccountId: id, PageSize: 2, PageToken: token})
		must(err)
		for _, entry := range page.GetEntries() {
			amounts = append(amounts, entry.GetAmount())
		}
		token = page.GetNextPageToken()
	}
	if want := []int64{30_00, 5_00, -30_00, -20_00, 100_00}; !slices.Equal(amounts, want) || pages != 3 {
		t.Errorf("history is %v on %d pages, want %v on 3", amounts, pages, want)
	}
	// A page that ends exactly with the last entry has no next one.
	full, err := s.ListEntries(ctx, &walletv1.ListEntriesRequest{AccountId: id, PageSize: 5})
	must(err)
	if len(full.GetEntries()) != 5 || full.GetNextPageToken() != "" {
		t.Errorf("got %d entries and token %q", len(full.GetEntries()), full.GetNextPageToken())
	}
}

func TestAPIRollbackBeforeBetHasNoTransaction(t *testing.T) {
	s, account := startServer(t, pool, api.Options{}), newAccount(t)
	key := unique("key")
	got, err := s.Rollback(t.Context(), &walletv1.RollbackRequest{
		IdempotencyKey: key, AccountId: account.ID, Amount: 1_00, Currency: "EUR", ExternalRef: unique("bet"), RoundId: "r",
	})
	if err != nil || got.TransactionId != nil {
		t.Errorf("got %v and %v", got, err)
	}
	_, err = s.GetTransaction(t.Context(), &walletv1.GetTransactionRequest{
		Lookup: &walletv1.GetTransactionRequest_IdempotencyKey{IdempotencyKey: key}})
	checkCode(t, err, codes.NotFound)
}

func TestAPIErrors(t *testing.T) {
	s, ctx, account := startServer(t, pool, api.Options{}), t.Context(), newAccount(t)
	execute(t, request(ledger.Deposit, account, 100_00))
	bet := newBet(account, 10_00)
	execute(t, bet)
	gone := newBet(account, 10_00)
	execute(t, rollbackOf(gone))

	sendBet := func(r ledger.Request) error {
		_, err := s.Bet(ctx, &walletv1.BetRequest{IdempotencyKey: r.IdempotencyKey, AccountId: r.AccountID,
			Amount: r.Amount, Currency: r.Currency, ExternalRef: r.ExternalRef, RoundId: r.RoundID})
		return err
	}
	checkReason(t, sendBet(newBet(account, 1000_00)), "INSUFFICIENT_FUNDS")
	checkReason(t, sendBet(gone), "BET_ALREADY_ROLLED_BACK")
	changed := bet
	changed.Amount++
	checkReason(t, sendBet(changed), "IDEMPOTENCY_CONFLICT")
	duplicate := bet
	duplicate.IdempotencyKey = unique("key")
	checkReason(t, sendBet(duplicate), "DUPLICATE_BET")
	_, err := s.Win(ctx, &walletv1.WinRequest{IdempotencyKey: unique("key"), AccountId: account.ID, Amount: 1, Currency: "EUR", RoundId: "none"})
	checkReason(t, err, "BET_NOT_FOUND")
	_, err = s.Rollback(ctx, &walletv1.RollbackRequest{IdempotencyKey: unique("key"), AccountId: account.ID,
		Amount: 1, Currency: "EUR", ExternalRef: bet.ExternalRef, RoundId: bet.RoundID})
	checkReason(t, err, "ROLLBACK_MISMATCH")

	invalid := newBet(account, 0)
	checkCode(t, sendBet(invalid), codes.InvalidArgument)
	otherCurrency := newBet(account, 1)
	otherCurrency.Currency = "USD"
	checkCode(t, sendBet(otherCurrency), codes.InvalidArgument)
	unknown := newBet(account, 1)
	unknown.AccountID = 1 << 60
	checkCode(t, sendBet(unknown), codes.NotFound)
	_, err = s.CreateAccount(ctx, &walletv1.CreateAccountRequest{Currency: "EUR"})
	checkCode(t, err, codes.InvalidArgument)
	_, err = s.GetBalance(ctx, &walletv1.GetBalanceRequest{AccountId: 1 << 60})
	checkCode(t, err, codes.NotFound)
	_, err = s.GetTransaction(ctx, &walletv1.GetTransactionRequest{})
	checkCode(t, err, codes.InvalidArgument)
	_, err = s.GetTransaction(ctx, &walletv1.GetTransactionRequest{Lookup: &walletv1.GetTransactionRequest_TransactionId{TransactionId: 1 << 60}})
	checkCode(t, err, codes.NotFound)
	_, err = s.ListEntries(ctx, &walletv1.ListEntriesRequest{AccountId: 1 << 60})
	checkCode(t, err, codes.NotFound)
	_, err = s.ListEntries(ctx, &walletv1.ListEntriesRequest{AccountId: account.ID, PageSize: -1})
	checkCode(t, err, codes.InvalidArgument)
	for _, token := range []string{"?", "YWJj"} { // not base64, and "abc"
		_, err = s.ListEntries(ctx, &walletv1.ListEntriesRequest{AccountId: account.ID, PageToken: token})
		checkCode(t, err, codes.InvalidArgument)
	}
}

func TestAPILogsEveryRequest(t *testing.T) {
	s, account := startServer(t, pool, api.Options{}), newAccount(t)
	key := unique("key")
	got, err := s.Deposit(t.Context(), &walletv1.DepositRequest{IdempotencyKey: key, AccountId: account.ID, Amount: 1, Currency: "EUR"})
	if err != nil {
		t.Fatal(err)
	}

	var line struct {
		Method        string `json:"method"`
		Key           string `json:"idempotency_key"`
		TransactionID int64  `json:"transaction_id"`
		Code          string `json:"code"`
	}
	if err := json.Unmarshal([]byte(s.logs.String()), &line); err != nil {
		t.Fatalf("%v in %q", err, s.logs)
	}
	if line.Method != "/wallet.v1.WalletService/Deposit" || line.Key != key || line.TransactionID != got.GetTransactionId() || line.Code != "OK" {
		t.Errorf("got %+v", line)
	}
}

func TestAPITimeLimit(t *testing.T) {
	s, account := startServer(t, pool, api.Options{RequestTimeout: 200 * time.Millisecond}), newAccount(t)
	deposit := &walletv1.DepositRequest{IdempotencyKey: unique("key"), AccountId: account.ID, Amount: 1_00, Currency: "EUR"}

	release := hold(t, `SELECT FROM accounts WHERE id = $1 FOR NO KEY UPDATE`, account.ID)
	_, err := s.Deposit(t.Context(), deposit)
	checkCode(t, err, codes.DeadlineExceeded)
	release()

	// The caller does not know what happened, and simply sends it again.
	if _, err := s.Deposit(t.Context(), deposit); err != nil {
		t.Fatal(err)
	}
	checkBalance(t, account, 1_00)
}

func TestAPIWithoutDatabase(t *testing.T) {
	config := pool.Config()
	config.ConnConfig.Port = 1 // nothing listens there
	unreachable, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer unreachable.Close()

	s := startServer(t, unreachable, api.Options{})
	_, err = s.GetBalance(t.Context(), &walletv1.GetBalanceRequest{AccountId: 1})
	checkCode(t, err, codes.Unavailable)
	if strings.Contains(err.Error(), "wallet_app") {
		t.Errorf("the answer tells about the database: %v", err)
	}
}

func TestAPIDatabaseClosesTheConnection(t *testing.T) {
	s, account := startServer(t, pool, api.Options{}), newAccount(t)
	deposit := &walletv1.DepositRequest{IdempotencyKey: unique("key"), AccountId: account.ID, Amount: 1_00, Currency: "EUR"}

	release := hold(t, `SELECT FROM accounts WHERE id = $1 FOR NO KEY UPDATE`, account.ID)
	failed := make(chan error, 1)
	go func() {
		_, err := s.Deposit(t.Context(), deposit)
		failed <- err
	}()
	waitForBlocked(t, 1)
	_, err := pool.Exec(t.Context(), `
		SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = 'wallet' AND wait_event_type = 'Lock'`)
	if err != nil {
		t.Fatal(err)
	}
	checkCode(t, <-failed, codes.Unavailable)
	release()

	if _, err := s.Deposit(t.Context(), deposit); err != nil {
		t.Fatal(err)
	}
	checkBalance(t, account, 1_00)
}

func TestShutdownFinishesRunningRequests(t *testing.T) {
	s, account := startServer(t, pool, api.Options{}), newAccount(t)

	release := hold(t, `SELECT FROM accounts WHERE id = $1 FOR NO KEY UPDATE`, account.ID)
	answered := make(chan error, 1)
	go func() {
		_, err := s.Deposit(t.Context(), &walletv1.DepositRequest{
			IdempotencyKey: unique("key"), AccountId: account.ID, Amount: 1_00, Currency: "EUR"})
		answered <- err
	}()
	waitForBlocked(t, 1)
	s.stop()
	select {
	case err := <-s.done:
		t.Fatalf("the server did not wait for the request: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	release()

	if err := <-answered; err != nil {
		t.Errorf("the running request failed: %v", err)
	}
	if err := <-s.done; err != nil {
		t.Errorf("the server ended with %v", err)
	}
	checkBalance(t, account, 1_00)
}

func TestShutdownDoesNotWaitForever(t *testing.T) {
	s, account := startServer(t, pool, api.Options{ShutdownTimeout: 100 * time.Millisecond}), newAccount(t)

	release := hold(t, `SELECT FROM accounts WHERE id = $1 FOR NO KEY UPDATE`, account.ID)
	answered := make(chan error, 1)
	go func() {
		_, err := s.Deposit(t.Context(), &walletv1.DepositRequest{
			IdempotencyKey: unique("key"), AccountId: account.ID, Amount: 1_00, Currency: "EUR"})
		answered <- err
	}()
	waitForBlocked(t, 1)
	s.stop()
	if err := <-s.done; err != nil {
		t.Errorf("the server ended with %v", err)
	}
	checkCode(t, <-answered, codes.Unavailable)
	release()
	checkBalance(t, account, 0)
}
