package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"slices"
	"time"
)

// PurgeBudget bounds how long PurgeOldData may hold the write lock before
// rolling back and deferring to the next cycle. Kept below writeRetryBudget
// (30s) so another process sharing the database (window vs daemon), which
// cannot see this process's in-memory purge gate, can wait out a purge via
// retryBusy without failing on SQLITE_BUSY.
const PurgeBudget = 20 * time.Second

// ErrRetentionRefused is returned when the in-transaction deleted-ID proof
// fails. Nothing is deleted and the retention warning stays raised until a
// later purge commits.
var ErrRetentionRefused = errors.New("retention refused")

// ErrRetentionDeferred is returned when PurgeOldData exceeds PurgeBudget.
// Nothing is deleted and any earlier retention warning is preserved.
var ErrRetentionDeferred = errors.New("retention deferred")

// RetentionWarning returns the last retention refusal message, or "" when no
// warning is active.
func (s *Store) RetentionWarning() string {
	s.purgeMu.Lock()
	defer s.purgeMu.Unlock()
	return s.retentionWarning
}

func (s *Store) setRetentionWarning(msg string) {
	s.purgeMu.Lock()
	s.retentionWarning = msg
	s.purgeMu.Unlock()
}

func (s *Store) holdForPurge() func() {
	s.purgeRunMu.Lock()
	ch := make(chan struct{})
	s.purgeMu.Lock()
	s.purgeDone = ch
	s.purgeMu.Unlock()
	return func() {
		s.purgeMu.Lock()
		s.purgeDone = nil
		close(ch)
		s.purgeMu.Unlock()
		s.purgeRunMu.Unlock()
	}
}

// waitPurge blocks until any active retention purge releases its hold, and
// reports whether it had to wait.
func (s *Store) waitPurge() bool {
	waited := false
	for {
		s.purgeMu.Lock()
		ch := s.purgeDone
		s.purgeMu.Unlock()
		if ch == nil {
			return waited
		}
		waited = true
		<-ch
	}
}

// PurgeOldData deletes expired earnings and runtime_events rows in one
// transaction. Platform is the retention unit: any platform with at least one
// earnings row inside the window keeps all of its earnings rows; a silent
// platform expires while keeping its latest row per (platform, account_id).
// Account registry tables are never touched.
//
// Before committing, PurgeOldData proves that the exact set of deleted earnings
// IDs (via DELETE ... RETURNING id) equals the expected expired non-latest IDs.
// On mismatch or budget overrun it rolls back and deletes nothing. Commit runs
// outside the budget. A retentionDays <= 0 is a no-op.
func (s *Store) PurgeOldData(retentionDays int) (int64, error) {
	if retentionDays <= 0 {
		return 0, nil
	}
	release := s.holdForPurge()
	defer release()

	budget := s.purgeBudget
	if budget <= 0 {
		budget = PurgeBudget
	}
	budgetCtx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()

	deferredErr := func() error {
		return fmt.Errorf("%w: data retention ran past its %s budget; nothing was deleted", ErrRetentionDeferred, budget)
	}

	conn, err := s.db.Conn(budgetCtx)
	if err != nil {
		if budgetCtx.Err() != nil {
			return 0, deferredErr()
		}
		return 0, err
	}
	defer conn.Close()

	if err := beginImmediate(budgetCtx, conn); err != nil {
		if budgetCtx.Err() != nil {
			return 0, deferredErr()
		}
		return 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	deleted, err := s.purgeInTx(budgetCtx, conn, retentionDays)
	if err != nil {
		if errors.Is(err, ErrRetentionRefused) {
			s.setRetentionWarning(err.Error())
			return 0, err
		}
		if budgetCtx.Err() != nil {
			return 0, deferredErr()
		}
		return 0, err
	}
	if budgetCtx.Err() != nil {
		return 0, deferredErr()
	}

	// Commit stays outside the budget so a timeout during commit cannot report
	// ErrRetentionDeferred for a purge that already deleted rows.
	cancel()
	if _, err := conn.ExecContext(context.Background(), "COMMIT"); err != nil {
		return 0, err
	}
	committed = true
	s.setRetentionWarning("")
	return deleted, nil
}

func beginImmediate(ctx context.Context, conn *sql.Conn) error {
	for {
		_, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE")
		if err == nil || !isBusy(err) || ctx.Err() != nil {
			return err
		}
		t := time.NewTimer(time.Duration(mrand.Int64N(int64(writeRetryPause))))
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

type earningsKey struct {
	id        int64
	platform  string
	accountID string
}

func (s *Store) purgeInTx(ctx context.Context, conn *sql.Conn, retentionDays int) (int64, error) {
	now := time.Now().UTC()
	if s.purgeNow != nil {
		now = s.purgeNow().UTC()
	}
	cutoff := now.AddDate(0, 0, -retentionDays).Format(time.RFC3339Nano)

	// Snapshot only rows belonging to platforms silent for the whole window so
	// the common hourly purge (all platforms active) loads zero rows.
	keys, err := snapshotExpiredEarningsKeys(ctx, conn, cutoff)
	if err != nil {
		return 0, err
	}
	type accountKey struct{ platform, accountID string }
	latestByAccount := make(map[accountKey]int64)
	for _, r := range keys {
		latestByAccount[accountKey{r.platform, r.accountID}] = r.id
	}
	var expectedDelete []int64
	for _, r := range keys {
		if r.id != latestByAccount[accountKey{r.platform, r.accountID}] {
			expectedDelete = append(expectedDelete, r.id)
		}
	}

	deletedIDs, err := deleteExpiredEarnings(ctx, conn, cutoff)
	if err != nil {
		return 0, err
	}
	if s.purgeAfterDeleteHook != nil {
		if err := s.purgeAfterDeleteHook(ctx, conn, &deletedIDs); err != nil {
			return 0, err
		}
	}
	slices.Sort(deletedIDs)
	if !slices.Equal(deletedIDs, expectedDelete) {
		return 0, fmt.Errorf("%w: deleted earnings IDs do not match expected expired set (expected=%d deleted=%d); nothing was deleted",
			ErrRetentionRefused, len(expectedDelete), len(deletedIDs))
	}

	// runtime_events.created_at is written as datetime('now') ("YYYY-MM-DD HH:MM:SS", UTC).
	eventsRes, err := conn.ExecContext(ctx,
		`DELETE FROM runtime_events WHERE strftime('%Y-%m-%dT%H:%M:%f', created_at) < strftime('%Y-%m-%dT%H:%M:%f', datetime('now', ?))`,
		fmt.Sprintf("-%d days", retentionDays),
	)
	if err != nil {
		return 0, err
	}
	events, _ := eventsRes.RowsAffected()
	return int64(len(deletedIDs)) + events, nil
}

func snapshotExpiredEarningsKeys(ctx context.Context, conn *sql.Conn, cutoff string) ([]earningsKey, error) {
	rows, err := conn.QueryContext(ctx, `
		SELECT id, platform, account_id
		FROM earnings
		WHERE platform NOT IN (
			SELECT DISTINCT platform FROM earnings
			WHERE strftime('%Y-%m-%dT%H:%M:%f', created_at) >= strftime('%Y-%m-%dT%H:%M:%f', ?)
		)
		ORDER BY id ASC
	`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []earningsKey
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var r earningsKey
		if err := rows.Scan(&r.id, &r.platform, &r.accountID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func deleteExpiredEarnings(ctx context.Context, conn *sql.Conn, cutoff string) ([]int64, error) {
	rows, err := conn.QueryContext(ctx, `
		DELETE FROM earnings
		WHERE platform NOT IN (
			SELECT DISTINCT platform FROM earnings
			WHERE strftime('%Y-%m-%dT%H:%M:%f', created_at) >= strftime('%Y-%m-%dT%H:%M:%f', ?)
		)
		  AND id NOT IN (SELECT MAX(id) FROM earnings GROUP BY platform, account_id)
		RETURNING id
	`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
