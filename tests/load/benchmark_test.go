package load

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

// BenchmarkBet measures bets of many players, once as the service works and once without the update
// of the house account, which all players share. The difference is what the shared row costs.
func BenchmarkBet(b *testing.B) {
	players := make([]int64, 1000)
	for i := range players {
		players[i] = newAccount(b, 1_000_000_000_00).ID
	}

	for _, clients := range []int{1, 8, 32, 64} {
		for _, house := range []bool{true, false} {
			b.Run(fmt.Sprintf("clients=%d/house=%t", clients, house), func(b *testing.B) {
				if house {
					showHouse(b)
				} else {
					hideHouse(b)
				}
				startFresh(b)
				var next atomic.Int64
				var wg sync.WaitGroup
				b.ResetTimer()
				for range clients {
					wg.Go(func() {
						for {
							i := next.Add(1)
							if i > int64(b.N) {
								return
							}
							if _, err := wallets.Execute(b.Context(), newBet(players[i%int64(len(players))], 1)); err != nil {
								b.Error(err)
								return
							}
						}
					})
				}
				wg.Wait()
				b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "tx/s")
			})
		}
	}
}

// startFresh removes what the previous measurement left behind: thousands of old versions of the
// house row slow down everything that reads it, until PostgreSQL cleans up.
func startFresh(b *testing.B) {
	b.Helper()
	if _, err := db.Owner.Exec(b.Context(), `VACUUM ANALYZE accounts, bets, requests, transactions, entries, outbox`); err != nil {
		b.Fatal(err)
	}
	db.App.Reset() // new connections, with new query plans
}

func showHouse(b *testing.B) {
	b.Helper()
	if _, err := db.Owner.Exec(b.Context(), `ALTER TABLE accounts DISABLE ROW LEVEL SECURITY`); err != nil {
		b.Fatal(err)
	}
}

// hideHouse makes the service skip the update of the system accounts without a change of its code:
// its UPDATE does not find them any more, so it does not wait for them. The books are wrong after it.
func hideHouse(b *testing.B) {
	execute := func(sql string) {
		b.Helper()
		if _, err := db.Owner.Exec(b.Context(), sql); err != nil {
			b.Fatal(err)
		}
	}
	execute(`DROP POLICY IF EXISTS read_all ON accounts`)
	execute(`DROP POLICY IF EXISTS insert_all ON accounts`)
	execute(`DROP POLICY IF EXISTS update_players ON accounts`)
	execute(`CREATE POLICY read_all ON accounts FOR SELECT USING (true)`)
	execute(`CREATE POLICY insert_all ON accounts FOR INSERT WITH CHECK (true)`)
	execute(`CREATE POLICY update_players ON accounts FOR UPDATE USING (owner_type = 'player')`)
	execute(`ALTER TABLE accounts ENABLE ROW LEVEL SECURITY`)

	house := func() (balance int64) {
		if err := db.App.QueryRow(b.Context(),
			`SELECT balance FROM accounts WHERE owner_id = 'house' AND currency = 'EUR'`).Scan(&balance); err != nil {
			b.Fatal(err)
		}
		return balance
	}
	before := house()
	if _, err := wallets.Execute(b.Context(), newBet(newAccount(b, 1).ID, 1)); err != nil {
		b.Fatal(err)
	}
	if house() != before {
		b.Fatal("the house account is still updated")
	}
}
