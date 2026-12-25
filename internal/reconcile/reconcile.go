// Package reconcile proves that the balances and the entries of the ledger fit together.
package reconcile

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// maxExamples limits the report of a check that finds a lot.
const maxExamples = 20

// Result is the outcome of one check.
type Result struct {
	Name     string
	Problems int
	Examples []string // the first problems, in words
}

// Every query returns one line of text per problem. They only read, and do not use the queries of
// the service, so a mistake there cannot hide itself here.
var checks = []struct{ name, query string }{
	{"every balance is the sum of its entries", `
		SELECT format('account %s (%s %s, %s): the balance is %s, the entries sum to %s',
		              a.id, a.owner_type, a.owner_id, a.currency, a.balance, coalesce(e.total, 0))
		FROM accounts a
		LEFT JOIN (SELECT account_id, sum(amount) AS total FROM entries GROUP BY account_id) e ON e.account_id = a.id
		WHERE a.balance <> coalesce(e.total, 0)
		ORDER BY a.id`},
	{"every transaction sums to zero", `
		SELECT format('transaction %s (%s): %s entries that sum to %s', t.id, t.type, coalesce(e.entries, 0), coalesce(e.total, 0))
		FROM transactions t
		LEFT JOIN (SELECT transaction_id, count(*) AS entries, sum(amount) AS total
		           FROM entries GROUP BY transaction_id) e ON e.transaction_id = t.id
		WHERE coalesce(e.entries, 0) < 2 OR e.total <> 0
		ORDER BY t.id`},
	{"every currency sums to zero", `
		SELECT format('all entries in %s sum to %s', currency, sum(amount))
		FROM entries GROUP BY currency HAVING sum(amount) <> 0
		ORDER BY currency`},
	{"every entry has the currency of its account", `
		SELECT format('entry %s is in %s, account %s is in %s', e.id, e.currency, a.id, a.currency)
		FROM entries e JOIN accounts a ON a.id = e.account_id
		WHERE e.currency <> a.currency
		ORDER BY e.id`},
	{"every bet matches its transactions", `
		SELECT format('bet %s is %s, but was taken %s times and returned %s times',
		              external_ref, coalesce(b.status, 'missing'), coalesce(t.taken, 0), coalesce(t.returned, 0))
		FROM bets b
		FULL JOIN (SELECT external_ref,
		                  count(*) FILTER (WHERE type = 'BET') AS taken,
		                  count(*) FILTER (WHERE type = 'ROLLBACK') AS returned
		           FROM transactions WHERE type IN ('BET', 'ROLLBACK') GROUP BY external_ref) t USING (external_ref)
		WHERE CASE b.status
		          WHEN 'placed' THEN coalesce(t.taken, 0) <> 1 OR coalesce(t.returned, 0) <> 0
		          WHEN 'rolled_back' THEN coalesce(t.taken, 0) <> coalesce(t.returned, 0)
		          ELSE true
		      END
		ORDER BY external_ref`},
}

// Run makes every check on one snapshot, so requests that run at the same time cannot confuse it.
func Run(ctx context.Context, pool *pgxpool.Pool) ([]Result, error) {
	var results []Result
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	err := pgx.BeginTxFunc(ctx, pool, options, func(tx pgx.Tx) error {
		var err error
		results, err = Check(ctx, tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// Check makes every check inside a transaction of the caller.
func Check(ctx context.Context, tx pgx.Tx) ([]Result, error) {
	results := make([]Result, 0, len(checks))
	for _, check := range checks {
		result := Result{Name: check.name}
		rows, err := tx.Query(ctx, check.query)
		if err != nil {
			return nil, fmt.Errorf("check that %s: %w", check.name, err)
		}
		var problem string
		_, err = pgx.ForEachRow(rows, []any{&problem}, func() error {
			result.Problems++
			if len(result.Examples) < maxExamples {
				result.Examples = append(result.Examples, problem)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("check that %s: %w", check.name, err)
		}
		results = append(results, result)
	}
	return results, nil
}
