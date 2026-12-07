package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// sweepLab is a sweeper over fake engines and a real store. copies are the
// copies on every engine; removeSlug takes a service's copies off the
// resolved engine ("") only, as the manager does. at is the address the
// resolved engine has now: the list reads only its copies of the resolved
// engine, the manager reaches only it, and a removal by ID or through the
// manager pinned to another address fails and touches nothing, as
// runtime.RemoveHostCopy and services.Manager.RemoveOnEngine do.
type sweepLab struct {
	t       *testing.T
	st      *store.Store
	s       *hostCopySweeper
	mu      sync.Mutex
	copies  []allow.HostCopy
	skipped []string
	listErr error
	// listErrAt is the one list that fails with listErr; 0 is every list.
	listErrAt int
	slugErr   error
	// slugErrOnce fails only the first removeSlug.
	slugErrOnce error
	idErr       error
	lists       int
	slugs       []string
	// pins are the engines each removeSlug was pinned to.
	pins []string
	ids  []string
	// addrs are the addresses each removeID was given.
	addrs []string
	// rows are the deployment rows: a removeSlug that succeeds clears its
	// slug's, as the manager's NotFound path does once the container went.
	rows map[string]bool
	// onList runs inside list n, before it answers.
	onList func(n int)
	// onSlug runs inside each removeSlug, before the manager resolves.
	onSlug func(slug string)
	// onID runs inside each removeID, once the copy went.
	onID func(id string)
	// at is the resolved engine's address now; "" is oursHere.Addr.
	at string
	// others are the addresses each list reads besides the resolved engine's,
	// as ListHostCopies reads the default socket and the home-folder ones.
	others []string
	// gateClosed is what the sweep's closed check answers.
	gateClosed bool
	now        time.Time
	// canon is each process's canon, and how the manager's pin compares
	// engines; nil compares addresses as they are.
	canon func(string) string
}

func newSweepLab(t *testing.T) *sweepLab {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	l := &sweepLab{t: t, st: st, now: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC), rows: map[string]bool{}, gateClosed: true}
	l.s = l.process()
	return l
}

// process is one more Desktop process's sweeper over the lab's engines and
// store, as the window and the --daemon helper each have, or a restart.
func (l *sweepLab) process() *hostCopySweeper {
	s := newHostCopySweeper(l.list, l.removeSlug, l.removeID, l.st)
	s.now = func() time.Time { l.mu.Lock(); defer l.mu.Unlock(); return l.now }
	s.closed = func(id string) bool { l.mu.Lock(); defer l.mu.Unlock(); return l.gateClosed && id == sweepID }
	s.resolved = func() (string, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.resolvedAt(), nil }
	s.canon = l.canon
	return s
}

// resolvedAt is the resolved engine's address; the caller holds l.mu.
func (l *sweepLab) resolvedAt() string {
	if l.at == "" {
		return oursHere.Addr
	}
	return l.at
}

func (l *sweepLab) list(context.Context) (allow.Scan, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lists++
	// The engine this list reads; onList can move it for what follows.
	at := l.resolvedAt()
	if l.onList != nil {
		l.onList(l.lists)
	}
	if l.listErr != nil && (l.listErrAt == 0 || l.listErrAt == l.lists) {
		return allow.Scan{}, l.listErr
	}
	copies := slices.DeleteFunc(slices.Clone(l.copies), func(c allow.HostCopy) bool { return c.Engine == "" && c.Addr != at })
	read := []string{at}
	for _, addr := range l.others {
		if !slices.Contains(read, addr) {
			read = append(read, addr)
		}
	}
	for _, c := range copies {
		if c.Engine != "" && !slices.Contains(read, c.Engine) {
			read = append(read, c.Engine)
		}
	}
	return allow.Scan{Copies: copies, Skipped: l.skipped, Read: read}, nil
}

func (l *sweepLab) removeSlug(_ context.Context, slug, engine string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.slugs = append(l.slugs, slug)
	l.pins = append(l.pins, engine)
	if l.onSlug != nil {
		l.onSlug(slug)
	}
	at := l.resolvedAt()
	if engine != "" && (l.canon == nil && engine != at || l.canon != nil && l.canon(engine) != l.canon(at)) {
		return fmt.Errorf("%s, not %s: %w", at, engine, runtime.ErrEngineChanged)
	}
	if l.slugErr != nil {
		return l.slugErr
	}
	if err := l.slugErrOnce; err != nil {
		l.slugErrOnce = nil
		return err
	}
	l.copies = slices.DeleteFunc(l.copies, func(c allow.HostCopy) bool { return c.Engine == "" && c.Addr == at && c.Slug == slug && c.Ours })
	delete(l.rows, slug)
	return nil
}

func (l *sweepLab) removeID(_ context.Context, engine, addr, id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ids = append(l.ids, engine+" "+id)
	l.addrs = append(l.addrs, addr)
	if l.idErr != nil {
		return l.idErr
	}
	if engine == "" && addr != l.resolvedAt() {
		return errors.New("the Docker engine changed during the list")
	}
	l.copies = slices.DeleteFunc(l.copies, func(c allow.HostCopy) bool { return c.Engine == engine && c.Addr == addr && c.ID == id })
	if l.onID != nil {
		l.onID(id)
	}
	return nil
}

// sweepID is an install_id, built at run time so no literal looks like a key.
var sweepID = strings.Repeat("0123456789abcdef", 2)

var (
	oursHere  = allow.HostCopy{Addr: "unix:///var/run/docker.sock", ID: "a1", Name: "cashpilot-repocket", Slug: "repocket", Ours: true}
	oursHere2 = allow.HostCopy{Addr: "unix:///var/run/docker.sock", ID: "a2", Name: "cashpilot-repocket-2", Slug: "repocket", Ours: true}
	// Desktop's own copy on another engine: the manager cannot reach it.
	oursThere = allow.HostCopy{Engine: "unix:///home/u/.colima/default/docker.sock", Addr: "unix:///home/u/.colima/default/docker.sock",
		ID: "b1", Name: "cashpilot-iproyal", Slug: "iproyal", Ours: true}
	// A copy from an exported compose file: never removed.
	otherHere = allow.HostCopy{Addr: "unix:///var/run/docker.sock", ID: "c1", Name: "repocket-from-compose", Slug: "repocket"}
)

// owedOf is what rec owes, each slug with its address only.
func owedOf(rec store.SecureVMSweep) []store.SweepOwed {
	var out []store.SweepOwed
	for _, o := range rec.Owed {
		out = append(out, store.SweepOwed{Slug: o.Slug, Addr: o.Addr})
	}
	return out
}

func (l *sweepLab) sweep() (bool, error) {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return l.s.sweep(ctx, sweepID)
}

// Desktop's own copies go, on every engine, the ones on the resolved engine
// through the manager. The others are named and stay. The record says so.
func TestSweepRemovesOursAndNamesOthers(t *testing.T) {
	l := newSweepLab(t)
	// A copy made outside CashPilot on Podman: its line names that engine.
	otherPodman := allow.HostCopy{Engine: "unix:///run/user/1000/podman/podman.sock", Addr: "unix:///run/user/1000/podman/podman.sock",
		ID: "e1", Name: "honeygain-mine", Slug: "honeygain", State: "exited"}
	l.copies = []allow.HostCopy{oursHere, oursHere2, oursThere, otherHere, otherPodman}
	l.skipped = []string{"/run/podman/podman.sock"}
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("sweep = %v, %v", ran, err)
	}
	if !slices.Equal(l.slugs, []string{"repocket"}) {
		t.Fatalf("the manager removed %q, want repocket once", l.slugs)
	}
	if !slices.Equal(l.ids, []string{oursThere.Engine + " b1"}) || !slices.Equal(l.addrs, []string{oursThere.Addr}) {
		t.Fatalf("removed by ID %q at %q, want only the copy the manager cannot reach", l.ids, l.addrs)
	}
	if !slices.Equal(l.copies, []allow.HostCopy{otherHere, otherPodman}) {
		t.Fatalf("left %+v", l.copies)
	}
	rec, ok, err := l.st.GetSecureVMSweep(sweepID)
	if err != nil || !ok {
		t.Fatalf("no record: %v", err)
	}
	others := []string{
		"honeygain-mine: docker -H unix:///run/user/1000/podman/podman.sock rm -f honeygain-mine",
		"repocket-from-compose: docker -H unix:///var/run/docker.sock rm -f repocket-from-compose",
	}
	if !slices.Equal(rec.Removed, []string{"cashpilot-iproyal", "cashpilot-repocket", "cashpilot-repocket-2"}) ||
		!slices.Equal(rec.Others, others) || !slices.Equal(rec.Skipped, l.skipped) || !rec.Done {
		t.Fatalf("record %+v", rec)
	}
	lines := sweepLines(rec)
	want := []string{
		i18n.T("go.linuxvm.sweptOurs", "names", "cashpilot-iproyal, cashpilot-repocket, cashpilot-repocket-2"),
		i18n.T("go.linuxvm.sweptOthers", "commands", strings.Join(others, "; ")),
		i18n.T("go.linuxvm.socketsSkipped", "sockets", "/run/podman/podman.sock"),
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("lines %q", lines)
	}
}

// The sweep runs once per install: a second read finds the record.
func TestSweepRunsOncePerInstall(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("first sweep = %v, %v", ran, err)
	}
	l.now = l.now.Add(time.Hour)
	l.copies = []allow.HostCopy{oursHere}
	lists := l.lists
	if ran, err := l.sweep(); ran || err != nil || l.lists != lists {
		t.Fatalf("second sweep = %v, %v after %d more lists", ran, err, l.lists-lists)
	}
	if len(l.copies) != 1 {
		t.Fatal("a second sweep removed a copy")
	}
}

// A sweep that fails records no finished sweep: at most what it removed,
// marked not done, so seen() starts it again. It runs again after a
// minute, not before.
func TestSweepErrorRecordsNothingAndRetries(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(l *sweepLab)
	}{
		{"the list fails", func(l *sweepLab) { l.listErr = errors.New("the engine went away") }},
		{"the second list fails", func(l *sweepLab) { l.listErr, l.listErrAt = errors.New("the engine went away"), 2 }},
		{"the manager fails", func(l *sweepLab) { l.slugErr = errors.New("still starting") }},
		{"a remove by ID fails", func(l *sweepLab) { l.idErr = errors.New("device busy") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newSweepLab(t)
			l.copies = []allow.HostCopy{oursHere, oursThere}
			c.set(l)
			if ran, err := l.sweep(); !ran || err == nil {
				t.Fatalf("sweep = %v, %v, want an error", ran, err)
			}
			if rec, ok, _ := l.st.GetSecureVMSweep(sweepID); ok && rec.Done {
				t.Fatalf("a failed sweep was recorded as done: %+v", rec)
			}
			l.listErr, l.slugErr, l.idErr = nil, nil, nil
			l.now = l.now.Add(sweepRetry - time.Second)
			if ran, _ := l.sweep(); ran {
				t.Fatal("ran again within a minute")
			}
			l.now = l.now.Add(2 * time.Second)
			if ran, err := l.sweep(); !ran || err != nil {
				t.Fatalf("retry = %v, %v", ran, err)
			}
			rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
			if !ok || !rec.Done {
				t.Fatalf("the retry was not recorded as done: %+v", rec)
			}
			// Every copy Desktop made shows in Changes, whichever run took it.
			if !slices.Equal(rec.Removed, []string{"cashpilot-iproyal", "cashpilot-repocket"}) {
				t.Fatalf("removed %q", rec.Removed)
			}
			if c.name == "the manager fails" && !slices.Contains(l.slugs[1:], "repocket") {
				t.Fatalf("the manager never removed repocket again: %q", l.slugs)
			}
		})
	}
}

// A failed sweep keeps what it removed: the copy is gone from this computer
// for good, so the line in Changes must stay, through a failed record write
// too.
func TestSweepKeepsWhatAFailedSweepRemoved(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(l *sweepLab)
	}{
		{"a remove by ID fails", func(l *sweepLab) { l.idErr = errors.New("device busy") }},
		{"the second list fails", func(l *sweepLab) { l.listErr, l.listErrAt = errors.New("the engine went away"), 2 }},
		{"the engine changed before the remove by ID", func(l *sweepLab) {
			l.idErr = errors.New("the Docker engine changed during the list")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newSweepLab(t)
			l.copies = []allow.HostCopy{oursHere, oursThere}
			c.set(l)
			if _, err := l.sweep(); err == nil {
				t.Fatal("no error")
			}
			if lines := l.s.seen(sweepID); lines != nil {
				t.Fatalf("seen answers %q for a sweep that did not finish", lines)
			}
			l.mu.Lock()
			l.listErr, l.idErr = nil, nil
			l.now = l.now.Add(sweepRetry + time.Second)
			l.mu.Unlock()
			if err := sweepAfterSeen(t, l); err != nil {
				t.Fatalf("retry: %v", err)
			}
			rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
			if !ok || !rec.Done || !slices.Equal(rec.Removed, []string{"cashpilot-iproyal", "cashpilot-repocket"}) {
				t.Fatalf("record %+v, %v", rec, ok)
			}
		})
	}
	t.Run("the first record write fails", func(t *testing.T) {
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere, oursThere}
		l.idErr = errors.New("device busy")
		fs := &failingSweepStore{Store: l.st, fail: 1}
		l.s.store = fs
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		l.idErr = nil
		l.now = l.now.Add(sweepRetry + time.Second)
		if _, err := l.sweep(); err != nil {
			t.Fatalf("retry: %v", err)
		}
		rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
		if !ok || !rec.Done || !slices.Equal(rec.Removed, []string{"cashpilot-iproyal", "cashpilot-repocket"}) {
			t.Fatalf("record %+v, %v", rec, ok)
		}
	})
}

// failingSweepStore fails the next fail records; with when set, only the
// next fail of those when matches.
type failingSweepStore struct {
	*store.Store
	fail int
	when func(store.SecureVMSweep) bool
}

func (f *failingSweepStore) RecordSecureVMSweep(rec store.SecureVMSweep) error {
	if f.fail > 0 && (f.when == nil || f.when(rec)) {
		f.fail--
		return errors.New("database is locked")
	}
	return f.Store.RecordSecureVMSweep(rec)
}

// waitSweepIdle waits until no sweep of sweepID runs.
func waitSweepIdle(t *testing.T, l *sweepLab) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		l.s.mu.Lock()
		running := l.s.running[sweepID]
		l.s.mu.Unlock()
		if !running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the sweep never ended")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// sweepAfterSeen sweeps once a seen() may have started a sweep in the
// background, which can claim the turn before or after this one does. It
// waits for whichever run took the turn to end, so the record is final.
func sweepAfterSeen(t *testing.T, l *sweepLab) error {
	t.Helper()
	waitSweepIdle(t, l)
	_, err := l.sweep()
	waitSweepIdle(t, l)
	return err
}

// A manager removal that failed is tried again once the copy went by ID,
// so the deployment row goes too and Changes names the copy.
func TestSweepRemovesByIDThenClearsTheRow(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.rows["repocket"] = true
	l.slugErrOnce = errors.New("still starting")
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("sweep = %v, %v", ran, err)
	}
	if !slices.Equal(l.slugs, []string{"repocket", "repocket"}) || !slices.Equal(l.ids, []string{" a1"}) {
		t.Fatalf("manager %q, by ID %q", l.slugs, l.ids)
	}
	if l.rows["repocket"] {
		t.Fatal("the deployment row stayed")
	}
	rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
	if !ok || !rec.Done || !slices.Equal(rec.Removed, []string{"cashpilot-repocket"}) {
		t.Fatalf("record %+v, %v", rec, ok)
	}
}

// The manager resolves the engine again, and a "no such container" there
// clears the deployment row. When the resolved engine changed since the
// list, Desktop's copy stays on the first engine. It never counts as
// removed: the sweep fails, and runs again once that engine is the resolved
// one again.
func TestSweepManagerRemovalPinnedToTheListedEngine(t *testing.T) {
	// Another engine, reached over tcp, so no list reads the first one.
	const elsewhere = "tcp://198.51.100.7:2376"
	check := func(t *testing.T, l *sweepLab) {
		t.Helper()
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		if !slices.Equal(l.copies, []allow.HostCopy{oursHere}) {
			t.Fatalf("left %+v", l.copies)
		}
		if rec, ok, _ := l.st.GetSecureVMSweep(sweepID); ok && (rec.Done || slices.Contains(rec.Removed, oursHere.Name)) {
			t.Fatalf("a copy still on its engine was recorded as removed: %+v", rec)
		}
		if lines := l.s.seen(sweepID); lines != nil {
			t.Fatalf("seen answers %q", lines)
		}
		l.mu.Lock()
		l.at, l.onList, l.onSlug = "", nil, nil
		l.now = l.now.Add(sweepRetry + time.Second)
		l.mu.Unlock()
		if err := sweepAfterSeen(t, l); err != nil {
			t.Fatalf("retry: %v", err)
		}
		rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
		if !ok || !rec.Done || !slices.Equal(rec.Removed, []string{oursHere.Name}) || len(l.copies) != 0 || l.rows["repocket"] {
			t.Fatalf("record %+v, %v; left %+v, rows %v", rec, ok, l.copies, l.rows)
		}
	}
	t.Run("while the manager resolves", func(t *testing.T) {
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.rows["repocket"] = true
		l.onSlug = func(string) { l.at = elsewhere }
		check(t, l)
	})
	t.Run("before the manager is asked", func(t *testing.T) {
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.rows["repocket"] = true
		l.onList = func(n int) {
			if n == 1 {
				l.at = elsewhere
			}
		}
		check(t, l)
		// The manager was never sent to the other engine: its first call
		// came once the listed engine was back.
		if !slices.Equal(l.slugs, []string{"repocket"}) {
			t.Fatalf("manager %q", l.slugs)
		}
	})
}

// The slug a run still owes the services is in the record, so another
// Desktop process, or this one after a restart, removes it, even once a
// record that owes nothing says the sweep finished. The deployment row
// then goes, and the dashboard drops the card of a container that is gone.
func TestSweepOwedSlugOutlivesTheProcess(t *testing.T) {
	failHelper := func(t *testing.T) *sweepLab {
		t.Helper()
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.rows["repocket"] = true
		l.slugErr = errors.New("still starting")
		// The helper's run: the copy goes by ID, the manager fails twice.
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
		if !ok || rec.Done || !slices.Equal(owedOf(rec), []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr}}) || !l.rows["repocket"] || len(l.copies) != 0 {
			t.Fatalf("record %+v, %v; rows %v, left %+v", rec, ok, l.rows, l.copies)
		}
		l.slugErr = nil
		return l
	}
	settled := func(t *testing.T, l *sweepLab) {
		t.Helper()
		rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
		if l.rows["repocket"] || !ok || !rec.Done || len(rec.Owed) != 0 || !slices.Equal(rec.Removed, []string{oursHere.Name}) {
			t.Fatalf("rows %v; record %+v, %v", l.rows, rec, ok)
		}
	}
	t.Run("the window's run", func(t *testing.T) {
		l := failHelper(t)
		if ran, err := l.process().sweep(context.Background(), sweepID); !ran || err != nil {
			t.Fatalf("the window's sweep = %v, %v", ran, err)
		}
		settled(t, l)
	})
	t.Run("a restart after a finished record of another process", func(t *testing.T) {
		l := failHelper(t)
		// The window had nothing left to remove and owed nothing.
		if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true}); err != nil {
			t.Fatal(err)
		}
		w := l.process()
		want := []string{i18n.T("go.linuxvm.sweptOurs", "names", oursHere.Name)}
		if lines := w.seen(sweepID); !slices.Equal(lines, want) {
			t.Fatalf("lines %q", lines)
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			l.mu.Lock()
			row := l.rows["repocket"]
			l.mu.Unlock()
			if !row {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("no process removed the owed slug")
			}
			time.Sleep(5 * time.Millisecond)
		}
		l.s = w
		waitSweepIdle(t, l)
		settled(t, l)
	})
}

// A slug the sweep owes keeps the address of the engine its copies were
// read on, and goes to the manager only pinned to it. A later run on
// another engine, where no list sees the copy, never sends it there: that
// engine's "no such container" would clear the row while the copy stays on
// the first engine, which no list reads (a custom DOCKER_HOST). Neither does
// an engine that moves while the manager resolves. The slug stays owed with
// its address, the row stays, and the run that finds the first engine again
// settles it.
func TestSweepOwedSlugPinnedToItsEngine(t *testing.T) {
	// Another engine, reached over tcp, so no list reads the first one.
	const elsewhere = "tcp://198.51.100.7:2376"
	owesA := []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr}}
	// firstRun ends with the engine moved to elsewhere after the first list:
	// the check before the manager refuses, and the record owes repocket on
	// the first engine.
	firstRun := func(t *testing.T) *sweepLab {
		t.Helper()
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.rows["repocket"] = true
		l.onList = func(n int) {
			if n == 1 {
				l.at = elsewhere
			}
		}
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
		if !ok || rec.Done || !slices.Equal(owedOf(rec), owesA) || len(l.slugs) != 0 {
			t.Fatalf("record %+v, %v; manager %q", rec, ok, l.slugs)
		}
		l.mu.Lock()
		l.onList = nil
		l.now = l.now.Add(sweepRetry + time.Second)
		l.mu.Unlock()
		return l
	}
	stillOwed := func(t *testing.T, l *sweepLab, left []allow.HostCopy) {
		t.Helper()
		if !l.rows["repocket"] || !slices.Equal(l.copies, left) {
			t.Fatalf("rows %v, left %+v", l.rows, l.copies)
		}
		rec, _, _ := l.st.GetSecureVMSweep(sweepID)
		if rec.Done || !slices.Equal(owedOf(rec), owesA) || slices.Contains(rec.Removed, oursHere.Name) {
			t.Fatalf("record %+v", rec)
		}
		for i, pin := range l.pins {
			if pin != oursHere.Addr {
				t.Fatalf("manager call %d pinned to %q", i, pin)
			}
		}
	}
	settles := func(t *testing.T, l *sweepLab, removed []string) {
		t.Helper()
		l.mu.Lock()
		l.at, l.onSlug = "", nil
		l.now = l.now.Add(sweepRetry + time.Second)
		l.mu.Unlock()
		if ran, err := l.sweep(); !ran || err != nil {
			t.Fatalf("sweep on the first engine = %v, %v", ran, err)
		}
		rec, _, _ := l.st.GetSecureVMSweep(sweepID)
		if !rec.Done || len(rec.Owed) != 0 || l.rows["repocket"] || len(l.copies) != 0 || !slices.Equal(rec.Removed, removed) {
			t.Fatalf("record %+v; rows %v, left %+v", rec, l.rows, l.copies)
		}
	}
	t.Run("the engine stays on the other one", func(t *testing.T) {
		l := firstRun(t)
		// Another Desktop process, or a restart, reads only the record.
		for _, s := range []*hostCopySweeper{l.s, l.process()} {
			if _, err := s.sweep(context.Background(), sweepID); err == nil {
				t.Fatal("no error")
			}
			stillOwed(t, l, []allow.HostCopy{oursHere})
		}
		if len(l.slugs) != 0 {
			t.Fatalf("the manager was sent %q to the other engine", l.slugs)
		}
		settles(t, l, []string{oursHere.Name})
	})
	t.Run("the engine moves while the manager resolves", func(t *testing.T) {
		l := firstRun(t)
		// The first engine is back, its copy went with the docker CLI, so no
		// list sees it, and the engine moves again inside the manager.
		l.mu.Lock()
		l.at = ""
		l.copies = nil
		l.onSlug = func(string) { l.at = elsewhere }
		l.mu.Unlock()
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		if len(l.slugs) == 0 {
			t.Fatal("the manager was never asked")
		}
		stillOwed(t, l, nil)
		// On the first engine, its "no such container" is the answer.
		settles(t, l, nil)
	})
}

// A slug owed on an engine that the second list reads, and that holds no
// copy of Desktop's of it any more, goes to the engine Desktop resolves now.
// The list read the first engine, so that engine's copy is proven gone, and
// the manager's "no such container" on the resolved engine clears the row.
// Without this the slug stays owed while the engine stays moved, and every
// later run fails before the manager.
func TestSweepOwedSlugMovesOnceItsEngineIsReadEmpty(t *testing.T) {
	const colima = "unix:///home/u/.colima/default/docker.sock"
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.rows["repocket"] = true
	// Every list reads the default socket and colima's, as ListHostCopies does.
	l.others = []string{oursHere.Addr, colima}
	// `docker context use colima` while the manager resolves: the copy on the
	// default socket is now another engine's to the list.
	l.onSlug = func(string) {
		l.at = colima
		for i, c := range l.copies {
			if c.Engine == "" && c.Addr == oursHere.Addr {
				l.copies[i].Engine = oursHere.Addr
			}
		}
	}
	for i, s := range []*hostCopySweeper{l.s, l.process()} {
		if ran, err := s.sweep(context.Background(), sweepID); !ran && i == 0 || err != nil {
			t.Fatalf("run %d = %v, %v", i, ran, err)
		}
		l.mu.Lock()
		l.now = l.now.Add(sweepRetry + time.Second)
		l.mu.Unlock()
	}
	rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
	if !ok || !rec.Done || len(rec.Owed) != 0 || l.rows["repocket"] || len(l.copies) != 0 || !slices.Equal(rec.Removed, []string{oursHere.Name}) {
		t.Fatalf("record %+v, %v; rows %v, left %+v", rec, ok, l.rows, l.copies)
	}
	// The manager went to colima only once the default socket read empty.
	if !slices.Equal(l.pins, []string{oursHere.Addr, colima}) {
		t.Fatalf("manager pinned to %q", l.pins)
	}
}

// The second list reads the first engine but a copy of Desktop's stays
// there, or the list never reads that engine: the slug stays owed on it.
func TestSweepOwedSlugStaysWhileItsEngineHoldsACopy(t *testing.T) {
	const colima = "unix:///home/u/.colima/default/docker.sock"
	for _, c := range []struct {
		name   string
		others []string
		idErr  error
	}{
		{"its copy stays there", []string{oursHere.Addr, colima}, errors.New("device busy")},
		// A tcp DOCKER_HOST: once the engine moves, no list reads it.
		{"no list reads it", []string{colima}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newSweepLab(t)
			l.copies = []allow.HostCopy{oursHere}
			l.rows["repocket"] = true
			l.others = c.others
			l.idErr = c.idErr
			l.onSlug = func(string) {
				l.at = colima
				for i, h := range l.copies {
					if h.Engine == "" && h.Addr == oursHere.Addr && slices.Contains(c.others, oursHere.Addr) {
						l.copies[i].Engine = oursHere.Addr
					}
				}
			}
			if _, err := l.sweep(); err == nil {
				t.Fatal("no error")
			}
			rec, _, _ := l.st.GetSecureVMSweep(sweepID)
			if rec.Done || !slices.Equal(owedOf(rec), []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr}}) || !l.rows["repocket"] {
				t.Fatalf("record %+v; rows %v", rec, l.rows)
			}
			for i, pin := range l.pins {
				if pin != oursHere.Addr {
					t.Fatalf("manager call %d pinned to %q", i, pin)
				}
			}
		})
	}
}

// A slug this process owes goes from its memory once a record carries it.
// When another process then settles it, this process's next sweep removes
// nothing through the manager: the user may have deployed that earner again
// since, and a second removal would take it and mark it removed.
func TestSweepNeverReplaysASettledSlug(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.rows["repocket"] = true
	l.slugErr = errors.New("still starting")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	l.slugErr = nil
	if ran, err := l.process().sweep(context.Background(), sweepID); !ran || err != nil {
		t.Fatalf("the other process's sweep = %v, %v", ran, err)
	}
	rec, _, _ := l.st.GetSecureVMSweep(sweepID)
	if !rec.Done || len(rec.Owed) != 0 || l.rows["repocket"] {
		t.Fatalf("the other process did not settle it: %+v, rows %v", rec, l.rows)
	}
	// The user deploys repocket on this computer again.
	l.rows["repocket"] = true
	calls := len(l.slugs)
	l.now = l.now.Add(sweepRetry + time.Second)
	if _, err := l.sweep(); err != nil {
		t.Fatal(err)
	}
	if len(l.slugs) != calls || !l.rows["repocket"] {
		t.Fatalf("the manager removed %q again; row %v", l.slugs[calls:], l.rows["repocket"])
	}
}

// socketNames makes a socket file and two other names of it in a temp
// folder: a link to the file, and the file's path through a linked folder,
// as /var/run/docker.sock is /run/docker.sock on systemd distros. Each is a
// unix address. It skips where this account cannot make links.
func socketNames(t *testing.T) (real, link, folder string) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "colima", "docker.sock")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(dir, "docker.sock")
	if err := os.Symlink(file, linked); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if err := os.Symlink(filepath.Dir(file), filepath.Join(dir, "run")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	return "unix://" + file, "unix://" + linked, "unix://" + filepath.Join(dir, "run", "docker.sock")
}

// One engine reached under two names of its socket is one engine. A slug
// owed under one name settles once Desktop resolves the other, and a list
// that read the engine under the other name read the slug's engine.
// Without this a symlinked default socket, or DOCKER_HOST on /run where the
// record says /var/run, keeps the slug owed and every run fails before the
// manager, though the engine is readable and empty.
func TestSweepOwedSlugSettlesUnderAnotherNameOfItsEngine(t *testing.T) {
	const elsewhere = "tcp://198.51.100.7:2376"
	real, link, folder := socketNames(t)
	setup := func(t *testing.T, owedAt string) *sweepLab {
		t.Helper()
		l := newSweepLab(t)
		l.canon = runtime.CanonicalEngine
		l.s = l.process()
		l.rows["repocket"] = true
		if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true,
			Owed: []store.SweepOwed{{Slug: "repocket", Addr: owedAt}}}); err != nil {
			t.Fatal(err)
		}
		return l
	}
	for _, c := range []struct{ name, owed, resolved string }{
		{"a link to the socket", link, real},
		{"the socket a link names", real, link},
		{"a linked folder", folder, real},
		{"the other name of a linked folder", real, folder},
	} {
		t.Run("Desktop resolves "+c.name, func(t *testing.T) {
			l := setup(t, c.owed)
			l.at = c.resolved
			if ran, err := l.sweep(); !ran || err != nil {
				t.Fatalf("sweep = %v, %v", ran, err)
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); len(rec.Owed) != 0 || l.rows["repocket"] {
				t.Fatalf("record %+v, rows %v", rec, l.rows)
			}
		})
		t.Run("a list reads "+c.name+" empty", func(t *testing.T) {
			l := setup(t, c.owed)
			l.at, l.others = elsewhere, []string{c.resolved}
			if ran, err := l.sweep(); !ran || err != nil {
				t.Fatalf("sweep = %v, %v", ran, err)
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); len(rec.Owed) != 0 || l.rows["repocket"] {
				t.Fatalf("record %+v, rows %v", rec, l.rows)
			}
			if !slices.Equal(l.pins, []string{elsewhere}) {
				t.Fatalf("manager pinned to %q", l.pins)
			}
		})
		t.Run("a list reads a copy under "+c.name, func(t *testing.T) {
			l := setup(t, c.owed)
			l.at, l.others = elsewhere, []string{c.resolved}
			l.copies = []allow.HostCopy{{Engine: c.resolved, Addr: c.resolved, ID: "a1", Name: oursHere.Name, Slug: "repocket", Ours: true}}
			l.idErr = errors.New("device busy")
			if _, err := l.sweep(); err == nil {
				t.Fatal("no error")
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(owedOf(rec), []store.SweepOwed{{Slug: "repocket", Addr: c.owed}}) || !l.rows["repocket"] {
				t.Fatalf("record %+v, rows %v", rec, l.rows)
			}
			if len(l.slugs) != 0 {
				t.Fatalf("the manager was sent %q while the engine holds a copy", l.slugs)
			}
		})
	}
}

// A slug whose copies a list read under a link is owed on the socket the
// link named then. When the link later names another engine, Desktop
// resolving the link is that other engine, and the slug stays owed on the
// first one: its "no such container" there would clear the row while the
// copy may still run on the first.
func TestSweepOwedSlugKeepsTheSocketItsLinkNamed(t *testing.T) {
	real, link, _ := socketNames(t)
	file := strings.TrimPrefix(real, "unix://")
	l := newSweepLab(t)
	l.canon = runtime.CanonicalEngine
	l.s = l.process()
	l.at = link
	l.copies = []allow.HostCopy{{Addr: link, ID: "a1", Name: oursHere.Name, Slug: "repocket", Ours: true}}
	l.rows["repocket"] = true
	l.slugErr = errors.New("still starting")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	owesReal := []store.SweepOwed{{Slug: "repocket", Addr: runtime.CanonicalEngine(real)}}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(owedOf(rec), owesReal) {
		t.Fatalf("record %+v", rec)
	}
	// The link now names another engine's socket.
	other := filepath.Join(filepath.Dir(file), "other.sock")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	path := strings.TrimPrefix(link, "unix://")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, path); err != nil {
		t.Fatal(err)
	}
	l.slugErr = nil
	calls := len(l.slugs)
	l.now = l.now.Add(sweepRetry + time.Second)
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(owedOf(rec), owesReal) || !l.rows["repocket"] || len(l.slugs) != calls {
		t.Fatalf("record %+v, rows %v, manager %q", rec, l.rows, l.slugs[calls:])
	}
}

// A slug the record already owes stays out of this process's memory when a
// later record write fails, even when that run read its copy again: the
// record keeps it until a process settles it. So once another process
// settles it, this one never removes it again.
func TestSweepNeverReplaysAStoredSlugAfterAFailedWrite(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.rows["repocket"] = true
	// The manager and the removal by ID fail, so each run reads the copy.
	l.slugErr, l.idErr = errors.New("still starting"), errors.New("device busy")
	fs := &failingSweepStore{Store: l.st}
	l.s.store = fs
	// 1. The record write succeeds: the record owes repocket.
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(owedOf(rec), []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr}}) {
		t.Fatalf("record %+v", rec)
	}
	// 2. A minute later the run reads the copy again, and its record write
	// fails.
	l.now = l.now.Add(sweepRetry + time.Second)
	fs.fail = 1
	if _, err := l.sweep(); err == nil || fs.fail != 0 {
		t.Fatalf("sweep: %v, %d record writes still to fail", err, fs.fail)
	}
	// 3. Another process settles it.
	l.slugErr, l.idErr = nil, nil
	if ran, err := l.process().sweep(context.Background(), sweepID); !ran || err != nil {
		t.Fatalf("the other process's sweep = %v, %v", ran, err)
	}
	rec, _, _ := l.st.GetSecureVMSweep(sweepID)
	if !rec.Done || len(rec.Owed) != 0 || l.rows["repocket"] || len(l.copies) != 0 {
		t.Fatalf("the other process did not settle it: %+v, rows %v, left %+v", rec, l.rows, l.copies)
	}
	// 4. The user deploys repocket on this computer again.
	l.rows["repocket"] = true
	calls := len(l.slugs)
	// 5. This process sweeps a minute later.
	l.now = l.now.Add(sweepRetry + time.Second)
	if _, err := l.sweep(); err != nil {
		t.Fatal(err)
	}
	if len(l.slugs) != calls || !l.rows["repocket"] {
		t.Fatalf("the manager removed %q again; row %v", l.slugs[calls:], l.rows["repocket"])
	}
}

// A run whose record write before its removals fails removes nothing and
// keeps no slug of its own: the copy stays. Once another process wrote the
// slug owed on the engine it read it on later, this process takes that
// entry on. Otherwise it would send the slug pinned to the engine it read
// it on, which is no longer the resolved one, and write that older address
// back over the newer one.
func TestSweepMemoryGivesWayToTheRecordsEntry(t *testing.T) {
	const elsewhere = "tcp://198.51.100.7:2376"
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.rows["repocket"] = true
	// 1. The manager and the removal by ID would fail, and the record write
	// fails: this process removes nothing, and the copy on the default
	// socket stays.
	l.slugErr, l.idErr = errors.New("still starting"), errors.New("device busy")
	fs := &failingSweepStore{Store: l.st, fail: 1}
	l.s.store = fs
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if len(l.slugs) != 0 || len(l.ids) != 0 || !slices.Equal(l.copies, []allow.HostCopy{oursHere}) {
		t.Fatalf("a run whose record write failed removed %q, by ID %q; left %+v", l.slugs, l.ids, l.copies)
	}
	// 2. Desktop now resolves the tcp engine, where another process reads a
	// copy of repocket; its manager fails, the copy goes by ID, and its
	// record owes repocket there.
	l.idErr = nil
	l.at = elsewhere
	l.copies = []allow.HostCopy{{Addr: elsewhere, ID: "t1", Name: oursHere.Name, Slug: "repocket", Ours: true}}
	if _, err := l.process().sweep(context.Background(), sweepID); err == nil {
		t.Fatal("no error")
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(owedOf(rec), []store.SweepOwed{{Slug: "repocket", Addr: elsewhere}}) {
		t.Fatalf("record %+v", rec)
	}
	// 3. A minute later this process takes the record's entry on.
	l.slugErr = nil
	l.now = l.now.Add(sweepRetry + time.Second)
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("sweep = %v, %v", ran, err)
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); len(rec.Owed) != 0 || l.rows["repocket"] {
		t.Fatalf("record %+v, rows %v", rec, l.rows)
	}
}

// A retry on the resolved engine that fails leaves the slug owed on the
// engine its copies were last read on. Only a removal there that succeeds
// moves it. Otherwise a tcp DOCKER_HOST that no list reads would keep the
// slug once the user is back on the first engine, and every run there
// would fail before the manager.
func TestSweepOwedSlugKeepsItsEngineWhenTheRetryElsewhereFails(t *testing.T) {
	// Another engine, reached over tcp, so no list reads it once unset.
	const elsewhere = "tcp://198.51.100.7:2376"
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.rows["repocket"] = true
	// 1. The first list reads the copy on the default socket. DOCKER_HOST
	// then points at the tcp engine, so the manager is not asked there; the
	// copy then goes with the docker CLI, and the second list, which still
	// reads the default socket, finds it empty. The retry on the tcp engine
	// fails once.
	l.onList = func(n int) {
		switch n {
		case 1:
			l.at, l.others = elsewhere, []string{oursHere.Addr}
		case 2:
			l.copies = nil
		}
	}
	l.slugErrOnce = errors.New("still starting")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(owedOf(rec), []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr}}) || !l.rows["repocket"] {
		t.Fatalf("record %+v, rows %v; want repocket owed on the engine its copies were read on", rec, l.rows)
	}
	if !slices.Equal(l.pins, []string{elsewhere}) {
		t.Fatalf("manager pinned to %q", l.pins)
	}
	// 2. DOCKER_HOST is unset: back on the default socket, and no list reads
	// the tcp engine. Its "no such container" there clears the row.
	l.onList = nil
	l.at, l.others = "", nil
	l.now = l.now.Add(sweepRetry + time.Second)
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("sweep on the first engine = %v, %v", ran, err)
	}
	rec, _, _ := l.st.GetSecureVMSweep(sweepID)
	if !rec.Done || len(rec.Owed) != 0 || l.rows["repocket"] {
		t.Fatalf("record %+v, rows %v", rec, l.rows)
	}
}

// hookSweepStore runs afterGet once, after the first record read.
type hookSweepStore struct {
	*store.Store
	afterGet func()
}

func (h *hookSweepStore) GetSecureVMSweep(installID string) (store.SecureVMSweep, bool, error) {
	rec, ok, err := h.Store.GetSecureVMSweep(installID)
	if f := h.afterGet; f != nil {
		h.afterGet = nil
		f()
	}
	return rec, ok, err
}

// A run's record write brings back no slug it only carried from the
// record: once another process settled that slug after this run read the
// record, the write leaves it settled. Otherwise a later sweep would
// remove through the manager an earner the user deployed again since.
func TestSweepWriteNeverBringsBackASlugAnotherProcessSettled(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.rows["repocket"] = true
	// The first process takes the copy by ID; the manager fails.
	l.slugErr = errors.New("still starting")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(owedOf(rec), []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr}}) {
		t.Fatalf("record %+v", rec)
	}
	l.slugErr = nil
	l.now = l.now.Add(sweepRetry + time.Second)
	// Process X reads the record; then process Y settles repocket. X's run
	// then fails on repocket, as the engine moved, and writes a record, as
	// it removed another copy by ID.
	x := l.process()
	x.store = &hookSweepStore{Store: l.st, afterGet: func() {
		if ran, err := l.process().sweep(context.Background(), sweepID); !ran || err != nil {
			t.Errorf("Y's sweep = %v, %v", ran, err)
		}
		l.mu.Lock()
		l.at = "tcp://198.51.100.7:2376"
		l.copies = append(l.copies, oursThere)
		l.mu.Unlock()
	}}
	if _, err := x.sweep(context.Background(), sweepID); err == nil {
		t.Fatal("no error")
	}
	rec, _, _ := l.st.GetSecureVMSweep(sweepID)
	if !rec.Done || len(rec.Owed) != 0 || l.rows["repocket"] || !slices.Contains(rec.Removed, oursThere.Name) {
		t.Fatalf("after X's write: record %+v, rows %v", rec, l.rows)
	}
	// The user deploys repocket again; a minute later every process sweeps.
	l.mu.Lock()
	l.rows["repocket"] = true
	l.at = ""
	l.now = l.now.Add(sweepRetry + time.Second)
	calls := len(l.slugs)
	l.mu.Unlock()
	for _, s := range []*hostCopySweeper{x, l.s, l.process()} {
		if _, err := s.sweep(context.Background(), sweepID); err != nil {
			t.Fatal(err)
		}
	}
	if len(l.slugs) != calls || !l.rows["repocket"] {
		t.Fatalf("the manager removed %q again; row %v", l.slugs[calls:], l.rows["repocket"])
	}
}

// A run that settles a slug the record owes, and then fails to write the
// record, keeps what it settled. The record still owes that slug, yet
// neither another process nor this one a minute later removes it again
// through the manager: the user may have deployed that earner again since.
// This process's next record write settles it. The run may have carried
// the slug from the record, or read its copy again.
func TestSweepNeverRemovesAgainASlugItSettledBeforeAFailedWrite(t *testing.T) {
	for _, c := range []struct {
		name string
		// idErr keeps the copy through the first run, so the second reads it.
		idErr error
		// failAfter fails the second run's second list, after the settle.
		failAfter bool
	}{
		{"it carried the slug", nil, false},
		{"it read the slug's copy", errors.New("device busy"), false},
		{"it carried the slug and then failed", nil, true},
		{"it read the slug's copy and then failed", errors.New("device busy"), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newSweepLab(t)
			l.copies = []allow.HostCopy{oursHere}
			l.rows["repocket"] = true
			l.slugErr, l.idErr = errors.New("still starting"), c.idErr
			// Only the record write after the removals fails: the one before
			// them, which owes the slugs the run read, succeeds.
			fs := &failingSweepStore{Store: l.st, when: func(rec store.SecureVMSweep) bool { return len(rec.Owed) == 0 }}
			l.s.store = fs
			// 1. The manager fails: the record owes repocket.
			if _, err := l.sweep(); err == nil {
				t.Fatal("no error")
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); rec.Done || !slices.Equal(owedOf(rec), []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr}}) {
				t.Fatalf("record %+v", rec)
			}
			// 2. A minute later the manager settles it, and the record write
			// fails.
			l.slugErr, l.idErr = nil, nil
			l.now = l.now.Add(sweepRetry + time.Second)
			fs.fail = 1
			if c.failAfter {
				l.listErr, l.listErrAt = errors.New("the engine went away"), l.lists+2
			}
			if _, err := l.sweep(); err == nil || !strings.Contains(err.Error(), "database is locked") {
				t.Fatalf("the failed record write went unreported: %v", err)
			}
			l.listErr = nil
			if l.rows["repocket"] || len(l.copies) != 0 {
				t.Fatalf("the manager did not settle repocket: rows %v, left %+v", l.rows, l.copies)
			}
			// 3. The user deploys repocket on this computer again.
			l.rows["repocket"] = true
			calls := len(l.slugs)
			// 4. Another process sweeps, and this one a minute later.
			if _, err := l.process().sweep(context.Background(), sweepID); err != nil {
				t.Fatalf("the other process's sweep: %v", err)
			}
			l.now = l.now.Add(sweepRetry + time.Second)
			if _, err := l.sweep(); err != nil {
				t.Fatal(err)
			}
			if len(l.slugs) != calls || !l.rows["repocket"] {
				t.Fatalf("the manager removed %q again; row %v", l.slugs[calls:], l.rows["repocket"])
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !rec.Done || len(rec.Owed) != 0 {
				t.Fatalf("record %+v", rec)
			}
		})
	}
}

// A slug carried from the record goes to the manager only once this run
// claimed it in the record. When another process settled it after this run
// read the record, and the user deployed the earner again, this run leaves
// it: its view of the record is stale.
func TestSweepNeverRemovesACarriedSlugSettledSinceTheRead(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.rows["repocket"] = true
	l.slugErr = errors.New("still starting")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	l.slugErr = nil
	l.now = l.now.Add(sweepRetry + time.Second)
	calls := 0
	x := l.process()
	x.store = &hookSweepStore{Store: l.st, afterGet: func() {
		// Process Y settles repocket; the user deploys it again.
		if ran, err := l.process().sweep(context.Background(), sweepID); !ran || err != nil {
			t.Errorf("Y's sweep = %v, %v", ran, err)
		}
		l.mu.Lock()
		l.rows["repocket"] = true
		calls = len(l.slugs)
		l.mu.Unlock()
	}}
	if ran, err := x.sweep(context.Background(), sweepID); !ran || err != nil {
		t.Fatalf("X's sweep = %v, %v", ran, err)
	}
	if len(l.slugs) != calls || !l.rows["repocket"] {
		t.Fatalf("X removed %q through its stale view; row %v", l.slugs[calls:], l.rows["repocket"])
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !rec.Done || len(rec.Owed) != 0 {
		t.Fatalf("record %+v", rec)
	}
}

// A run that claimed a carried slug and could not settle it gives the
// claim back in its record, so another process takes the slug on at once.
func TestSweepGivesBackAClaimItDidNotSettle(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.rows["repocket"] = true
	l.slugErr = errors.New("still starting")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	// A minute later this process claims the slug, and the manager fails.
	l.now = l.now.Add(sweepRetry + time.Second)
	calls := len(l.slugs)
	if _, err := l.sweep(); err == nil || len(l.slugs) == calls {
		t.Fatalf("the carried slug never reached the manager: %v", err)
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); len(rec.Owed) != 1 || rec.Owed[0].Lease != "" {
		t.Fatalf("record %+v", rec)
	}
	l.slugErr = nil
	if ran, err := l.process().sweep(context.Background(), sweepID); !ran || err != nil {
		t.Fatalf("the other process's sweep = %v, %v", ran, err)
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); len(rec.Owed) != 0 || l.rows["repocket"] {
		t.Fatalf("record %+v, rows %v", rec, l.rows)
	}
}

// sweepWriteFailures are the record writes a run can lose: the first one it
// makes, or the one after its removals, which owes no slug.
var sweepWriteFailures = []struct {
	name string
	when func(store.SecureVMSweep) bool
}{
	{"its first record write fails", nil},
	{"its record write after the removals fails", func(rec store.SecureVMSweep) bool { return len(rec.Owed) == 0 }},
}

// A process that loses a record write keeps no slug of its own to send to
// the services later. Another process then reads the copy and removes it
// through the services, at once or on its next run, and the user deploys
// the earner again. This process never removes it again: neither the record
// nor this process owes it.
func TestSweepNeverReplaysASlugAnotherProcessSettledFromItsOwnRead(t *testing.T) {
	for _, w := range sweepWriteFailures {
		for _, later := range []bool{false, true} {
			name := w.name
			if later {
				name += ", and the other process settles the slug on its next run"
			}
			t.Run(name, func(t *testing.T) {
				l := newSweepLab(t)
				l.copies = []allow.HostCopy{oursHere}
				l.rows["repocket"] = true
				// 1. The manager and the removal by ID fail, and so does a
				// record write.
				l.slugErr, l.idErr = errors.New("still starting"), errors.New("device busy")
				fs := &failingSweepStore{Store: l.st, fail: 1, when: w.when}
				l.s.store = fs
				if _, err := l.sweep(); err == nil || fs.fail != 0 {
					t.Fatalf("sweep: %v, %d record writes still to fail", err, fs.fail)
				}
				// 2. Another process reads the copy and settles repocket.
				l.idErr = nil
				other := l.process()
				if later {
					// Its manager fails first: the copy goes by ID, and its
					// record owes repocket until its next run.
					if _, err := other.sweep(context.Background(), sweepID); err == nil {
						t.Fatal("no error")
					}
					l.now = l.now.Add(sweepRetry + time.Second)
				}
				l.slugErr = nil
				if ran, err := other.sweep(context.Background(), sweepID); !ran || err != nil {
					t.Fatalf("the other process's sweep = %v, %v", ran, err)
				}
				if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !rec.Done || len(rec.Owed) != 0 || l.rows["repocket"] || len(l.copies) != 0 {
					t.Fatalf("the other process did not settle it: %+v, rows %v, left %+v", rec, l.rows, l.copies)
				}
				// 3. The user deploys repocket again.
				l.rows["repocket"] = true
				calls := len(l.slugs)
				// 4. This process sweeps a minute later.
				l.now = l.now.Add(sweepRetry + time.Second)
				if _, err := l.sweep(); err != nil {
					t.Fatal(err)
				}
				if len(l.slugs) != calls || !l.rows["repocket"] {
					t.Fatalf("the manager removed %q again; row %v", l.slugs[calls:], l.rows["repocket"])
				}
			})
		}
	}
}

// A run that stops because install.json no longer names its install closed
// records what it settled, never as done. When install.json reads closed
// again for the same install, as after one read that failed, no process
// sends that slug to the services again, and the user's later deploy stays.
func TestSweepStoppedByTheGateNeverReplaysWhatItSettled(t *testing.T) {
	for _, w := range sweepWriteFailures {
		t.Run(w.name, func(t *testing.T) {
			l := newSweepLab(t)
			l.copies = []allow.HostCopy{oursHere}
			l.rows["repocket"] = true
			// 1. The manager and the removal by ID fail, and so does a record
			// write.
			l.slugErr, l.idErr = errors.New("still starting"), errors.New("device busy")
			fs := &failingSweepStore{Store: l.st, fail: 1, when: w.when}
			l.s.store = fs
			if _, err := l.sweep(); err == nil || fs.fail != 0 {
				t.Fatalf("sweep: %v, %d record writes still to fail", err, fs.fail)
			}
			// 2. A minute later the manager settles repocket, and install.json
			// reads not closed before the removal by ID of Desktop's copy on
			// another engine.
			l.slugErr, l.idErr = nil, nil
			l.copies = append(l.copies, oursThere)
			l.onSlug = func(string) { l.gateClosed = false }
			l.now = l.now.Add(sweepRetry + time.Second)
			if _, err := l.sweep(); !errors.Is(err, errSweepInstallGone) {
				t.Fatalf("sweep: %v, want the install gone", err)
			}
			if l.rows["repocket"] || !slices.Equal(l.copies, []allow.HostCopy{oursThere}) {
				t.Fatalf("rows %v, left %+v", l.rows, l.copies)
			}
			// 3. install.json reads closed again for the same install, and the
			// user deploys repocket again.
			l.gateClosed, l.onSlug = true, nil
			l.rows["repocket"] = true
			calls := len(l.slugs)
			// 4. A minute later this process sweeps, and so does another one.
			l.now = l.now.Add(sweepRetry + time.Second)
			for _, s := range []*hostCopySweeper{l.s, l.process()} {
				if _, err := s.sweep(context.Background(), sweepID); err != nil {
					t.Fatal(err)
				}
			}
			if len(l.slugs) != calls || !l.rows["repocket"] {
				t.Fatalf("the manager removed %q again; row %v", l.slugs[calls:], l.rows["repocket"])
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !rec.Done || len(rec.Owed) != 0 || len(l.copies) != 0 ||
				!slices.Equal(rec.Removed, []string{oursThere.Name, oursHere.Name}) {
				t.Fatalf("record %+v, left %+v", rec, l.copies)
			}
		})
	}
}

// A run that stops because install.json no longer names its install closed,
// after a copy went by ID while the manager's removal of its slug failed,
// leaves that slug owed in the record. Once install.json reads closed again
// for the same install, a later run settles it, so the deployment row does
// not outlive its copy.
func TestSweepStoppedByTheGateLeavesTheSlugOwed(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere, oursThere}
	l.rows["repocket"] = true
	l.slugErr = errors.New("still starting")
	l.onID = func(id string) {
		if id == oursHere.ID {
			l.gateClosed = false
		}
	}
	if _, err := l.sweep(); !errors.Is(err, errSweepInstallGone) {
		t.Fatalf("sweep: %v, want the install gone", err)
	}
	if !slices.Equal(l.copies, []allow.HostCopy{oursThere}) || !l.rows["repocket"] {
		t.Fatalf("rows %v, left %+v", l.rows, l.copies)
	}
	l.gateClosed, l.onID, l.slugErr = true, nil, nil
	for range 3 {
		l.now = l.now.Add(sweepRetry + time.Second)
		for _, s := range []*hostCopySweeper{l.s, l.process()} {
			if _, err := s.sweep(context.Background(), sweepID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !rec.Done || len(rec.Owed) != 0 || l.rows["repocket"] || len(l.copies) != 0 {
		t.Fatalf("record %+v, rows %v, left %+v", rec, l.rows, l.copies)
	}
}

// A slug whose copy a run reads again stays owed when that run loses a
// record write, even while the record still holds an entry of the slug that
// this process settled before and could not record. Otherwise the next
// write settles that old entry, nothing owes the slug, and its deployment
// row outlives the copy that went by ID.
func TestSweepKeepsOwingASlugReadAgainAfterASettleItCouldNotRecord(t *testing.T) {
	for _, w := range sweepWriteFailures {
		t.Run(w.name, func(t *testing.T) {
			l := newSweepLab(t)
			l.copies = []allow.HostCopy{oursHere}
			l.rows["repocket"] = true
			fs := &failingSweepStore{Store: l.st, when: w.when}
			l.s.store = fs
			// 1. The manager and the removal by ID fail: the record owes
			// repocket.
			l.slugErr, l.idErr = errors.New("still starting"), errors.New("device busy")
			if _, err := l.sweep(); err == nil {
				t.Fatal("no error")
			}
			// 2. A minute later the manager settles repocket, and a record
			// write fails.
			l.slugErr, l.idErr = nil, nil
			l.now = l.now.Add(sweepRetry + time.Second)
			fs.fail = 1
			if _, err := l.sweep(); err == nil || fs.fail != 0 {
				t.Fatalf("sweep: %v, %d record writes still to fail", err, fs.fail)
			}
			// 3. A copy of repocket is there again, and so is its row. The
			// manager fails, the copy goes by ID, and a record write fails.
			l.copies = []allow.HostCopy{oursHere}
			l.rows["repocket"] = true
			l.slugErr = errors.New("still starting")
			l.now = l.now.Add(sweepRetry + time.Second)
			fs.fail = 1
			if _, err := l.sweep(); err == nil || fs.fail != 0 {
				t.Fatalf("sweep: %v, %d record writes still to fail", err, fs.fail)
			}
			// 4. Three rounds with no failure, in this process and another one.
			l.slugErr = nil
			for range 3 {
				l.now = l.now.Add(sweepRetry + time.Second)
				for _, s := range []*hostCopySweeper{l.s, l.process()} {
					if _, err := s.sweep(context.Background(), sweepID); err != nil {
						t.Fatal(err)
					}
				}
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !rec.Done || len(rec.Owed) != 0 || l.rows["repocket"] || len(l.copies) != 0 {
				t.Fatalf("record %+v, rows %v, left %+v", rec, l.rows, l.copies)
			}
		})
	}
}

// A copy of Desktop's on the resolved engine that only the second list
// reads stays for the next run, whose first list reads it: no record owes
// its slug, so a removal by ID now would leave its deployment row behind
// for good.
func TestSweepLeavesACopyOnlyTheSecondListRead(t *testing.T) {
	late := allow.HostCopy{Addr: oursHere.Addr, ID: "h1", Name: "cashpilot-honeygain", Slug: "honeygain", Ours: true}
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.rows["repocket"], l.rows["honeygain"] = true, true
	l.onList = func(n int) {
		if n == 2 {
			l.copies = append(l.copies, late)
		}
	}
	_, _ = l.sweep()
	if !l.rows["honeygain"] {
		t.Fatal("a row went with no copy read")
	}
	l.onList = nil
	for range 2 {
		l.now = l.now.Add(sweepRetry + time.Second)
		if _, err := l.sweep(); err != nil {
			t.Fatal(err)
		}
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !rec.Done || len(rec.Owed) != 0 || l.rows["honeygain"] || l.rows["repocket"] || len(l.copies) != 0 {
		t.Fatalf("record %+v, rows %v, left %+v", rec, l.rows, l.copies)
	}
}

// A sweep still running when Undo finishes and a host deploy follows never
// removes that deploy: before each write and each removal it reads that
// install.json still names this install closed, and stops once it does not.
// Its record then says only what it removed and settled, never done, so
// Changes shows nothing of it.
func TestSweepStopsWhenUndoReopensTheGate(t *testing.T) {
	afterUndo := allow.HostCopy{Addr: "unix:///var/run/docker.sock", ID: "d1", Name: "cashpilot-repocket", Slug: "repocket", Ours: true}
	t.Run("between the lists", func(t *testing.T) {
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.onList = func(n int) {
			if n == 2 {
				l.gateClosed = false
				l.copies = []allow.HostCopy{afterUndo}
			}
		}
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		if len(l.ids) != 0 || !slices.Equal(l.copies, []allow.HostCopy{afterUndo}) {
			t.Fatalf("removed by ID %q after Undo; left %+v", l.ids, l.copies)
		}
		if rec, ok, _ := l.st.GetSecureVMSweep(sweepID); !ok || rec.Done || len(rec.Owed) != 0 || !slices.Equal(rec.Removed, []string{oursHere.Name}) {
			t.Fatalf("record %+v, %v; want what it removed before Undo, not done", rec, ok)
		}
	})
	t.Run("during the first list", func(t *testing.T) {
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.onList = func(n int) {
			if n == 1 {
				l.gateClosed = false
			}
		}
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		if len(l.slugs) != 0 || len(l.ids) != 0 {
			t.Fatalf("removed %q, by ID %q after Undo", l.slugs, l.ids)
		}
		if _, ok, _ := l.st.GetSecureVMSweep(sweepID); ok {
			t.Fatal("a sweep across Undo was recorded")
		}
	})
}

// The manager failing for good does not stop the removal by ID: the copy
// goes now, and the sweep runs again for the rest.
func TestSweepRemovesByIDWhenTheManagerFails(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.slugErr = errors.New("still starting")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if len(l.copies) != 0 || !slices.Equal(l.ids, []string{" a1"}) {
		t.Fatalf("left %+v after %q", l.copies, l.ids)
	}
}

// seen answers the record's lines once there is one, and starts the sweep
// until then.
func TestSweepSeenStartsTheSweep(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	if lines := l.s.seen(sweepID); lines != nil {
		t.Fatalf("lines before any sweep: %q", lines)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		// The run writes the slug it read before it removes it, so the
		// record is there before the run finishes.
		if rec, ok, _ := l.st.GetSecureVMSweep(sweepID); ok && rec.Done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("seen never started the sweep")
		}
		time.Sleep(10 * time.Millisecond)
	}
	want := []string{i18n.T("go.linuxvm.sweptOurs", "names", "cashpilot-repocket")}
	if lines := l.s.seen(sweepID); !slices.Equal(lines, want) {
		t.Fatalf("lines %q, want %q", lines, want)
	}
}

// Two reads at once run one sweep.
func TestSweepOneAtATime(t *testing.T) {
	l := newSweepLab(t)
	if !l.s.claim(sweepID) {
		t.Fatal("the first claim failed")
	}
	l.now = l.now.Add(time.Hour)
	if l.s.claim(sweepID) {
		t.Fatal("a second sweep ran beside the first")
	}
	l.s.release(sweepID)
	if !l.s.claim(sweepID) {
		t.Fatal("no sweep after the first ended")
	}
}

// installEngine counts Install.
type installEngine struct {
	securevm.Engine
	installs int
}

func (e *installEngine) Install(context.Context, securevm.Progress) error {
	e.installs++
	return nil
}

// The binding removes Desktop's own copies and leaves the others. It then
// runs Install again, so the command shows once nothing is left. It records
// no sweep, because no install has run. Without a sweeper it refuses, and a
// removal that fails runs no Install.
func TestSecureVMRemoveHostCopiesBinding(t *testing.T) {
	if _, err := (&App{}).SecureVMRemoveHostCopies(); err == nil {
		t.Fatal("no error without a sweeper")
	}
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere, otherHere}
	e := &installEngine{}
	useSecureVMEngine(t, e)
	a := &App{secureVMSweeper: l.s, ctx: context.Background()}
	removed, err := a.SecureVMRemoveHostCopies()
	if err != nil || !slices.Equal(removed, []string{"cashpilot-repocket"}) {
		t.Fatalf("removed %q, %v", removed, err)
	}
	if len(l.copies) != 1 || l.copies[0] != otherHere {
		t.Fatalf("left %+v", l.copies)
	}
	if e.installs != 1 {
		t.Fatalf("Install ran %d times, want once", e.installs)
	}
	if _, ok, _ := l.st.GetSecureVMSweep(sweepID); ok {
		t.Fatal("the binding's removal recorded a sweep")
	}
	l.copies = []allow.HostCopy{oursHere}
	l.slugErr, l.idErr = errors.New("the engine refused"), errors.New("the engine refused")
	if _, err := a.SecureVMRemoveHostCopies(); err == nil || e.installs != 1 {
		t.Fatalf("a failed removal: %v, %d installs", err, e.installs)
	}
}
