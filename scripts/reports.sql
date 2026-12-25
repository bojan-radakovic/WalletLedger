-- The money of the players per day, once from the ledger and once from the reports, which know only
-- the events. Shows the lines that differ. scripts/crash.sh runs it.
SELECT day, currency, type,
       l.transactions AS ledger_transactions, r.transactions AS reports_transactions,
       l.amount AS ledger_amount, r.amount AS reports_amount
FROM (SELECT (t.created_at AT TIME ZONE 'UTC')::date AS day, e.currency, t.type,
             count(*) AS transactions, sum(e.amount) AS amount
      FROM transactions t
      JOIN entries e ON e.transaction_id = t.id
      JOIN accounts a ON a.id = e.account_id AND a.owner_type = 'player'
      GROUP BY 1, 2, 3) l
FULL JOIN reports.daily_totals r USING (day, currency, type)
WHERE (l.transactions, l.amount) IS DISTINCT FROM (r.transactions, r.amount)
ORDER BY day, currency, type;
