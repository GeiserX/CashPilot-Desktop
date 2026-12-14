package services

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// A context from HoldSlugs carries its tokens: a change of a slug it holds
// uses that token and takes no lock, any other slug is locked as usual.
func TestHoldSlugsContextCarriesItsTokens(t *testing.T) {
	m := NewManager(&fakeProvider{}, newTestCatalog(t), newTestStore(t))
	ctx, release, err := m.HoldSlugs(context.Background(), []string{"example"})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	held := func(ctx context.Context) []string {
		tokens, _ := ctx.Value(heldSlugs{m}).(map[string]HeldSlug)
		return slices.Sorted(maps.Keys(tokens))
	}
	if got := held(ctx); !slices.Equal(got, []string{"example"}) {
		t.Fatalf("the context holds %v", got)
	}
	if got := held(context.Background()); len(got) != 0 {
		t.Fatalf("a plain context holds %v", got)
	}
	// example is held, so a lock of it would wait for ever; the carried token
	// comes back at once.
	_, h, rel, err := m.lockUnlessHeld(ctx, "example")
	if err != nil || h.Slug() != "example" {
		t.Fatalf("the carried token = %v %v", h.Slug(), err)
	}
	rel()
	if _, _, err := m.Locks().TryLock("example"); !slughold.Busy(err) {
		t.Fatalf("the no-op release freed the held lock: %v", err)
	}
	_, h2, rel2, err := m.lockUnlessHeld(ctx, "other")
	if err != nil || h2.Slug() != "other" {
		t.Fatalf("a slug the context does not hold = %v %v", h2.Slug(), err)
	}
	rel2()
}

// A copy change on a runtime that runs a service once fails under the lock
// as well, without a start or stop.
func TestCopyChangesUnderTheLockNeedACopyRuntime(t *testing.T) {
	m := NewManager(&fakeProvider{}, newTestCatalog(t), newTestStore(t))
	h := heldExample(t, m)
	if err := m.stopCopy(context.Background(), h, "example", 2); err == nil {
		t.Fatal("stopCopy on a runtime with no copies succeeded")
	}
	if err := m.startCopy(context.Background(), h, "example", 2); err == nil {
		t.Fatal("startCopy on a runtime with no copies succeeded")
	}
}

// A failed start retry whose lock cannot be taken starts nothing and uses up
// no interval; a routed service or one moved to another runtime is not the
// container's to start.
func TestStartFailedStartsLeavesWhatItMayNotStart(t *testing.T) {
	withStartRetryClock(t)
	fs := runtime.FailedStart{ID: "a", Name: "cashpilot-example", Slug: "example", Instance: 1, Error: goferError}
	m, p := newFailedStartRig(t, fs)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := m.StartFailedStarts(ctx); len(got) != 0 || len(p.starts) != 0 {
		t.Fatalf("started without the lock: %v %v", got, p.starts)
	}
	if got := m.StartFailedStarts(context.Background()); len(got) != 1 {
		t.Fatalf("the refused pass used up the interval: %v", got)
	}

	m2, p2 := newFailedStartRig(t, fs)
	h := heldExample(t, m2)
	if err := m2.retryFailedStart(context.Background(), h, fs, &fakeProvider{}, func() { t.Fatal("tried a container of another runtime") }); !errors.Is(err, errNoLongerFailed) {
		t.Fatalf("another runtime = %v", err)
	}
	if err := m2.retryFailedStart(context.Background(), h, fs, p2, func() {}); err != nil {
		t.Fatalf("its own runtime = %v", err)
	}
	if len(p2.starts) != 1 {
		t.Fatalf("starts = %v", p2.starts)
	}
	m3 := NewManager(&fakeProvider{}, newTestCatalog(t), newTestStore(t))
	h3 := heldExample(t, m3)
	if err := m3.retryFailedStart(context.Background(), h3, fs, m3.providerForSlug("example"), func() { t.Fatal("tried with no lister") }); !errors.Is(err, errNoLongerFailed) {
		t.Fatalf("a runtime that lists no failed starts = %v", err)
	}
}

// RestartStuckCopy refuses a copy number no copy has, and one whose lock its
// context gave up on, before any restart.
func TestRestartStuckCopyRefusals(t *testing.T) {
	m, p := newFailedStartRig(t)
	if err := m.RestartStuckCopy(context.Background(), "example", 1, 0, time.Now(), "stuck"); err == nil {
		t.Fatal("copy 1 is the service, not a copy")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.RestartStuckCopy(ctx, "example", 2, 0, time.Now(), "stuck"); !errors.Is(err, context.Canceled) {
		t.Fatalf("an ended context = %v", err)
	}
	if len(p.starts) != 0 {
		t.Fatalf("starts = %v", p.starts)
	}
}

// DeleteProxy keeps a proxy a copy still runs through.
func TestDeleteProxyKeepsAProxyInUse(t *testing.T) {
	m, _, st, id, _ := tripSetup(t, "")
	if err := m.DeleteProxy(id); err == nil {
		t.Fatal("a proxy in use was deleted")
	}
	if _, found, _ := st.GetProxy(id); !found {
		t.Fatal("the proxy is gone")
	}
}
