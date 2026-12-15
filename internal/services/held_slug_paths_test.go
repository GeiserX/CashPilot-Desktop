package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// heldExample takes example's lock on m for a test that calls a function
// which needs it held.
func heldExample(t *testing.T, m *Manager) HeldSlug {
	t.Helper()
	h, release, err := m.Locks().TryLock("example")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return h
}

// releaseCappedCopy reads the proxy and the copy's record again under the
// lock and starts only a copy the cap still holds stopped.
func TestReleaseCappedCopyRereadsUnderTheLock(t *testing.T) {
	m, p, st, id, k := tripSetup(t, "1")
	ctx := context.Background()
	h := heldExample(t, m)
	prx, err := m.proxier()
	if err != nil {
		t.Fatal(err)
	}
	p.starts = nil

	if err := m.releaseCappedCopy(ctx, h, prx, id+99, "example", ""); err == nil || errors.Is(err, errNotCapStopped) {
		t.Fatalf("a proxy that is gone = %v, want its read error", err)
	}
	// Not marked by the cap: left alone.
	if err := m.releaseCappedCopy(ctx, h, prx, id, "example", ""); !errors.Is(err, errNotCapStopped) {
		t.Fatalf("an unmarked copy = %v", err)
	}
	if err := st.SetProxiedCopyCapped(slughold.MintForTest("example"), id, "example", true); err != nil {
		t.Fatal(err)
	}
	// The cap came back: left alone, mark kept.
	_, s, err := m.loadProxy(id)
	if err != nil {
		t.Fatal(err)
	}
	s.CappedAt = time.Now().UTC().Format(time.RFC3339)
	if err := m.saveState(id, s); err != nil {
		t.Fatal(err)
	}
	if err := m.releaseCappedCopy(ctx, h, prx, id, "example", ""); !errors.Is(err, errNotCapStopped) {
		t.Fatalf("a capped proxy = %v", err)
	}
	if len(p.starts) != 0 {
		t.Fatalf("started while not releasable: %v", p.starts)
	}
	s.CappedAt = ""
	if err := m.saveState(id, s); err != nil {
		t.Fatal(err)
	}
	// Its tunnel tripped on the start: the trip is recorded, the start fails.
	p.tripped = map[string]bool{k: true}
	if err := m.releaseCappedCopy(ctx, h, prx, id, "example", ""); err == nil {
		t.Fatal("a tripped start reported success")
	}
	if r := record(t, st, id); !r.Tripped {
		t.Fatalf("the trip was not recorded: %+v", r)
	}
	// A tripped copy is no longer the cap's to start.
	if err := m.releaseCappedCopy(ctx, h, prx, id, "example", ""); !errors.Is(err, errNotCapStopped) {
		t.Fatalf("a tripped copy = %v", err)
	}
}

// A release without waiting leaves a service whose lock is taken marked, for
// the tick's next pass; one whose copy is no longer releasable is skipped.
func TestReleaseCappedSkipsBusyAndNoLongerCappedCopies(t *testing.T) {
	m, p, st, id, _ := tripSetup(t, "1")
	ctx := context.Background()
	if err := st.SetProxiedCopyCapped(slughold.MintForTest("example"), id, "example", true); err != nil {
		t.Fatal(err)
	}
	d, s, err := m.loadProxy(id)
	if err != nil {
		t.Fatal(err)
	}
	p.starts = nil
	h, release, err := m.Locks().TryLock("example")
	if err != nil {
		t.Fatal(err)
	}
	_ = h
	started, err := m.releaseCapped(ctx, id, d, false)
	release()
	if err != nil || len(started) != 0 || len(p.starts) != 0 {
		t.Fatalf("a busy service: started=%v err=%v starts=%v", started, err, p.starts)
	}
	if r := record(t, st, id); !r.StoppedByCap {
		t.Fatal("a busy service lost its cap mark")
	}
	s.CappedAt = time.Now().UTC().Format(time.RFC3339)
	if err := m.saveState(id, s); err != nil {
		t.Fatal(err)
	}
	started, err = m.releaseCapped(ctx, id, d, true)
	if err != nil || len(started) != 0 || len(p.starts) != 0 {
		t.Fatalf("a capped proxy: started=%v err=%v starts=%v", started, err, p.starts)
	}
	if r := record(t, st, id); !r.StoppedByCap {
		t.Fatal("a still-capped copy lost its mark")
	}
}

// clearCapMark keeps the mark of a proxy it cannot read, and copyRecord tells
// a missing record from a failed read.
func TestCapMarkAndCopyRecordEdges(t *testing.T) {
	m, p, st, id, _ := tripSetup(t, "1")
	h := heldExample(t, m)
	if err := st.SetProxiedCopyCapped(slughold.MintForTest("example"), id, "example", true); err != nil {
		t.Fatal(err)
	}
	m.clearCapMark(context.Background(), h, p, id+99, "example")
	if r := record(t, st, id); !r.StoppedByCap {
		t.Fatal("the mark went though the proxy could not be read")
	}
	if _, ok, err := m.copyRecord(id, "absent"); ok || err != nil {
		t.Fatalf("a missing record = %v %v", ok, err)
	}
	_ = st.Close()
	if _, ok, err := m.copyRecord(id, "example"); ok || err == nil {
		t.Fatalf("a failed read = %v %v, want its error", ok, err)
	}
}

// Every entry point that changes a service refuses at once, touching
// nothing, when its context ends before the service's lock is taken.
func TestEntryPointsRefuseWithoutTheirLock(t *testing.T) {
	m, p, _, id, _ := tripSetup(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.starts, p.stops = nil, nil
	ops := map[string]func() error{
		"Remove":                  func() error { return m.Remove(ctx, "example", false, false) },
		"StopProxied":             func() error { return m.StopProxied(ctx, "example", id) },
		"StartProxied":            func() error { return m.StartProxied(ctx, "example", id) },
		"RestartStuck":            func() error { return m.RestartStuck(ctx, "example", time.Now(), "stuck") },
		"RestartStuckCopy(proxy)": func() error { return m.RestartStuckCopy(ctx, "example", 1, id, time.Now(), "stuck") },
		"DiscardRestore":          func() error { return m.DiscardRestore(ctx, "example") },
		"HoldSlugs": func() error {
			_, release, err := m.HoldSlugs(ctx, []string{"example"})
			release()
			return err
		},
	}
	for name, op := range ops {
		if err := op(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s = %v, want the context's end", name, err)
		}
	}
	if len(p.starts) != 0 || len(p.stops) != 0 || len(p.removed) != 0 {
		t.Fatalf("a refused change reached the runtime: starts=%v stops=%v removed=%v", p.starts, p.stops, p.removed)
	}
}
