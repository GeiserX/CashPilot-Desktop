package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	mrand "math/rand/v2"
	"slices"
	"time"
)

// PurgeBudget bounds how long PurgeOldData may hold the database lock before
// rolling back and deferring to the next cycle.
const PurgeBudget = 60 * time.Second

// ErrRetentionRefused is returned when the in-transaction input-equality proof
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

func (s *Store) waitPurge() {
	for {
		s.purgeMu.Lock()
		ch := s.purgeDone
		s.purgeMu.Unlock()
		if ch == nil {
			return
		}
		<-ch
	}
}

func (s *Store) isPurgeHeld() bool {
	s.purgeMu.Lock()
	held := s.purgeDone != nil
	s.purgeMu.Unlock()
	return held
}

// PurgeOldData deletes expired earnings and runtime_events rows in one
// transaction. Platform is the retention unit: any platform with at least one
// earnings row inside the window keeps all of its earnings rows; a platform
// silent for the whole window expires while keeping its latest row per
// (platform, account_id) for Desktop's breakdown and account references.
// Account registry tables (earnings_accounts, etc.) are never touched.
//
// Before committing, PurgeOldData proves by input equality that every kept
// platform's rows are bit-identical and every expired platform kept exactly its
// latest row per account. On proof failure or budget overrun it rolls back and
// deletes nothing. Commit runs outside the budget. A retentionDays <= 0 is a
// no-op.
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

type earningsRow struct {
	id              int64
	platform        string
	balanceBits     uint64
	currency        string
	errText         string
	errorKind       string
	poolAddressHash string
	accountID       string
	fxRateValid     bool
	fxRateBits      uint64
	createdAt       string
}

func (s *Store) purgeInTx(ctx context.Context, conn *sql.Conn, retentionDays int) (int64, error) {
	// created_at is stored as RFC3339Nano (see SaveEarnings); format the cutoff
	// the same way so the comparison matches SQLite's BINARY text order.
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays).Format(time.RFC3339Nano)

	before, err := snapshotEarnings(ctx, conn)
	if err != nil {
		return 0, err
	}
	keptPlatforms := make(map[string]bool)
	type accountKey struct{ platform, accountID string }
	latestByAccount := make(map[accountKey]int64)
	for _, r := range before {
		if r.createdAt >= cutoff {
			keptPlatforms[r.platform] = true
		}
		latestByAccount[accountKey{r.platform, r.accountID}] = r.id
	}
	expected := make([]earningsRow, 0, len(before))
	for _, r := range before {
		if keptPlatforms[r.platform] || r.id == latestByAccount[accountKey{r.platform, r.accountID}] {
			expected = append(expected, r)
		}
	}

	earningsRes, err := conn.ExecContext(ctx, `
		DELETE FROM earnings
		WHERE platform NOT IN (SELECT DISTINCT platform FROM earnings WHERE created_at >= ?)
		  AND id NOT IN (SELECT MAX(id) FROM earnings GROUP BY platform, account_id)
	`, cutoff)
	if err != nil {
		return 0, err
	}
	deleted, _ := earningsRes.RowsAffected()

	if s.purgeAfterDeleteHook != nil {
		if err := s.purgeAfterDeleteHook(ctx, conn); err != nil {
			return 0, err
		}
	}

	after, err := snapshotEarnings(ctx, conn)
	if err != nil {
		return 0, err
	}
	if !slices.Equal(after, expected) {
		return 0, fmt.Errorf("%w: earnings rows after purge do not match expected kept set (before=%d expected=%d after=%d); nothing was deleted",
			ErrRetentionRefused, len(before), len(expected), len(after))
	}

	// runtime_events.created_at is written as datetime('now') ("YYYY-MM-DD HH:MM:SS", UTC).
	eventsRes, err := conn.ExecContext(ctx,
		`DELETE FROM runtime_events WHERE created_at < datetime('now', ?)`,
		fmt.Sprintf("-%d days", retentionDays),
	)
	if err != nil {
		return 0, err
	}
	events, _ := eventsRes.RowsAffected()
	return deleted + events, nil
}

func snapshotEarnings(ctx context.Context, conn *sql.Conn) ([]earningsRow, error) {
	rows, err := conn.QueryContext(ctx, `
		SELECT id, platform, balance, currency, error, error_kind, pool_address_hash, account_id, fx_rate_usd, created_at
		FROM earnings
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []earningsRow
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var r earningsRow
		var balance float64
		var fx sql.NullFloat64
		if err := rows.Scan(&r.id, &r.platform, &balance, &r.currency, &r.errText, &r.errorKind, &r.poolAddressHash, &r.accountID, &fx, &r.createdAt); err != nil {
			return nil, err
		}
		r.balanceBits = math.Float64bits(balance)
		if fx.Valid {
			r.fxRateValid = true
			r.fxRateBits = math.Float64bits(fx.Float64)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
