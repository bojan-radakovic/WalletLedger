package api

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	walletv1 "github.com/bojan-radakovic/WalletLedger/gen/wallet/v1"
	"github.com/bojan-radakovic/WalletLedger/internal/store"
)

// Options are the time limits of the server. Zero values get a default.
type Options struct {
	// RequestTimeout ends a request that waits too long, for example for a lock. Default 5 seconds.
	RequestTimeout time.Duration
	// ShutdownTimeout is how long running requests may take to finish at the end. Default 10 seconds.
	ShutdownTimeout time.Duration
}

// Serve answers requests until the context ends. Then it lets the running ones finish.
func Serve(ctx context.Context, listener net.Listener, s *store.Store, log *slog.Logger, options Options) error {
	if options.RequestTimeout == 0 {
		options.RequestTimeout = 5 * time.Second
	}
	if options.ShutdownTimeout == 0 {
		options.ShutdownTimeout = 10 * time.Second
	}

	server := grpc.NewServer(grpc.UnaryInterceptor(handle(log, options.RequestTimeout)))
	walletv1.RegisterWalletServiceServer(server, &service{store: s})
	healthServer := health.NewServer()
	healthv1.RegisterHealthServer(server, healthServer)
	reflection.Register(server)

	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()

	select {
	case err := <-failed:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	log.Info("shutting down")
	healthServer.Shutdown()
	stopped := make(chan struct{})
	go func() {
		server.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(options.ShutdownTimeout):
		// Cancels the requests that still run. Their database transactions roll back.
		log.Warn("some requests did not finish in time")
		server.Stop()
		<-stopped
	}
	return nil
}

// handle runs every request with a time limit, logs it, and turns its error into a status.
func handle(log *slog.Logger, timeout time.Duration) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, request any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if _, ok := info.Server.(*service); !ok { // health checks
			return next(ctx, request)
		}

		started := time.Now()
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		response, err := next(ctx, request)

		attributes := []slog.Attr{
			slog.String("method", info.FullMethod),
			slog.Duration("duration", time.Since(started)),
		}
		if r, ok := request.(interface{ GetIdempotencyKey() string }); ok && r.GetIdempotencyKey() != "" {
			attributes = append(attributes, slog.String("idempotency_key", r.GetIdempotencyKey()))
		}
		if err == nil {
			if r, ok := response.(interface{ GetTransactionId() int64 }); ok && r.GetTransactionId() != 0 {
				attributes = append(attributes, slog.Int64("transaction_id", r.GetTransactionId()))
			}
			log.LogAttrs(ctx, slog.LevelInfo, "request", append(attributes, slog.String("code", codes.OK.String()))...)
			return response, nil
		}

		st := toStatus(err)
		level := slog.LevelInfo // the caller did something that is not allowed
		switch st.Code() {
		case codes.Internal:
			level = slog.LevelError
		case codes.Unavailable, codes.DeadlineExceeded:
			level = slog.LevelWarn
		}
		log.LogAttrs(ctx, level, "request",
			append(attributes, slog.String("code", st.Code().String()), slog.String("error", err.Error()))...)
		return nil, st.Err()
	}
}
