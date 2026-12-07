package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

// slugsAt is owed as slug and address only.
func slugsAt(owed []SweepOwed) []SweepOwed {
	var out []SweepOwed
	for _, o := range owed {
		out = append(out, SweepOwed{Slug: o.Slug, Addr: o.Addr})
	}
	return out
}

// What a sweep still owes the services stays in the record until a removal
// of that entry succeeds, in whichever process: a finished record of
// another process that owes nothing never clears it, and a record that
// settles it does, even while it adds another. Each slug keeps the address
// of the engine its copies were last read on, and a record that owes a slug
// the row owes too brings its own address, as a new entry. A settled entry
// the row no longer holds, because a writer read the slug again since,
// removes nothing.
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
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Removed: []string{"cashpilot-repocket"}, Owed: []SweepOwed{{Slug: "repocket", Addr: engineA}}}); err != nil {
		t.Fatal(err)
	}
	first := owed()
	if !slices.Equal(slugsAt(first), []SweepOwed{{Slug: "repocket", Addr: engineA}}) || first[0].ID == "" {
		t.Fatalf("owed %+v", first)
	}
	// The window's run found nothing left and owes nothing.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Done: true}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); !slices.Equal(got, first) {
		t.Fatalf("a finished record that owes nothing changed %+v", got)
	}
	// A run read repocket's copies on another engine: its address wins, as
	// a new entry.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{{Slug: "repocket", Addr: engineB}}}); err != nil {
		t.Fatal(err)
	}
	second := owed()
	if !slices.Equal(slugsAt(second), []SweepOwed{{Slug: "repocket", Addr: engineB}}) || second[0].ID == first[0].ID {
		t.Fatalf("owed %+v, want the record's address in a new entry", second)
	}
	// A run that read the first entry settles it: the row holds another one
	// now, which stays.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Settled: first}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); !slices.Equal(got, second) {
		t.Fatalf("owed %+v after a stale entry was settled", got)
	}
	// A run settles repocket and fails on iproyal.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{{Slug: "iproyal", Addr: engineA}}, Settled: second}); err != nil {
		t.Fatal(err)
	}
	third := owed()
	if !slices.Equal(slugsAt(third), []SweepOwed{{Slug: "iproyal", Addr: engineA}}) {
		t.Fatalf("owed %+v after repocket was settled", third)
	}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Done: true, Settled: third}); err != nil {
		t.Fatal(err)
	}
	if got := owed(); len(got) != 0 {
		t.Fatalf("owed %+v after every slug was settled", got)
	}
}

// A claim takes the row's entry for one process, while the row still holds
// that entry: not once it was settled or written again since the read, and
// not while another process's lease lasts. A claim of this process, or one
// whose lease ran out, is taken again. A record that releases the claim
// ends its lease, unless another process holds it now.
func TestSecureVMSweepClaim(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const engineA, ttl = "unix:///var/run/docker.sock", 10 * time.Minute
	id := strings.Repeat("0123456789abcdef", 2)
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if _, ok, err := s.ClaimSweepOwed(id, SweepOwed{Slug: "repocket", Addr: engineA}, "p1", at, ttl); ok || err != nil {
		t.Fatalf("a claim without a record: %v, %v", ok, err)
	}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{{Slug: "repocket", Addr: engineA}}}); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := s.GetSecureVMSweep(id)
	read := rec.Owed[0]
	claim := func(o SweepOwed, lease string, now time.Time) (SweepOwed, bool) {
		t.Helper()
		c, ok, err := s.ClaimSweepOwed(id, o, lease, now, ttl)
		if err != nil {
			t.Fatal(err)
		}
		return c, ok
	}
	c, ok := claim(read, "p1", at)
	if !ok || c.ID != read.ID || c.Lease != "p1" || c.LeaseAt != at.Unix() {
		t.Fatalf("claim %+v, %v", c, ok)
	}
	if _, ok := claim(read, "p2", at.Add(time.Minute)); ok {
		t.Fatal("another process claimed an entry under a live lease")
	}
	if _, ok := claim(read, "p1", at.Add(time.Minute)); !ok {
		t.Fatal("the process holding the lease could not claim again")
	}
	// The record of p1's run releases its claim: p2 takes it at once.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Released: []SweepOwed{c}}); err != nil {
		t.Fatal(err)
	}
	c2, ok := claim(read, "p2", at.Add(time.Minute))
	if !ok {
		t.Fatal("a released entry stayed claimed")
	}
	// p2's lease runs out: p1 takes it over, and p2's late release leaves
	// p1's lease.
	c3, ok := claim(read, "p1", at.Add(time.Minute+ttl))
	if !ok {
		t.Fatal("a lease that ran out kept the entry")
	}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Released: []SweepOwed{c2}}); err != nil {
		t.Fatal(err)
	}
	if rec, _, _ := s.GetSecureVMSweep(id); rec.Owed[0].Lease != "p1" {
		t.Fatalf("a stale release ended another lease: %+v", rec.Owed)
	}
	// p1 settles it: nobody claims it again.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Settled: []SweepOwed{c3}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := claim(read, "p2", at.Add(time.Hour)); ok {
		t.Fatal("a settled entry was claimed")
	}
	// A writer reads the slug again: an entry read before that is not claimed.
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{{Slug: "repocket", Addr: engineA}}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := claim(read, "p2", at.Add(time.Hour)); ok {
		t.Fatal("an entry written again since the read was claimed")
	}
}

// A row written before owed slugs had an address holds plain slugs. They
// read as entries whose address is not known, with no ID. A record settles
// one by slug and address, a claim gives one an ID, and a record that owes
// the same slug brings its address.
func TestSecureVMSweepOwedPlainSlugs(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const engineA = "unix:///var/run/docker.sock"
	id := strings.Repeat("0123456789abcdef", 2)
	if _, err := s.db.Exec(`INSERT INTO securevm_sweeps (install_id, swept_at, done, owed) VALUES (?, 1, 1, '["honeygain","iproyal","repocket","packetstream",null,7]')`, id); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.GetSecureVMSweep(id)
	plain := []SweepOwed{{Slug: "honeygain"}, {Slug: "iproyal"}, {Slug: "repocket"}, {Slug: "packetstream"}}
	if err != nil || !ok || !slices.Equal(got.Owed, plain) {
		t.Fatalf("the old row: %+v %v %v", got, ok, err)
	}
	c, ok, err := s.ClaimSweepOwed(id, SweepOwed{Slug: "packetstream"}, "p1", time.Now(), time.Minute)
	if err != nil || !ok || c.ID == "" {
		t.Fatalf("claim %+v, %v, %v", c, ok, err)
	}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{{Slug: "repocket", Addr: engineA}}, Settled: []SweepOwed{{Slug: "iproyal"}, c}}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSecureVMSweep(id); !slices.Equal(slugsAt(got.Owed), []SweepOwed{{Slug: "honeygain"}, {Slug: "repocket", Addr: engineA}}) || got.Owed[0].ID != "" {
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
	if got, _, _ := s.GetSecureVMSweep(id); !slices.Equal(slugsAt(got.Owed), owes) {
		t.Fatalf("owed %+v", got.Owed)
	}
}

// Two Desktop processes claim the same entry at once, each through its own
// connection to the database: exactly one gets it, every time.
func TestSecureVMSweepClaimIsAtomicAcrossProcesses(t *testing.T) {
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
	now := time.Now()
	for i := range 20 {
		slug := "repocket" + strings.Repeat("x", i)
		if err := a.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{{Slug: slug, Addr: "unix:///var/run/docker.sock"}}}); err != nil {
			t.Fatal(err)
		}
		rec, _, _ := b.GetSecureVMSweep(id)
		read := rec.Owed[slices.IndexFunc(rec.Owed, func(o SweepOwed) bool { return o.Slug == slug })]
		got := make(chan bool, 2)
		for _, st := range []*Store{a, b} {
			go func() {
				_, ok, err := st.ClaimSweepOwed(id, read, fmt.Sprintf("%p", st), now, time.Minute)
				if err != nil {
					t.Error(err)
				}
				got <- ok
			}()
		}
		if first, second := <-got, <-got; first == second {
			t.Fatalf("round %d: claims %v and %v", i, first, second)
		}
	}
}

// A writer that read a slug's copies writes the slug owed before it removes
// any of them, as an entry with its own ID and lease: the row keeps both, so
// another process claims it only once that lease ran out or was given back,
// and the writer's later record settles it by that ID. A write that gives no
// ID gets a new one.
func TestSecureVMSweepWritesTheWritersEntry(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const engineA, ttl = "unix:///var/run/docker.sock", 10 * time.Minute
	id := strings.Repeat("0123456789abcdef", 2)
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	mine := SweepOwed{Slug: "repocket", Addr: engineA, ID: NewSweepOwedID(), Lease: "p1", LeaseAt: at.Unix()}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Owed: []SweepOwed{mine, {Slug: "iproyal", Addr: engineA}}}); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := s.GetSecureVMSweep(id)
	if len(rec.Owed) != 2 || rec.Owed[1] != mine || rec.Owed[0].ID == "" || rec.Owed[0].ID == mine.ID || rec.Owed[0].Lease != "" {
		t.Fatalf("owed %+v", rec.Owed)
	}
	if _, ok, err := s.ClaimSweepOwed(id, mine, "p2", at.Add(time.Minute), ttl); ok || err != nil {
		t.Fatalf("another process claimed a live written lease: %v, %v", ok, err)
	}
	if c, ok, err := s.ClaimSweepOwed(id, mine, "p1", at.Add(time.Minute), ttl); !ok || err != nil || c.ID != mine.ID {
		t.Fatalf("the writer's own claim: %+v, %v, %v", c, ok, err)
	}
	if err := s.RecordSecureVMSweep(SecureVMSweep{InstallID: id, Settled: []SweepOwed{mine}}); err != nil {
		t.Fatal(err)
	}
	if rec, _, _ := s.GetSecureVMSweep(id); len(rec.Owed) != 1 || rec.Owed[0].Slug != "iproyal" {
		t.Fatalf("owed %+v after the writer settled its entry", rec.Owed)
	}
}
