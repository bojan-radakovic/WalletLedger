// Package api serves the wallet over gRPC.
package api

import (
	"context"
	"encoding/base64"
	"math"
	"strconv"

	"google.golang.org/protobuf/types/known/timestamppb"

	walletv1 "github.com/bojan-radakovic/WalletLedger/gen/wallet/v1"
	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
	"github.com/bojan-radakovic/WalletLedger/internal/store"
)

const (
	defaultPageSize = 50
	maxPageSize     = 200
)

// service returns the errors of the ledger as they are. The interceptor turns them into a status.
type service struct {
	walletv1.UnimplementedWalletServiceServer
	store *store.Store
}

func (s *service) CreateAccount(ctx context.Context, r *walletv1.CreateAccountRequest) (*walletv1.CreateAccountResponse, error) {
	account, err := s.store.CreateAccount(ctx, r.GetPlayerId(), r.GetCurrency())
	if err != nil {
		return nil, err
	}
	return &walletv1.CreateAccountResponse{Account: &walletv1.Account{
		Id:       account.ID,
		PlayerId: account.PlayerID,
		Currency: account.Currency,
		Balance:  account.Balance,
	}}, nil
}

func (s *service) GetBalance(ctx context.Context, r *walletv1.GetBalanceRequest) (*walletv1.GetBalanceResponse, error) {
	account, err := s.store.GetAccount(ctx, r.GetAccountId())
	if err != nil {
		return nil, err
	}
	return &walletv1.GetBalanceResponse{Balance: account.Balance, Currency: account.Currency}, nil
}

func (s *service) Deposit(ctx context.Context, r *walletv1.DepositRequest) (*walletv1.DepositResponse, error) {
	result, err := s.store.Execute(ctx, ledger.Request{
		Operation:      ledger.Deposit,
		IdempotencyKey: r.GetIdempotencyKey(),
		AccountID:      r.GetAccountId(),
		Amount:         r.GetAmount(),
		Currency:       r.GetCurrency(),
	})
	if err != nil {
		return nil, err
	}
	return &walletv1.DepositResponse{TransactionId: result.TransactionID, Balance: result.Balance}, nil
}

func (s *service) Withdraw(ctx context.Context, r *walletv1.WithdrawRequest) (*walletv1.WithdrawResponse, error) {
	result, err := s.store.Execute(ctx, ledger.Request{
		Operation:      ledger.Withdrawal,
		IdempotencyKey: r.GetIdempotencyKey(),
		AccountID:      r.GetAccountId(),
		Amount:         r.GetAmount(),
		Currency:       r.GetCurrency(),
	})
	if err != nil {
		return nil, err
	}
	return &walletv1.WithdrawResponse{TransactionId: result.TransactionID, Balance: result.Balance}, nil
}

func (s *service) Bet(ctx context.Context, r *walletv1.BetRequest) (*walletv1.BetResponse, error) {
	result, err := s.store.Execute(ctx, ledger.Request{
		Operation:      ledger.Bet,
		IdempotencyKey: r.GetIdempotencyKey(),
		AccountID:      r.GetAccountId(),
		Amount:         r.GetAmount(),
		Currency:       r.GetCurrency(),
		ExternalRef:    r.GetExternalRef(),
		RoundID:        r.GetRoundId(),
	})
	if err != nil {
		return nil, err
	}
	return &walletv1.BetResponse{TransactionId: result.TransactionID, Balance: result.Balance}, nil
}

func (s *service) Win(ctx context.Context, r *walletv1.WinRequest) (*walletv1.WinResponse, error) {
	result, err := s.store.Execute(ctx, ledger.Request{
		Operation:      ledger.Win,
		IdempotencyKey: r.GetIdempotencyKey(),
		AccountID:      r.GetAccountId(),
		Amount:         r.GetAmount(),
		Currency:       r.GetCurrency(),
		RoundID:        r.GetRoundId(),
	})
	if err != nil {
		return nil, err
	}
	return &walletv1.WinResponse{TransactionId: result.TransactionID, Balance: result.Balance}, nil
}

func (s *service) Rollback(ctx context.Context, r *walletv1.RollbackRequest) (*walletv1.RollbackResponse, error) {
	result, err := s.store.Execute(ctx, ledger.Request{
		Operation:      ledger.Rollback,
		IdempotencyKey: r.GetIdempotencyKey(),
		AccountID:      r.GetAccountId(),
		Amount:         r.GetAmount(),
		Currency:       r.GetCurrency(),
		ExternalRef:    r.GetExternalRef(),
		RoundID:        r.GetRoundId(),
	})
	if err != nil {
		return nil, err
	}
	response := &walletv1.RollbackResponse{Balance: result.Balance}
	if result.TransactionID != 0 {
		response.TransactionId = &result.TransactionID
	}
	return response, nil
}

func (s *service) GetTransaction(ctx context.Context, r *walletv1.GetTransactionRequest) (*walletv1.GetTransactionResponse, error) {
	var transaction ledger.Transaction
	var err error
	switch lookup := r.GetLookup().(type) {
	case *walletv1.GetTransactionRequest_TransactionId:
		transaction, err = s.store.GetTransaction(ctx, lookup.TransactionId)
	case *walletv1.GetTransactionRequest_IdempotencyKey:
		transaction, err = s.store.GetTransactionByKey(ctx, lookup.IdempotencyKey)
	default:
		err = &ledger.ValidationError{Field: "transaction_id or idempotency_key", Problem: "is required"}
	}
	if err != nil {
		return nil, err
	}
	return &walletv1.GetTransactionResponse{Transaction: &walletv1.Transaction{
		Id:          transaction.ID,
		Type:        transactionTypes[transaction.Type],
		ExternalRef: transaction.ExternalRef,
		RoundId:     transaction.RoundID,
		CreateTime:  timestamppb.New(transaction.CreatedAt),
		Entries:     toProto(transaction.Entries),
	}}, nil
}

func (s *service) ListEntries(ctx context.Context, r *walletv1.ListEntriesRequest) (*walletv1.ListEntriesResponse, error) {
	size := r.GetPageSize()
	switch {
	case size < 0:
		return nil, &ledger.ValidationError{Field: "page_size", Problem: "must not be negative"}
	case size == 0:
		size = defaultPageSize
	case size > maxPageSize:
		size = maxPageSize
	}
	before, err := parsePageToken(r.GetPageToken())
	if err != nil {
		return nil, err
	}

	// One more than asked for, to know whether there is another page.
	entries, err := s.store.ListEntries(ctx, r.GetAccountId(), before, size+1)
	if err != nil {
		return nil, err
	}
	response := &walletv1.ListEntriesResponse{}
	if len(entries) > int(size) {
		entries = entries[:size]
		response.NextPageToken = pageToken(entries[size-1].ID)
	}
	response.Entries = toProto(entries)
	return response, nil
}

var transactionTypes = map[ledger.Operation]walletv1.TransactionType{
	ledger.Deposit:    walletv1.TransactionType_TRANSACTION_TYPE_DEPOSIT,
	ledger.Withdrawal: walletv1.TransactionType_TRANSACTION_TYPE_WITHDRAWAL,
	ledger.Bet:        walletv1.TransactionType_TRANSACTION_TYPE_BET,
	ledger.Win:        walletv1.TransactionType_TRANSACTION_TYPE_WIN,
	ledger.Rollback:   walletv1.TransactionType_TRANSACTION_TYPE_ROLLBACK,
}

func toProto(entries []ledger.Entry) []*walletv1.Entry {
	result := make([]*walletv1.Entry, len(entries))
	for i, entry := range entries {
		result[i] = &walletv1.Entry{
			Id:            entry.ID,
			TransactionId: entry.TransactionID,
			AccountId:     entry.AccountID,
			Amount:        entry.Amount,
			Currency:      entry.Currency,
			CreateTime:    timestamppb.New(entry.CreatedAt),
		}
	}
	return result
}

// A page token is the id of the last entry on the page. It is encoded, so callers do not rely on it.
func pageToken(lastID int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(lastID, 10)))
}

func parsePageToken(token string) (int64, error) {
	if token == "" {
		return math.MaxInt64, nil
	}
	text, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return 0, &ledger.ValidationError{Field: "page_token", Problem: "is not valid"}
	}
	id, err := strconv.ParseInt(string(text), 10, 64)
	if err != nil || id <= 0 {
		return 0, &ledger.ValidationError{Field: "page_token", Problem: "is not valid"}
	}
	return id, nil
}
