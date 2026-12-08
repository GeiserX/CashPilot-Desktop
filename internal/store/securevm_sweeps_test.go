package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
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

// What a sweep still owes the services stays in the record until a process
// settles that entry: a finished record of another process that owes
// nothing never clears it, and a record that settles it does, even while it
// adds another. An entry is its slug, address and generation together: a
// record that owes a slug the row owes on another engine, or of another
// generation, adds an entry, and a settle takes only the entry it names. A
// write that owes an entry the row holds already keeps it once.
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
	first := SweepOwed{Slug: "repocket", Addr: engineA, Gen: "g1"}
	// The helper's run took the copy by ID; its manager removal failed.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Removed: []string{"cashpilot-repocket"}, Owed: []SweepOwed{first}}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); !slices.Equal(got, []SweepOwed{first}) {
		t.Fatalf("owed %+v", got)
	}
	// The window's run found nothing left and owes nothing.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Done: true}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); !slices.Equal(got, []SweepOwed{first}) {
		t.Fatalf("a finished record that owes nothing changed %+v", got)
	}
	// A run read repocket's copies on another engine, and another row.
	second := SweepOwed{Slug: "repocket", Addr: engineB, Gen: "g2"}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{first, second}}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); !slices.Equal(got, []SweepOwed{second, first}) {
		t.Fatalf("owed %+v, want both entries once, in order", got)
	}
	// A run settles the first entry and fails on iproyal.
	third := SweepOwed{Slug: "iproyal", Addr: engineA, Gen: "g3"}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{third}, Settled: []SweepOwed{first}}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); !slices.Equal(got, []SweepOwed{third, second}) {
		t.Fatalf("owed %+v after the first entry was settled", got)
	}
	// A settle of the same slug and address of another generation takes
	// nothing.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Settled: []SweepOwed{{Slug: "iproyal", Addr: engineA, Gen: "g9"}}}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); !slices.Equal(got, []SweepOwed{third, second}) {
		t.Fatalf("owed %+v after a settle of another generation", got)
	}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Done: true, Settled: []SweepOwed{second, third}}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); len(got) != 0 {
		t.Fatalf("owed %+v after every entry was settled", got)
	}
}

// An entry keeps the socket file its engine was read on, and the ID the
// engine gave. Two entries that differ only by the socket file are two
// entries, and a settle of one leaves the other.
func TestSecureVMSweepOwedKeepsItsSocket(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := strings.Repeat("0123456789abcdef", 2)
	onA := SweepOwed{Slug: "repocket", Addr: "unix:///var/run/docker.sock", Socket: allow.SocketID{Dev: 1, Ino: 7}, Daemon: "engine-a", Gen: "g1"}
	onB := onA
	onB.Socket.Ino = 8
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{onB, onA}}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSecureVMSweep(id); !slices.Equal(got.Owed, []SweepOwed{onA, onB}) {
		t.Fatalf("owed %+v", got.Owed)
	}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Settled: []SweepOwed{onB}}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSecureVMSweep(id); !slices.Equal(got.Owed, []SweepOwed{onA}) || got.Owed[0].Ref() != (allow.EngineRef{Addr: onA.Addr, Socket: onA.Socket, Daemon: "engine-a"}) {
		t.Fatalf("owed %+v after the entry on the other socket settled", got.Owed)
	}
}

// Two Desktop processes record the same install at once, each through its
// own connection to the database: the row keeps the entries both owe and
// the names both removed.
func TestSecureVMSweepRecordsOfTwoProcessesMerge(t *testing.T) {
	dir := t.TempDir()
	a, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	id := strings.Repeat("0123456789abcdef", 2)
	var want []SweepOwed
	var names []string
	for i := range 20 {
		var wg sync.WaitGroup
		for j, st := range []*Store{a, b} {
			o := SweepOwed{Slug: fmt.Sprintf("slug%02d%d", i, j), Addr: "unix:///var/run/docker.sock", Gen: "g"}
			name := "cashpilot-" + o.Slug
			want, names = append(want, o), append(names, name)
			wg.Go(func() {
				if err := st.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Removed: []string{name}, Owed: []SweepOwed{o}}); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	}
	rec, _, err := a.GetSecureVMSweep(id)
	if err != nil || !slices.Equal(rec.Owed, want) || !slices.Equal(rec.Removed, names) {
		t.Fatalf("record %+v, %v", rec, err)
	}
}

// A row written before owed slugs had an address holds plain slugs, and one
// from before the generation holds entries with other fields. They read as
// entries with what they name, and a record settles one by what it reads.
func TestSecureVMSweepOwedOlderForms(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const engineA = "unix:///var/run/docker.sock"
	id := strings.Repeat("0123456789abcdef", 2)
	if _, err := s.db.Exec(`INSERT INTO securevm_sweeps (install_id, swept_at, done, owed) VALUES (?, 1, 1, '["honeygain","iproyal",null,7,{"slug":"repocket","addr":"`+engineA+`","id":"e1","lease":"p1","lease_at":5}]')`, id); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.GetSecureVMSweep(id)
	older := []SweepOwed{{Slug: "honeygain"}, {Slug: "iproyal"}, {Slug: "repocket", Addr: engineA}}
	if err != nil || !ok || !slices.Equal(got.Owed, older) {
		t.Fatalf("the old row: %+v %v %v", got, ok, err)
	}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{{Slug: "packetstream", Addr: engineA, Gen: "g1"}},
		Settled: []SweepOwed{{Slug: "iproyal"}, {Slug: "repocket", Addr: engineA}}}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSecureVMSweep(id); !slices.Equal(got.Owed, []SweepOwed{{Slug: "honeygain"}, {Slug: "packetstream", Addr: engineA, Gen: "g1"}}) {
		t.Fatalf("owed %+v", got.Owed)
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
	owes := []SweepOwed{{Slug: "repocket", Addr: "unix:///var/run/docker.sock"}}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: owes}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSecureVMSweep(id); !slices.Equal(got.Owed, owes) {
		t.Fatalf("owed %+v", got.Owed)
	}
}

// A securevm_sweeps table made before both done and owed gets both on
// Open. Its rows read as not done and owing nothing, and every write works.
func TestMigrateAddsSweepColumnsToAnOldTable(t *testing.T) {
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
	old, id := strings.Repeat("0123456789abcdef", 2), strings.Repeat("fedcba9876543210", 2)
	for _, q := range []string{
		`DROP TABLE securevm_sweeps`,
		`CREATE TABLE securevm_sweeps (install_id TEXT PRIMARY KEY, swept_at INTEGER NOT NULL, removed TEXT NOT NULL DEFAULT '[]',
			others TEXT NOT NULL DEFAULT '[]', skipped TEXT NOT NULL DEFAULT '[]')`,
		`INSERT INTO securevm_sweeps (install_id, swept_at, removed) VALUES ('` + old + `', 1, '["cashpilot-repocket"]')`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_ = raw.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatalf("reopening a table without done and owed: %v", err)
	}
	defer s.Close()
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Done: true}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.GetSecureVMSweep(id); err != nil || !ok || !got.Done {
		t.Fatalf("a new record: %+v %v %v", got, ok, err)
	}
	got, ok, err := s.GetSecureVMSweep(old)
	if err != nil || !ok || got.Done || len(got.Owed) != 0 || !slices.Equal(got.Removed, []string{"cashpilot-repocket"}) {
		t.Fatalf("the old row: %+v %v %v", got, ok, err)
	}
	owes := []SweepOwed{{Slug: "repocket", Addr: "unix:///var/run/docker.sock"}}
	if err := s.OweSecureVMSweep(old, owes); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSecureVMSweep(old); !slices.Equal(got.Owed, owes) {
		t.Fatalf("owed %+v", got.Owed)
	}
}
