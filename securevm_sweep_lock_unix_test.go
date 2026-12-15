//go:build !windows

package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// Codex finding 1: another Desktop process on the same data folder deploys
// a service again while the sweep removes it, after the sweep's first list
// read the old deploy. That deploy waits for the sweep, so the sweep's second
// list never finds its container and takes it by ID: the new deploy stays,
// with its row.
func TestSweepNeverTakesADeployMadeWhileItRuns(t *testing.T) {
	sock := sweepSocketEnv(t)
	d := sweepSocketEngine(t, sock, "engine-a")
	dir := t.TempDir()
	open := func() *services.Manager {
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		cat, err := catalog.LoadEmbedded(serviceFiles)
		if err != nil {
			t.Fatal(err)
		}
		return services.NewManager(runtime.NewDockerProvider(), cat, st)
	}
	m, other := open(), open()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	creds := map[string]string{"RP_EMAIL": "someone@example.com", "RP_API_KEY": "0123abcd-0123-4abc-8abc-0123456789ab"}
	deploy := func(m *services.Manager) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := m.DeployWith(ctx, "repocket", creds, services.DeployOptions{})
		return err
	}
	if err := deploy(m); err != nil {
		t.Fatalf("the first deploy: %v", err)
	}
	var done <-chan struct{}
	var deployErr error
	removeSlug := func(ctx context.Context, slug string, ref allow.EngineRef, gen string) error {
		err := m.RemoveOnEngine(ctx, slug, ref, gen)
		if done == nil {
			done = sweepQueued(t, func() { deployErr = deploy(other) })
		}
		return err
	}
	s := newHostCopySweeper(runtime.ListHostCopies, removeSlug, runtime.RemoveHostCopy, st)
	s.resolved = runtime.ResolvedEngine
	s.canon = runtime.CanonicalEngine
	sweepHold(s, m)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run, err := s.removeOurs(ctx, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if done == nil {
		t.Fatal("the other deploy never ran")
	}
	<-done
	if deployErr != nil {
		t.Fatalf("the other process's deploy: %v", deployErr)
	}
	dep, ok, err := st.GetDeployment("repocket")
	if err != nil || !ok {
		t.Fatalf("the new deploy's row: %v, %v", ok, err)
	}
	if c, ok := d.Container("cashpilot-repocket"); !ok || c.ID != dep.ContainerID || c.State != "running" {
		t.Fatalf("the new deploy's container: %+v, %v; row names %q; the sweep removed %q", c, ok, dep.ContainerID, run.removed)
	}
}

// A copy of Desktop's of a service whose lock the sweep does not hold, made
// after the list that named the services, is left to the next run, and the
// run is not done: the sweep takes nothing it did not lock first.
func TestSweepLeavesACopyOfAServiceItDidNotLock(t *testing.T) {
	sock := sweepSocketEnv(t)
	d := sweepSocketEngine(t, sock, "engine-a")
	st, m := sweepSocketStore(t)
	d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", State: "running",
		Labels: map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: "repocket"}})
	late := ""
	hold := m.HoldSlugs
	s := newHostCopySweeper(runtime.ListHostCopies, m.RemoveOnEngine, runtime.RemoveHostCopy, st)
	s.resolved = runtime.ResolvedEngine
	s.canon = runtime.CanonicalEngine
	s.hold = func(ctx context.Context, slugs []string) (context.Context, func(), error) {
		// Made once the services are named and before their locks are taken.
		late = d.Seed(harness.Container{Name: "cashpilot-earnfm", Image: "earnfm/earnfm-client:1.0.0", State: "running",
			Labels: map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: "earnfm"}})
		return hold(ctx, slugs)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run, err := s.removeOurs(ctx, nil, nil, nil, nil)
	if !errors.Is(err, errSweepCopyLate) {
		t.Fatalf("sweep = %v, want the late copy left to the next run", err)
	}
	if c, ok := d.Container("cashpilot-earnfm"); !ok || c.ID != late {
		t.Fatalf("the late copy: %+v, %v; removed %q", c, ok, run.removed)
	}
	if _, ok := d.Container("cashpilot-repocket"); ok {
		t.Fatal("the locked service's copy stayed")
	}
}

// Item 4. A sweep whose deadline comes while it waits for a service another
// process holds ends then, holding none of the locks it took.
func TestASweepEndsAtItsDeadlineWhileALockIsHeld(t *testing.T) {
	dir := t.TempDir()
	open := func() *services.Manager {
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		cat, err := catalog.LoadEmbedded(serviceFiles)
		if err != nil {
			t.Fatal(err)
		}
		return services.NewManager(runtime.NewDockerProvider(), cat, st)
	}
	m, other := open(), open()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	_, release, err := other.HoldSlugs(context.Background(), []string{"repocket"})
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(release)
	defer release()
	s := &hostCopySweeper{
		list: func(context.Context) (allow.Scan, error) {
			return allow.Scan{Copies: []allow.HostCopy{{Ours: true, Owner: "repocket", Slug: "repocket", ID: "c1", Name: "cashpilot-repocket"}, {Ours: true, Owner: "honeygain", Slug: "honeygain", ID: "c2", Name: "cashpilot-honeygain"}}}, nil
		},
		// A sweep that outlives its deadline goes on to these: they remove nothing.
		removeID:   func(context.Context, allow.HostCopy) error { return nil },
		removeSlug: func(context.Context, string, allow.EngineRef, string) error { return nil },
		store:      st,
		now:        time.Now,
	}
	sweepHold(s, m)
	// The sweep's context ends only once the sweep is seen waiting for
	// repocket, after it took honeygain (locks go in sorted order), so the
	// test always exercises the release of a lock already taken.
	waiting := make(chan struct{}, 1)
	t.Cleanup(services.SetLockWaitedForTest(func(slug string) {
		if slug != "repocket" {
			return
		}
		select {
		case waiting <- struct{}{}:
		default:
		}
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := sweepOnce(ctx, s)
		done <- err
	}()
	select {
	case <-waiting:
	case err := <-done:
		t.Fatalf("the sweep returned (%v) before it waited for repocket", err)
	case <-time.After(5 * time.Second): // a watchdog only
		release()
		<-done
		t.Fatal("the sweep never waited for repocket")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the sweep = %v, want its context's end", err)
		}
	case <-time.After(5 * time.Second): // a watchdog only
		release()
		<-done
		t.Fatal("the sweep waited past the end of its context")
	}
	freeCtx, freeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer freeCancel()
	_, free, err := m.HoldSlugs(freeCtx, []string{"honeygain"})
	if err != nil {
		t.Fatalf("honeygain stayed held: %v", err)
	}
	free()
}
