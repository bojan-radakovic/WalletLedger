// Command load plays many players against a running walletd, and proves that no money is lost or
// doubled while the server or its database goes down.
//
// Every player keeps its own books. When an answer does not come, the player sends the same request
// with the same key again until it gets one. Every answer, and every balance at the end, must be
// exactly what the player expects.
//
// It exits with 0 when everything was right, 1 when a balance was wrong, and 2 when it could not run.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	walletv1 "github.com/bojan-radakovic/WalletLedger/gen/wallet/v1"
)

// giveUpAfter is how long a player waits for a server that does not come back.
const giveUpAfter = time.Minute

type counters struct {
	answered atomic.Int64 // requests with an answer, also when the answer is no
	refused  atomic.Int64
	resent   atomic.Int64 // requests sent again because no answer came
	waiting  atomic.Int64 // requests that wait for the server right now
}

// errWrong is an answer that does not fit the books of the player.
var errWrong = errors.New("wrong")

func main() {
	address := flag.String("address", "127.0.0.1:50051", "address of walletd")
	players := flag.Int("players", 32, "how many players play at the same time")
	duration := flag.Duration("duration", 15*time.Second, "how long they play")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *address, *players, *duration); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if errors.Is(err, errWrong) {
			os.Exit(1)
		}
		os.Exit(2)
	}
}

func run(ctx context.Context, address string, count int, duration time.Duration) error {
	// Without this, gRPC waits longer and longer before it connects again, up to two minutes.
	quick := backoff.DefaultConfig
	quick.MaxDelay = time.Second
	conn, err := grpc.NewClient(address,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithConnectParams(grpc.ConnectParams{Backoff: quick, MinConnectTimeout: time.Second}))
	if err != nil {
		return err
	}
	defer conn.Close()

	var c counters
	client := walletv1.NewWalletServiceClient(conn)
	runID := time.Now().UnixNano()
	end := time.Now().Add(duration)

	errs := make([]error, count)
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			p := &player{client: client, counters: &c, name: fmt.Sprintf("load-%d-%d", runID, i)}
			errs[i] = p.play(ctx, end)
		})
	}

	finished := make(chan struct{})
	go func() {
		wg.Wait()
		close(finished)
	}()
	report(finished, &c)

	fmt.Printf("\n%d players, %d requests, %d refused, %d sent again\n",
		count, c.answered.Load(), c.refused.Load(), c.resent.Load())
	if err := errors.Join(errs...); err != nil {
		return err
	}
	fmt.Println("every answer and every balance is right")
	return nil
}

// report prints a line per second until the players have finished.
func report(finished <-chan struct{}, c *counters) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var last int64
	for {
		select {
		case <-finished:
			return
		case now := <-ticker.C:
			answered := c.answered.Load()
			line := fmt.Sprintf("%s  %5d requests/s", now.Format(time.TimeOnly), answered-last)
			if waiting := c.waiting.Load(); waiting > 0 {
				line += fmt.Sprintf("   no answer, %d requests wait to be sent again", waiting)
			}
			fmt.Println(line)
			last = answered
		}
	}
}

// player sends one request after the other, so it always knows its exact balance.
type player struct {
	client   walletv1.WalletServiceClient
	counters *counters
	name     string
	account  int64
	balance  int64
	requests int
}

func (p *player) play(ctx context.Context, end time.Time) error {
	err := p.send(ctx, func(ctx context.Context) error {
		response, err := p.client.CreateAccount(ctx, &walletv1.CreateAccountRequest{PlayerId: p.name, Currency: "EUR"})
		p.account = response.GetAccount().GetId()
		return err
	})
	if err != nil {
		return fmt.Errorf("%s: create account: %w", p.name, err)
	}

	for time.Now().Before(end) && ctx.Err() == nil {
		if err := p.playRound(ctx); err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
	}

	var stored int64
	err = p.send(ctx, func(ctx context.Context) error {
		response, err := p.client.GetBalance(ctx, &walletv1.GetBalanceRequest{AccountId: p.account})
		stored = response.GetBalance()
		return err
	})
	if err != nil {
		return fmt.Errorf("%s: read balance: %w", p.name, err)
	}
	if err := p.check("final balance", stored, p.balance); err != nil {
		return fmt.Errorf("%s: %w", p.name, err)
	}
	return nil
}

func (p *player) playRound(ctx context.Context) error {
	amount := 1 + rand.Int64N(20_00)
	bet := &walletv1.BetRequest{
		IdempotencyKey: p.key(), AccountId: p.account, Amount: amount, Currency: "EUR",
		ExternalRef: p.key(), RoundId: p.key(),
	}
	rollback := &walletv1.RollbackRequest{
		IdempotencyKey: p.key(), AccountId: p.account, Amount: amount, Currency: "EUR",
		ExternalRef: bet.GetExternalRef(), RoundId: bet.GetRoundId(),
	}

	if p.balance < amount {
		if err := p.deposit(ctx, 50_00); err != nil {
			return err
		}
	}
	switch rand.IntN(5) {
	case 0: // the bet is lost
		return p.bet(ctx, bet)
	case 1: // the bet wins
		if err := p.bet(ctx, bet); err != nil {
			return err
		}
		return p.win(ctx, bet.GetRoundId(), 1+rand.Int64N(30_00))
	case 2: // the bet is rolled back
		if err := p.bet(ctx, bet); err != nil {
			return err
		}
		return p.rollback(ctx, rollback, amount)
	case 3: // the rollback comes first
		if err := p.rollback(ctx, rollback, 0); err != nil {
			return err
		}
		return p.expectRefused(ctx, "late bet", func(ctx context.Context) error {
			_, err := p.client.Bet(ctx, bet)
			return err
		})
	default: // both at the same moment: whichever is first, the player has the same money after it
		return p.race(ctx, bet, rollback)
	}
}

func (p *player) deposit(ctx context.Context, amount int64) error {
	r := &walletv1.DepositRequest{IdempotencyKey: p.key(), AccountId: p.account, Amount: amount, Currency: "EUR"}
	return p.move(ctx, "deposit", amount, func(ctx context.Context) (int64, error) {
		response, err := p.client.Deposit(ctx, r)
		return response.GetBalance(), err
	})
}

func (p *player) bet(ctx context.Context, r *walletv1.BetRequest) error {
	return p.move(ctx, "bet", -r.GetAmount(), func(ctx context.Context) (int64, error) {
		response, err := p.client.Bet(ctx, r)
		return response.GetBalance(), err
	})
}

func (p *player) win(ctx context.Context, round string, amount int64) error {
	r := &walletv1.WinRequest{IdempotencyKey: p.key(), AccountId: p.account, Amount: amount, Currency: "EUR", RoundId: round}
	return p.move(ctx, "win", amount, func(ctx context.Context) (int64, error) {
		response, err := p.client.Win(ctx, r)
		return response.GetBalance(), err
	})
}

func (p *player) rollback(ctx context.Context, r *walletv1.RollbackRequest, returned int64) error {
	return p.move(ctx, "rollback", returned, func(ctx context.Context) (int64, error) {
		response, err := p.client.Rollback(ctx, r)
		return response.GetBalance(), err
	})
}

func (p *player) race(ctx context.Context, bet *walletv1.BetRequest, rollback *walletv1.RollbackRequest) error {
	var betErr, rollbackErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		betErr = p.send(ctx, func(ctx context.Context) error {
			_, err := p.client.Bet(ctx, bet)
			return err
		})
	})
	wg.Go(func() {
		rollbackErr = p.send(ctx, func(ctx context.Context) error {
			_, err := p.client.Rollback(ctx, rollback)
			return err
		})
	})
	wg.Wait()
	if betErr != nil && status.Code(betErr) != codes.FailedPrecondition {
		return fmt.Errorf("bet in a race: %w", betErr)
	}
	if rollbackErr != nil {
		return fmt.Errorf("rollback in a race: %w", rollbackErr)
	}
	return nil // the next answer shows whether the balance is still right
}

// move sends a request that changes the balance, and compares the answer with the player's books.
func (p *player) move(ctx context.Context, what string, change int64, request func(context.Context) (int64, error)) error {
	var got int64
	err := p.send(ctx, func(ctx context.Context) error {
		var err error
		got, err = request(ctx)
		return err
	})
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	p.balance += change
	return p.check("balance after "+what, got, p.balance)
}

func (p *player) expectRefused(ctx context.Context, what string, request func(context.Context) error) error {
	err := p.send(ctx, request)
	if err == nil {
		return fmt.Errorf("%s was accepted: %w", what, errWrong)
	}
	if status.Code(err) != codes.FailedPrecondition {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

func (p *player) check(what string, got, want int64) error {
	if got != want {
		return fmt.Errorf("%s is %d, want %d: %w", what, got, want, errWrong)
	}
	return nil
}

// send repeats a request until there is an answer. The request keeps its key, so it is safe even
// when an earlier try worked and only its answer was lost.
func (p *player) send(ctx context.Context, request func(context.Context) error) error {
	giveUp := time.Now().Add(giveUpAfter)
	isWaiting := false
	defer func() {
		if isWaiting {
			p.counters.waiting.Add(-1)
		}
	}()
	for {
		// Longer than the limit of the server, so its answer normally comes first.
		tryCtx, cancel := context.WithTimeout(ctx, 7*time.Second)
		err := request(tryCtx)
		cancel()

		switch status.Code(err) {
		case codes.Unavailable, codes.DeadlineExceeded:
		case codes.FailedPrecondition:
			p.counters.refused.Add(1)
			p.counters.answered.Add(1)
			return err
		default:
			p.counters.answered.Add(1)
			return err
		}

		if ctx.Err() != nil || time.Now().After(giveUp) {
			return fmt.Errorf("no answer: %w", err)
		}
		if !isWaiting {
			isWaiting = true
			p.counters.waiting.Add(1)
		}
		p.counters.resent.Add(1)
		time.Sleep(100*time.Millisecond + rand.N(200*time.Millisecond))
	}
}

func (p *player) key() string {
	p.requests++
	return fmt.Sprintf("%s-%d", p.name, p.requests)
}
