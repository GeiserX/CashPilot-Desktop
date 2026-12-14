package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func countTableRows(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestPurgeBudgetExceeded(t *testing.T) {
	s := openTestStore(t)
	ts := func(daysAgo int) string {
		return time.Now().UTC().AddDate(0, 0, -daysAgo).Format(time.RFC3339Nano)
	}
	for _, r := range []EarningsRecord{
		{Platform: "expired", AccountID: "acct-1", Balance: 1, Currency: "USD", CreatedAt: ts(600)},
		{Platform: "expired", AccountID: "acct-1", Balance: 2, Currency: "USD", CreatedAt: ts(500)},
	} {
		if _, err := s.SaveEarnings(r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(
		`INSERT INTO runtime_events(slug, event, detail, created_at) VALUES('expired', 'old', '', '2020-01-01 00:00:00')`,
	); err != nil {
		t.Fatal(err)
	}

	// Raise a prior retention warning via a refusal so we prove a deferred run
	// keeps that warning instead of clearing it.
	s.purgeAfterDeleteHook = func(ctx context.Context, conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `UPDATE earnings SET balance = balance + 1`)
		return err
	}
	if _, err := s.PurgeOldData(400); !errors.Is(err, ErrRetentionRefused) {
		t.Fatalf("setup refusal: got %v, want ErrRetentionRefused", err)
	}
	priorWarning := s.RetentionWarning()
	if priorWarning == "" {
		t.Fatal("expected RetentionWarning to be set after refusal")
	}

	// Now configure a short budget and block inside the transaction past it.
	entered := make(chan struct{})
	s.purgeBudget = 80 * time.Millisecond
	s.purgeAfterDeleteHook = func(ctx context.Context, _ *sql.Conn) error {
		close(entered)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
			return nil
		}
	}

	type purgeResult struct {
		n   int64
		err error
	}
	purgeCh := make(chan purgeResult, 1)
	go func() {
		n, err := s.PurgeOldData(400)
		purgeCh <- purgeResult{n, err}
	}()

	<-entered

	// Start a writer while the purge holds the lock; once the purge times out
	// and releases, this write must go through without error.
	writeCh := make(chan error, 1)
	go func() {
		_, err := s.SaveEarnings(EarningsRecord{
			Platform: "live", AccountID: "acct-2", Balance: 5, Currency: "USD",
		})
		writeCh <- err
	}()

	res := <-purgeCh
	if !errors.Is(res.err, ErrRetentionDeferred) {
		t.Fatalf("PurgeOldData err = %v, want ErrRetentionDeferred", res.err)
	}
	if res.n != 0 {
		t.Fatalf("PurgeOldData deleted = %d, want 0", res.n)
	}
	if got := s.RetentionWarning(); got != priorWarning {
		t.Fatalf("RetentionWarning after deferred purge = %q, want prior %q kept", got, priorWarning)
	}

	// Lock was released and the waiting write went through.
	select {
	case err := <-writeCh:
		if err != nil {
			t.Fatalf("waiting write failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting write did not complete after deferred purge released the lock")
	}

	// Nothing was deleted by the deferred purge: 2 expired rows + 1 newly written live row = 3,
	// and the old runtime_event is still present.
	if got := countTableRows(t, s, "earnings"); got != 3 {
		t.Fatalf("earnings count = %d, want 3 (2 expired untouched + 1 live)", got)
	}
	if got := countTableRows(t, s, "runtime_events"); got != 1 {
		t.Fatalf("runtime_events count = %d, want 1 (untouched)", got)
	}

	// A subsequent normal purge succeeds and clears the warning.
	s.purgeBudget = 0
	s.purgeAfterDeleteHook = nil
	n, err := s.PurgeOldData(400)
	if err != nil {
		t.Fatalf("recovery PurgeOldData: %v", err)
	}
	if n != 2 {
		t.Fatalf("recovery PurgeOldData deleted = %d, want 2 (1 expired earnings + 1 event)", n)
	}
	if got := s.RetentionWarning(); got != "" {
		t.Fatalf("RetentionWarning after successful purge = %q, want empty", got)
	}
}

func TestPurgeWriterWaitsInsteadOfFailing(t *testing.T) {
	s := openTestStore(t)
	ts := func(daysAgo int) string {
		return time.Now().UTC().AddDate(0, 0, -daysAgo).Format(time.RFC3339Nano)
	}
	for _, r := range []EarningsRecord{
		{Platform: "expired", AccountID: "acct-1", Balance: 1, Currency: "USD", CreatedAt: ts(600)},
		{Platform: "expired", AccountID: "acct-1", Balance: 2, Currency: "USD", CreatedAt: ts(500)},
	} {
		if _, err := s.SaveEarnings(r); err != nil {
			t.Fatal(err)
		}
	}

	// Open a second SQLite handle with a tiny busy_timeout so an ungated write
	// during BEGIN IMMEDIATE would hit SQLITE_BUSY and exhaust writeRetryBudget.
	peerDB, err := sql.Open("sqlite", filepath.Join(s.Dir(), "cashpilot-desktop.db")+"?_pragma=busy_timeout(15)")
	if err != nil {
		t.Fatal(err)
	}
	defer peerDB.Close()

	// Make writeRetryBudget much shorter than the purge hold so that without the
	// purge gate, retryBusy would fail with SQLITE_BUSY.
	s.writeRetryBudget = 40 * time.Millisecond

	entered := make(chan struct{})
	releasePurge := make(chan struct{})
	s.purgeAfterDeleteHook = func(_ context.Context, _ *sql.Conn) error {
		close(entered)
		<-releasePurge
		return nil
	}

	purgeDone := make(chan error, 1)
	go func() {
		_, err := s.PurgeOldData(400)
		purgeDone <- err
	}()

	<-entered

	// Two writers arrive while the purge holds the lock:
	// 1. A writer via retryBusy on peerDB (would immediately hit SQLITE_BUSY if ungated).
	// 2. A normal SaveEarnings write on s.
	peerErrCh := make(chan error, 1)
	go func() {
		peerErrCh <- s.retryBusy(func() error {
			_, err := peerDB.Exec(
				`INSERT INTO runtime_events(slug, event, detail, created_at) VALUES('peer', 'ok', '', datetime('now'))`,
			)
			return err
		})
	}()
	saveErrCh := make(chan error, 1)
	go func() {
		_, err := s.SaveEarnings(EarningsRecord{
			Platform: "live", AccountID: "acct-live", Balance: 9, Currency: "USD",
		})
		saveErrCh <- err
	}()

	// Hold the purge longer than writeRetryBudget (40ms).
	time.Sleep(150 * time.Millisecond)

	// Neither writer should have failed or bypassed the purge gate while held.
	select {
	case err := <-peerErrCh:
		t.Fatalf("peer writer returned before purge finished: %v", err)
	case err := <-saveErrCh:
		t.Fatalf("SaveEarnings returned before purge finished: %v", err)
	default:
	}

	close(releasePurge)

	if err := <-purgeDone; err != nil {
		t.Fatalf("PurgeOldData: %v", err)
	}
	if err := <-peerErrCh; err != nil {
		t.Fatalf("peer writer failed instead of waiting for purge: %v", err)
	}
	if err := <-saveErrCh; err != nil {
		t.Fatalf("SaveEarnings failed instead of waiting for purge: %v", err)
	}

	if got := countTableRows(t, s, "runtime_events"); got != 1 {
		t.Fatalf("runtime_events count = %d, want 1", got)
	}
	if got := countTableRows(t, s, "earnings"); got != 2 {
		t.Fatalf("earnings count = %d, want 2 (expired latest + live)", got)
	}
}

func TestPurgeInputEqualityRefusal(t *testing.T) {
	cases := []struct {
		name   string
		tamper string
	}{
		{
			name:   "kept_row_mutated",
			tamper: `UPDATE earnings SET balance = balance + 0.5 WHERE platform = 'active'`,
		},
		{
			name:   "kept_row_deleted",
			tamper: `DELETE FROM earnings WHERE platform = 'active' AND id = (SELECT MIN(id) FROM earnings WHERE platform = 'active')`,
		},
		{
			name:   "expired_latest_deleted",
			tamper: `DELETE FROM earnings WHERE platform = 'expired'`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			ts := func(daysAgo int) string {
				return time.Now().UTC().AddDate(0, 0, -daysAgo).Format(time.RFC3339Nano)
			}
			for _, r := range []EarningsRecord{
				{Platform: "active", AccountID: "a1", Balance: 10, Currency: "USD", CreatedAt: ts(500)},
				{Platform: "active", AccountID: "a1", Balance: 15, Currency: "USD", CreatedAt: ts(5)},
				{Platform: "expired", AccountID: "e1", Balance: 3, Currency: "USD", CreatedAt: ts(600)},
				{Platform: "expired", AccountID: "e1", Balance: 4, Currency: "USD", CreatedAt: ts(500)},
			} {
				if _, err := s.SaveEarnings(r); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.db.Exec(
				`INSERT INTO runtime_events(slug, event, detail, created_at) VALUES('active', 'old', '', '2020-01-01 00:00:00')`,
			); err != nil {
				t.Fatal(err)
			}

			s.purgeAfterDeleteHook = func(ctx context.Context, conn *sql.Conn) error {
				_, err := conn.ExecContext(ctx, tc.tamper)
				return err
			}

			n, err := s.PurgeOldData(400)
			if !errors.Is(err, ErrRetentionRefused) {
				t.Fatalf("PurgeOldData err = %v, want ErrRetentionRefused", err)
			}
			if n != 0 {
				t.Fatalf("PurgeOldData deleted = %d, want 0", n)
			}
			if s.RetentionWarning() == "" {
				t.Fatal("expected RetentionWarning to be raised on refusal")
			}

			// Full rollback: all 4 earnings rows and the old event survive untouched.
			if got := countTableRows(t, s, "earnings"); got != 4 {
				t.Fatalf("earnings count after refusal = %d, want 4", got)
			}
			if got := countTableRows(t, s, "runtime_events"); got != 1 {
				t.Fatalf("runtime_events count after refusal = %d, want 1", got)
			}
			var activeOldBal float64
			if err := s.db.QueryRow(`SELECT balance FROM earnings WHERE platform = 'active' ORDER BY id ASC LIMIT 1`).Scan(&activeOldBal); err != nil {
				t.Fatal(err)
			}
			if activeOldBal != 10 {
				t.Fatalf("active old balance = %v, want 10 (rolled back)", activeOldBal)
			}
		})
	}
}

func TestPurgeLeavesAccountRegistryUntouched(t *testing.T) {
	s := openTestStore(t)
	ts := func(daysAgo int) string {
		return time.Now().UTC().AddDate(0, 0, -daysAgo).Format(time.RFC3339Nano)
	}

	// Register accounts for both an active platform and an expired platform.
	exp1, _, err := s.SaveEarningsIfCredentialsMatch(
		EarningsRecord{Platform: "expired", Balance: 1, Currency: "USD", CreatedAt: ts(600)},
		"exp@example.test", nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SaveEarningsIfCredentialsMatch(
		EarningsRecord{Platform: "expired", Balance: 2, Currency: "USD", CreatedAt: ts(500)},
		"exp@example.test", nil,
	); err != nil {
		t.Fatal(err)
	}
	act1, _, err := s.SaveEarningsIfCredentialsMatch(
		EarningsRecord{Platform: "active", Balance: 5, Currency: "USD", CreatedAt: ts(500)},
		"act@example.test", nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SaveEarningsIfCredentialsMatch(
		EarningsRecord{Platform: "active", Balance: 8, Currency: "USD", CreatedAt: ts(5)},
		"act@example.test", nil,
	); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCredentials("expired", map[string]string{"email": "exp@example.test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO earnings_imports(target, client, through_id) VALUES('srv', 'cli', 42)`); err != nil {
		t.Fatal(err)
	}

	n, err := s.PurgeOldData(400)
	if err != nil {
		t.Fatalf("PurgeOldData: %v", err)
	}
	if n != 1 {
		t.Fatalf("PurgeOldData deleted = %d, want 1 (expired older row only)", n)
	}

	if got := countTableRows(t, s, "earnings_accounts"); got != 2 {
		t.Fatalf("earnings_accounts count = %d, want 2", got)
	}
	if got := countTableRows(t, s, "earnings_currency_cutoffs"); got != 1 {
		t.Fatalf("earnings_currency_cutoffs count = %d, want 1", got)
	}
	if got := countTableRows(t, s, "earnings_imports"); got != 1 {
		t.Fatalf("earnings_imports count = %d, want 1", got)
	}

	// Late writes still resolve to the same account IDs.
	expLate, _, err := s.SaveEarningsIfCredentialsMatch(
		EarningsRecord{Platform: "expired", Balance: 2.5, Currency: "USD"},
		"exp@example.test", nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if expLate.AccountID != exp1.AccountID {
		t.Fatalf("expired late write account = %s, want %s", expLate.AccountID, exp1.AccountID)
	}
	actLate, _, err := s.SaveEarningsIfCredentialsMatch(
		EarningsRecord{Platform: "active", Balance: 9, Currency: "USD"},
		"act@example.test", nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if actLate.AccountID != act1.AccountID {
		t.Fatalf("active late write account = %s, want %s", actLate.AccountID, act1.AccountID)
	}
}
