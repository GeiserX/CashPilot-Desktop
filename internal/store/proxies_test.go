package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// An install from before the copies kept their ticks has proxied_copies without the
// column. Opening it adds the column, and the copies it held have no ticks.
func TestProxiedCopiesMigrateAnOlderDatabase(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	raw, err := sql.Open("sqlite", filepath.Join(dir, "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE proxied_copies`,
		`CREATE TABLE proxied_copies (proxy_id INTEGER NOT NULL, slug TEXT NOT NULL,
			stopped_by_cap INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL, PRIMARY KEY (proxy_id, slug))`,
		`INSERT INTO proxied_copies(proxy_id, slug, stopped_by_cap, created_at) VALUES(1, 'honeygain', 1, datetime('now'))`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_ = raw.Close()

	s, err = Open(dir)
	if err != nil {
		t.Fatalf("reopening an older database: %v", err)
	}
	defer s.Close()
	copies, err := s.ListProxiedCopies(0)
	if err != nil || len(copies) != 1 || !copies[0].StoppedByCap || len(copies[0].Acknowledged) != 0 || copies[0].StoppedByOwner || copies[0].Tripped {
		t.Fatalf("the old copy: %+v %v", copies, err)
	}
	if err := s.SaveProxiedCopy(slughold.MintForTest("honeygain"), 1, "honeygain", []string{"account_risk"}); err != nil {
		t.Fatal(err)
	}
	copies, _ = s.ListProxiedCopies(1)
	if len(copies) != 1 || copies[0].StoppedByCap || len(copies[0].Acknowledged) != 1 || copies[0].Acknowledged[0] != "account_risk" {
		t.Fatalf("added again with the tick: %+v", copies)
	}
}

// The stop marks of a copy: the owner's stop, and its tunnel watchdog's (a trip),
// which takes over from the cap's. A new save, or the owner's Start, clears them all.
func TestProxiedCopyStopMarks(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	one := func() ProxiedCopy {
		t.Helper()
		copies, err := s.ListProxiedCopies(1)
		if err != nil || len(copies) != 1 {
			t.Fatalf("%+v %v", copies, err)
		}
		return copies[0]
	}
	if err := s.SaveProxiedCopy(slughold.MintForTest("prober"), 1, "prober", []string{"net_raw"}); err != nil {
		t.Fatal(err)
	}
	if c := one(); c.StoppedByOwner || c.Tripped || c.StoppedByCap {
		t.Fatalf("a new copy has no mark: %+v", c)
	}
	_ = s.SetProxiedCopyCapped(slughold.MintForTest("prober"), 1, "prober", true)
	if err := s.SetProxiedCopyTripped(slughold.MintForTest("prober"), 1, "prober"); err != nil {
		t.Fatal(err)
	}
	if c := one(); !c.Tripped || c.StoppedByCap {
		t.Fatalf("a trip takes over from the cap's mark: %+v", c)
	}
	if err := s.SetProxiedCopyOwnerStopped(slughold.MintForTest("prober"), 1, "prober", true); err != nil {
		t.Fatal(err)
	}
	if c := one(); !c.StoppedByOwner || !c.Tripped {
		t.Fatalf("both marks: %+v", c)
	}
	if err := s.ClearProxiedCopyStops(slughold.MintForTest("prober"), 1, "prober"); err != nil {
		t.Fatal(err)
	}
	if c := one(); c.StoppedByOwner || c.Tripped || c.StoppedByCap || len(c.Acknowledged) != 1 {
		t.Fatalf("the owner's Start clears every mark and keeps the ticks: %+v", c)
	}
	_ = s.SetProxiedCopyTripped(slughold.MintForTest("prober"), 1, "prober")
	if err := s.SaveProxiedCopy(slughold.MintForTest("prober"), 1, "prober", []string{"net_raw"}); err != nil {
		t.Fatal(err)
	}
	if c := one(); c.Tripped {
		t.Fatalf("a copy added again starts clean: %+v", c)
	}
}

// A pasted list is added whole or not at all: one row the database refuses part way
// leaves none of the list behind (the web's test_a_failed_insert_adds_none).
func TestInsertProxiesAddsAllOrNone(t *testing.T) {
	s := openTestStore(t)
	ids, err := s.InsertProxies([]NewProxy{
		{Definition: []byte(`{"name":"isp 1"}`)},
		{Definition: []byte(`{"name":"isp 2"}`), State: []byte(`{"period_start":"2026-12-09"}`)},
	})
	if err != nil || len(ids) != 2 || ids[1] != ids[0]+1 {
		t.Fatalf("%v %v", ids, err)
	}
	second, ok, err := s.GetProxy(ids[1])
	if err != nil || !ok || string(second.Definition) != `{"name":"isp 2"}` || string(second.State) != `{"period_start":"2026-12-09"}` {
		t.Fatalf("%+v %v %v", second, ok, err)
	}
	first, _, _ := s.GetProxy(ids[0])
	if string(first.State) != "{}" {
		t.Fatalf("an empty state is stored as {}: %q", first.State)
	}
	// The third row of the next list fails, as a full disk would.
	if _, err := s.db.Exec(`CREATE TRIGGER fail_third BEFORE INSERT ON proxies
		WHEN (SELECT COUNT(*) FROM proxies) >= 4 BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertProxies([]NewProxy{{Definition: []byte(`{}`)}, {Definition: []byte(`{}`)}, {Definition: []byte(`{}`)}}); err == nil {
		t.Fatal("the failed row must fail the list")
	}
	all, err := s.ListProxies()
	if err != nil || len(all) != 2 {
		t.Fatalf("a failed list adds none: %d rows, %v", len(all), err)
	}
}
