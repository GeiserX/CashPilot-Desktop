package store

import "fmt"

// PendingAccountBalances snapshots the upper bound before assembling the batch.
// A concurrent collector's later write remains eligible for the next heartbeat.
func (s *Store) PendingAccountBalances(target, client string, days int) ([]DailyBalance, int64, error) {
	var after, through int64
	err := s.db.QueryRow(`
		SELECT COALESCE((SELECT through_id FROM earnings_imports WHERE target = ? AND client = ?), 0),
		       COALESCE(MAX(id), 0) FROM earnings
	`, target, client).Scan(&after, &through)
	if err != nil || after >= through {
		return nil, 0, err
	}
	rows, err := s.db.Query(`
		SELECT platform, currency, date(created_at) AS day, balance, pool_address_hash, fx_rate_usd, account_id
		FROM earnings WHERE id IN (
			SELECT MAX(id) FROM earnings
			WHERE id > ? AND id <= ? AND account_id <> '' AND error = '' AND date(created_at) >= date('now', ?)
			GROUP BY platform, account_id, date(created_at)
		) ORDER BY day, platform, id
	`, after, through, fmt.Sprintf("-%d days", days))
	if err != nil {
		return nil, 0, err
	}
	balances, err := scanBalances(rows, true)
	return balances, through, err
}

// ConfirmAccountBalances advances only the acknowledged worker's checkpoint.
func (s *Store) ConfirmAccountBalances(target, client string, through int64) error {
	_, err := s.execWrite(`
		INSERT INTO earnings_imports(target, client, through_id) VALUES(?, ?, ?)
		ON CONFLICT(target, client) DO UPDATE SET through_id = MAX(through_id, excluded.through_id)
	`, target, client, through)
	return err
}
