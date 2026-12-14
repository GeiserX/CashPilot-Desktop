package store

import (
	"context"
	"database/sql"
	"errors"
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

func TestPurgeDoesNotBlockReads(t *testing.T) {
	s := openTestStore(t)
	ts := func(daysAgo int) string {
		return time.Now().UTC().AddDate(0, 0, -daysAgo).Format(time.RFC3339Nano)
	}
	for _, r := range []EarningsRecord{
		{Platform: "honeygain", AccountID: "acct-1", Balance: 5, Currency: "USD", CreatedAt: ts(10)},
		{Platform: "honeygain", AccountID: "acct-1", Balance: 7, Currency: "USD", CreatedAt: ts(1)},
		{Platform: "expired", AccountID: "acct-2", Balance: 1, Currency: "USD", CreatedAt: ts(600)},
		{Platform: "expired", AccountID: "acct-2", Balance: 2, Currency: "USD", CreatedAt: ts(500)},
	} {
		if _, err := s.SaveEarnings(r); err != nil {
			t.Fatal(err)
		}
	}

	entered := make(chan struct{})
	releasePurge := make(chan struct{})
	s.purgeAfterDeleteHook = func(_ context.Context, _ *sql.Conn, _ *[]int64) error {
		close(entered)
		<-releasePurge
		return nil
	}

	purgeDone := make(chan error, 1)
	go func() {
		_, err := s.PurgeOldData(400)
		purgeDone <- err
	}()
	select {
	case <-entered:
	case err := <-purgeDone:
		t.Fatalf("PurgeOldData returned before hook entry: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for PurgeOldData to reach hook")
	}

	// Dashboard reads must not block behind an in-flight purge transaction.
	readDone := make(chan struct{})
	var daily []DailyBalance
	var latest []EarningsRecord
	go func() {
		daily = s.ListDailyBalances(30)
		latest = s.ListLatestEarnings()
		close(readDone)
	}()

	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		close(releasePurge)
		<-purgeDone
		t.Fatal("dashboard reads blocked for >2s while purge held its transaction")
	}

	close(releasePurge)
	if err := <-purgeDone; err != nil {
		t.Fatalf("PurgeOldData: %v", err)
	}
	if len(daily) == 0 || len(latest) == 0 {
		t.Fatalf("expected non-empty reads during purge, got daily=%d latest=%d", len(daily), len(latest))
	}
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
	s.purgeAfterDeleteHook = func(_ context.Context, _ *sql.Conn, deletedIDs *[]int64) error {
		*deletedIDs = append(*deletedIDs, 999999)
		return nil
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
	s.purgeAfterDeleteHook = func(ctx context.Context, _ *sql.Conn, _ *[]int64) error {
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

	select {
	case <-entered:
	case res := <-purgeCh:
		t.Fatalf("PurgeOldData returned before hook entry: deleted=%d err=%v", res.n, res.err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for PurgeOldData to reach hook")
	}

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

	// Make writeRetryBudget much shorter than the purge hold. Because s.db is a
	// multi-connection pool, an ungated real writer would open a second
	// connection, hit SQLITE_BUSY behind BEGIN IMMEDIATE, and exhaust
	// writeRetryBudget before the purge finishes.
	s.writeRetryBudget = 40 * time.Millisecond

	entered := make(chan struct{})
	releasePurge := make(chan struct{})
	s.purgeAfterDeleteHook = func(_ context.Context, _ *sql.Conn, _ *[]int64) error {
		close(entered)
		<-releasePurge
		return nil
	}

	purgeDone := make(chan error, 1)
	go func() {
		_, err := s.PurgeOldData(400)
		purgeDone <- err
	}()

	select {
	case <-entered:
	case err := <-purgeDone:
		t.Fatalf("PurgeOldData returned before hook entry: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for PurgeOldData to reach hook")
	}

	// Two real store writers arrive while the purge holds BEGIN IMMEDIATE.
	saveErrCh := make(chan error, 1)
	go func() {
		_, err := s.SaveEarnings(EarningsRecord{
			Platform: "live", AccountID: "acct-live", Balance: 9, Currency: "USD",
		})
		saveErrCh <- err
	}()
	detailErrCh := make(chan error, 1)
	go func() {
		detailErrCh <- s.SaveServiceDetail("live", `{"ok":true}`)
	}()

	// Hold the purge longer than busy_timeout (250ms) + writeRetryBudget (40ms).
	time.Sleep(400 * time.Millisecond)

	// Neither writer should have failed or bypassed the purge gate while held.
	select {
	case err := <-saveErrCh:
		t.Fatalf("SaveEarnings returned before purge finished: %v", err)
	case err := <-detailErrCh:
		t.Fatalf("SaveServiceDetail returned before purge finished: %v", err)
	default:
	}

	close(releasePurge)

	if err := <-purgeDone; err != nil {
		t.Fatalf("PurgeOldData: %v", err)
	}
	if err := <-saveErrCh; err != nil {
		t.Fatalf("SaveEarnings failed instead of waiting for purge: %v", err)
	}
	if err := <-detailErrCh; err != nil {
		t.Fatalf("SaveServiceDetail failed instead of waiting for purge: %v", err)
	}

	if got := countTableRows(t, s, "earnings"); got != 2 {
		t.Fatalf("earnings count = %d, want 2 (expired latest + live)", got)
	}
	if detail, err := s.GetServiceDetail("live"); err != nil || detail != `{"ok":true}` {
		t.Fatalf("GetServiceDetail = %q, %v; want {\"ok\":true}", detail, err)
	}
}

func TestPurgeInputEqualityRefusal(t *testing.T) {
	cases := []struct {
		name string
		hook func(ctx context.Context, conn *sql.Conn, deletedIDs *[]int64) error
	}{
		{
			name: "extra_kept_row_deleted",
			hook: func(ctx context.Context, conn *sql.Conn, deletedIDs *[]int64) error {
				var id int64
				if err := conn.QueryRowContext(ctx,
					`DELETE FROM earnings WHERE id = (SELECT MIN(id) FROM earnings WHERE platform = 'active') RETURNING id`,
				).Scan(&id); err != nil {
					return err
				}
				*deletedIDs = append(*deletedIDs, id)
				return nil
			},
		},
		{
			name: "expired_latest_deleted",
			hook: func(ctx context.Context, conn *sql.Conn, deletedIDs *[]int64) error {
				var id int64
				if err := conn.QueryRowContext(ctx,
					`DELETE FROM earnings WHERE platform = 'expired' RETURNING id`,
				).Scan(&id); err != nil {
					return err
				}
				*deletedIDs = append(*deletedIDs, id)
				return nil
			},
		},
		{
			name: "returned_ids_missing_expected",
			hook: func(_ context.Context, _ *sql.Conn, deletedIDs *[]int64) error {
				*deletedIDs = nil
				return nil
			},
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

			s.purgeAfterDeleteHook = tc.hook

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

// RFC3339Nano trims trailing zeros, so "2025-01-01T00:00:00.11Z" sorts below
// "2025-01-01T00:00:00.1Z" as raw text even though .11 is 10ms AFTER .1; and
// "2025-01-01T01:00:00+02:00" sorts ABOVE "2025-01-01T00:00:00.1Z" as raw text
// even though its UTC instant (2024-12-31T23:00:00Z) is BEFORE the cutoff.
// Comparing both sides at fixed UTC precision in SQL must keep "frac" active
// (2 rows) and expire "offset" (deleting its older row, keeping 1 latest row).
func TestPurgeFractionalSecondTimestampOrder(t *testing.T) {
	s := openTestStore(t)
	// Cutoff = 2025-01-01T00:00:00.1Z (retentionDays = 30 from 2025-01-31T00:00:00.1Z).
	s.purgeNow = func() time.Time {
		return time.Date(2025, 1, 31, 0, 0, 0, 100_000_000, time.UTC)
	}
	for _, r := range []EarningsRecord{
		{Platform: "frac", AccountID: "a1", Balance: 1, Currency: "USD", CreatedAt: "2024-06-01T00:00:00Z"},
		{Platform: "frac", AccountID: "a1", Balance: 2, Currency: "USD", CreatedAt: "2025-01-01T00:00:00.11Z"},
		// Offset timestamp (+02:00) representing 2024-12-31T23:00:00Z (outside window,
		// even though raw text "2025-01-01T01:00:00+02:00" > "2025-01-01T00:00:00.1Z").
		{Platform: "offset", AccountID: "a2", Balance: 3, Currency: "USD", CreatedAt: "2024-06-01T00:00:00Z"},
		{Platform: "offset", AccountID: "a2", Balance: 4, Currency: "USD", CreatedAt: "2025-01-01T01:00:00+02:00"},
	} {
		if _, err := s.SaveEarnings(r); err != nil {
			t.Fatal(err)
		}
	}

	n, err := s.PurgeOldData(30)
	if err != nil {
		t.Fatalf("PurgeOldData: %v", err)
	}
	if n != 1 {
		t.Fatalf("PurgeOldData deleted = %d, want 1 (offset's older row only)", n)
	}
	var fracCount, offsetCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM earnings WHERE platform = 'frac'`).Scan(&fracCount); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM earnings WHERE platform = 'offset'`).Scan(&offsetCount); err != nil {
		t.Fatal(err)
	}
	if fracCount != 2 {
		t.Fatalf("frac count = %d, want 2 (.11Z is >= .1Z cutoff)", fracCount)
	}
	if offsetCount != 1 {
		t.Fatalf("offset count = %d, want 1 (+02:00 is 23:00Z prior day, < cutoff)", offsetCount)
	}
}
