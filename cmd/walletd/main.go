// Command walletd serves the wallet over gRPC.
//
//	walletd          runs the server
//	walletd health   asks a running server whether it is ready, for Docker
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/bojan-radakovic/WalletLedger/internal/api"
	"github.com/bojan-radakovic/WalletLedger/internal/store"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Without a login on the API, it listens only on this computer unless told otherwise.
	address := os.Getenv("LISTEN_ADDRESS")
	if address == "" {
		address = "127.0.0.1:50051"
	}

	run := serve
	if len(os.Args) == 2 && os.Args[1] == "health" {
		run = checkHealth
	} else if len(os.Args) > 1 {
		log.Error("usage: walletd [health]")
		os.Exit(2)
	}
	if err := run(ctx, log, address); err != nil {
		log.Error("walletd failed", "error", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context, log *slog.Logger, address string) error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return fmt.Errorf("configure database: %w", err)
	}
	defer pool.Close()
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		return fmt.Errorf("connect to database: %w", err)
	}

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	log.Info("listening", "address", listener.Addr().String())
	return api.Serve(ctx, listener, store.New(pool), log, api.Options{})
}

func checkHealth(ctx context.Context, _ *slog.Logger, address string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()

	response, err := healthv1.NewHealthClient(conn).Check(ctx, &healthv1.HealthCheckRequest{})
	if err != nil {
		return err
	}
	if response.GetStatus() != healthv1.HealthCheckResponse_SERVING {
		return fmt.Errorf("server is %s", response.GetStatus())
	}
	return nil
}
