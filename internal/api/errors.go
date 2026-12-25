package api

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
)

const errorDomain = "wallet.v1"

// Callers decide by the reason, so these values must not change.
var reasons = []struct {
	err    error
	reason string
}{
	{ledger.ErrInsufficientFunds, "INSUFFICIENT_FUNDS"},
	{ledger.ErrIdempotencyConflict, "IDEMPOTENCY_CONFLICT"},
	{ledger.ErrBetAlreadyRolledBack, "BET_ALREADY_ROLLED_BACK"},
	{ledger.ErrDuplicateBet, "DUPLICATE_BET"},
	{ledger.ErrBetNotFound, "BET_NOT_FOUND"},
	{ledger.ErrRollbackMismatch, "ROLLBACK_MISMATCH"},
}

// toStatus turns an error into what the caller may see. Nothing about the database gets out.
func toStatus(err error) *status.Status {
	for _, r := range reasons {
		if errors.Is(err, r.err) {
			st := status.New(codes.FailedPrecondition, r.err.Error())
			detailed, detailErr := st.WithDetails(&errdetails.ErrorInfo{Reason: r.reason, Domain: errorDomain})
			if detailErr != nil {
				return st
			}
			return detailed
		}
	}

	var invalid *ledger.ValidationError
	switch {
	case errors.As(err, &invalid):
		return status.New(codes.InvalidArgument, invalid.Error())
	case errors.Is(err, ledger.ErrAccountNotFound):
		return status.New(codes.NotFound, ledger.ErrAccountNotFound.Error())
	case errors.Is(err, ledger.ErrTransactionNotFound):
		return status.New(codes.NotFound, ledger.ErrTransactionNotFound.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return status.New(codes.DeadlineExceeded, "out of time, send the request again with the same key")
	case errors.Is(err, context.Canceled):
		return status.New(codes.Canceled, "request was canceled")
	case isUnavailable(err):
		return status.New(codes.Unavailable, "database is not available, send the request again with the same key")
	}
	return status.New(codes.Internal, "internal error")
}

// isUnavailable says whether the database could not be reached or closed the connection.
func isUnavailable(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// Connection errors, too many connections, and a server that shuts down or starts.
		return strings.HasPrefix(pgErr.Code, "08") || pgErr.Code == "53300" || strings.HasPrefix(pgErr.Code, "57P")
	}
	var connectErr *pgconn.ConnectError
	var netErr net.Error
	return errors.As(err, &connectErr) || errors.As(err, &netErr) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed)
}
