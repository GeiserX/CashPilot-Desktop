package store

import (
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSecureVMSweepRoundTrip(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := strings.Repeat("0123456789abcdef", 2)
	if _, ok, err := s.GetSecureVMSweep(id); ok || err != nil {
		t.Fatalf("an empty table has a sweep: %v %v", ok, err)
	}
	rec := SecureVMSweep{InstallID: id, Removed: []string{"cashpilot-repocket"}, Others: []string{"repocket-mine"}, Skipped: []string{"/run/user/1000/docker.sock"}}
	if err := s.RecordSecureVMSweep(rec); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.GetSecureVMSweep(id)
	if err != nil || !ok {
		t.Fatalf("no sweep after the record: %v %v", ok, err)
	}
	if !slices.Equal(got.Removed, rec.Removed) || !slices.Equal(got.Others, rec.Others) || !slices.Equal(got.Skipped, rec.Skipped) || got.SweptAt.IsZero() {
		t.Fatalf("read back %+v", got)
	}
	// A second sweep of the same install, in another Desktop process, ran
	// after the first had removed the copy. Its empty record adds to the
	// first one and never hides what the first removed.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Skipped: []string{"/run/podman/podman.sock"}, Others: []string{"another-copy"}}); err != nil {
		t.Fatal(err)
	}
	got, _, err = s.GetSecureVMSweep(id)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Removed, []string{"cashpilot-repocket"}) || !slices.Equal(got.Others, []string{"another-copy", "repocket-mine"}) ||
		!slices.Equal(got.Skipped, []string{"/run/podman/podman.sock", "/run/user/1000/docker.sock"}) {
		t.Fatalf("a second record did not add to the first: %+v", got)
	}
	// An older record wrote an empty list as null. Adding to it keeps the
	// lists readable.
	old := strings.Repeat("ab", 16)
	if _, err := s.db.Exec(`INSERT INTO securevm_sweeps (install_id, swept_at, removed, others, skipped) VALUES (?, 1, 'null', 'null', 'null')`, old); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: old, Removed: []string{"cashpilot-iproyal"}}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.GetSecureVMSweep(old); err != nil || !ok || !slices.Equal(got.Removed, []string{"cashpilot-iproyal"}) || len(got.Others) != 0 {
		t.Fatalf("adding to a null list: %+v %v %v", got, ok, err)
	}
	if _, ok, _ := s.GetSecureVMSweep(strings.Repeat("f", 32)); ok {
		t.Fatal("another install has a sweep")
	}
}

// A database from before the Secure VM has no securevm_sweeps table. Opening
// it adds the table and keeps what was there.
func TestSecureVMSweepsMigrateAnOlderDatabase(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveEarnings(EarningsRecord{Platform: "honeygain", Balance: 21, Currency: "USD"}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	raw, err := sql.Open("sqlite", filepath.Join(dir, "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`DROP TABLE securevm_sweeps`); err != nil {
		t.Fatalf("the table should exist after Open: %v", err)
	}
	_ = raw.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatalf("reopening an older database: %v", err)
	}
	defer s.Close()
	if _, ok, err := s.GetSecureVMSweep(strings.Repeat("0123456789abcdef", 2)); ok || err != nil {
		t.Fatalf("the migrated table: %v %v", ok, err)
	}
	if got := s.ListLatestEarnings(); len(got) != 1 || got[0].Balance != 21 {
		t.Fatalf("the old earnings are gone: %+v", got)
	}
}

// A sweep that failed records what it removed, not done; the finished one
// adds to it and marks it done; a later record that is not done never
// clears done.
func TestSecureVMSweepDoneMerges(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := strings.Repeat("0123456789abcdef", 2)
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Removed: []string{"cashpilot-repocket"}}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.GetSecureVMSweep(id); err != nil || !ok || got.Done {
		t.Fatalf("a failed sweep's record: %+v %v %v", got, ok, err)
	}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Removed: []string{"cashpilot-iproyal"}, Done: true}); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.GetSecureVMSweep(id)
	if err != nil || !got.Done || !slices.Equal(got.Removed, []string{"cashpilot-iproyal", "cashpilot-repocket"}) {
		t.Fatalf("the finished sweep: %+v %v", got, err)
	}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSecureVMSweep(id); !got.Done {
		t.Fatal("a later record cleared done")
	}
}

// What a sweep still owes the services stays in the record until a removal
// of that slug succeeds, in whichever process: a finished record of another
// process that owes nothing never clears it, and a record that settles it
// does, whatever address the row holds for it, even while it adds another.
// Each slug keeps the address of the engine its copies were last read on,
// and a record that owes a slug the row owes too brings its own address.
func TestSecureVMSweepOwedMerges(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const engineA, engineB = "unix:///var/run/docker.sock", "tcp://198.51.100.7:2376"
	id := strings.Repeat("0123456789abcdef", 2)
	owed := func() []SweepOwed {
		t.Helper()
		got, ok, err := s.GetSecureVMSweep(id)
		if err != nil || !ok {
			t.Fatalf("no record: %v", err)
		}
		return got.Owed
	}
	// The helper's run took the copy by ID; its manager removal failed.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Removed: []string{"cashpilot-repocket"}, Owed: []SweepOwed{{"repocket", engineA}}}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); !slices.Equal(got, []SweepOwed{{"repocket", engineA}}) {
		t.Fatalf("owed %q", got)
	}
	// The window's run found nothing left and owes nothing.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Done: true}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); !slices.Equal(got, []SweepOwed{{"repocket", engineA}}) {
		t.Fatalf("a finished record that owes nothing cleared %q", got)
	}
	// A run read repocket's copies on another engine: its address wins.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{{"repocket", engineB}}}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); !slices.Equal(got, []SweepOwed{{"repocket", engineB}}) {
		t.Fatalf("owed %q, want the record's address", got)
	}
	// A run settles repocket and fails on iproyal.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{{"iproyal", engineA}}, Settled: []string{"repocket"}}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); !slices.Equal(got, []SweepOwed{{"iproyal", engineA}}) {
		t.Fatalf("owed %q after repocket was settled", got)
	}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Done: true, Settled: []string{"iproyal"}}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); len(got) != 0 {
		t.Fatalf("owed %q after every slug was settled", got)
	}
	// A first record that owes and settles the same slug owes nothing.
	other := strings.Repeat("ab", 16)
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: other, Owed: []SweepOwed{{"repocket", engineA}}, Settled: []string{"repocket"}}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSecureVMSweep(other); len(got.Owed) != 0 {
		t.Fatalf("owed %q", got.Owed)
	}
}

// A row written before owed slugs had an address holds plain slugs. They
// read as slugs whose address is not known, a record settles them by slug,
// and one that owes the same slug brings its address.
func TestSecureVMSweepOwedPlainSlugs(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const engineA = "unix:///var/run/docker.sock"
	id := strings.Repeat("0123456789abcdef", 2)
	if _, err := s.db.Exec(`INSERT INTO securevm_sweeps (install_id, swept_at, done, owed) VALUES (?, 1, 1, '["honeygain","iproyal","repocket"]')`, id); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.GetSecureVMSweep(id)
	if err != nil || !ok || !slices.Equal(got.Owed, []SweepOwed{{"honeygain", ""}, {"iproyal", ""}, {"repocket", ""}}) {
		t.Fatalf("the old row: %+v %v %v", got, ok, err)
	}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{{"repocket", engineA}}, Settled: []string{"iproyal"}}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSecureVMSweep(id); !slices.Equal(got.Owed, []SweepOwed{{"honeygain", ""}, {"repocket", engineA}}) {
		t.Fatalf("owed %q", got.Owed)
	}
}

// A securevm_sweeps table made before the owed column gets it on Open, and
// its rows read as owing nothing.
func TestSecureVMSweepsMigrateTheOwedColumn(t *testing.T) {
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
	id := strings.Repeat("0123456789abcdef", 2)
	for _, q := range []string{
		`DROP TABLE securevm_sweeps`,
		`CREATE TABLE securevm_sweeps (install_id TEXT PRIMARY KEY, swept_at INTEGER NOT NULL, removed TEXT NOT NULL DEFAULT '[]',
			others TEXT NOT NULL DEFAULT '[]', skipped TEXT NOT NULL DEFAULT '[]', done INTEGER NOT NULL DEFAULT 0)`,
		`INSERT INTO securevm_sweeps (install_id, swept_at, removed, done) VALUES ('` + id + `', 1, '["cashpilot-repocket"]', 1)`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_ = raw.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatalf("reopening a table without owed: %v", err)
	}
	defer s.Close()
	got, ok, err := s.GetSecureVMSweep(id)
	if err != nil || !ok || !got.Done || len(got.Owed) != 0 || !slices.Equal(got.Removed, []string{"cashpilot-repocket"}) {
		t.Fatalf("the old row: %+v %v %v", got, ok, err)
	}
	owes := []SweepOwed{{"repocket", "unix:///var/run/docker.sock"}}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: owes}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSecureVMSweep(id); !slices.Equal(got.Owed, owes) {
		t.Fatalf("owed %q", got.Owed)
	}
}
