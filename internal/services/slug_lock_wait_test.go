package services

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
)

// CASHPILOT_PROXIED_ONLY's stop never waits for a service another change
// holds, so the pass ends and the fence's guard runs after it. The busy
// service is left as it is, with no stop recorded, and the next pass, once
// the lock is free, stops it.
func TestHoldDirectNeverWaitsForAServiceAnotherChangeHolds(t *testing.T) {
	p := newTwoProcesses(t)
	p.deploy(t, p.a, 2)
	t.Setenv(ProxiedOnlyEnv, "true")
	before, _, _ := p.sa.GetDeployment("example")
	checked := time.Now()
	release := sync.OnceFunc(mustLock(t, p.b, "example"))
	t.Cleanup(release)
	got := make(chan []string, 1)
	go func() { got <- p.a.HoldDirect(context.Background()) }()
	select {
	case stopped := <-got:
		if len(stopped) != 0 {
			t.Fatalf("stopped %q while another change held the service", stopped)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("HoldDirect waits for the lock another change holds, so the fence's guard never runs")
	}
	for _, name := range []string{"cashpilot-example", "cashpilot-example-2"} {
		if c, ok := p.docker.Container(name); !ok || c.State != "running" {
			t.Fatalf("%s: %+v, %v; want it left running", name, c, ok)
		}
	}
	if dep, _, _ := p.sa.GetDeployment("example"); dep.Status != before.Status {
		t.Fatalf("the row says %q, was %q", dep.Status, before.Status)
	}
	if p.a.stops.since(copyStopKey("example", 2), checked) {
		t.Fatal("a stop of copy 2 was recorded")
	}
	release()
	stopped := p.a.HoldDirect(context.Background())
	slices.Sort(stopped)
	if !slices.Equal(stopped, []string{"example", "example-2"}) {
		t.Fatalf("the next pass stopped %q", stopped)
	}
	for _, name := range []string{"cashpilot-example", "cashpilot-example-2"} {
		if c, ok := p.docker.Container(name); !ok || c.State == "running" {
			t.Fatalf("%s: %+v, %v; want it stopped", name, c, ok)
		}
	}
}

// Two slugs never share a lock file: a slug whose name looks like an encoded
// one is encoded too, so a holder of both never waits for itself.
func TestTwoSlugsNeverShareALockFile(t *testing.T) {
	_, st := newTestStoreInDir(t)
	m := NewManager(runtime.NewDockerProvider(), newRemovalCatalog(t), st)
	slugs := []string{"ab", "AB", "x-4142", "x-ab", "x-782d6162", "custom-example"}
	paths := map[string]string{}
	for _, slug := range slugs {
		path := m.slugLockPath(slug)
		if other, ok := paths[path]; ok {
			t.Fatalf("%q and %q share %s", other, slug, path)
		}
		paths[path] = slug
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, release, err := m.HoldSlugs(ctx, slugs)
	if err != nil {
		t.Fatalf("HoldSlugs over all of them: %v", err)
	}
	release()
}

// HoldSlugs stops waiting once its context ends, with ctx.Err(), and the
// locks it took before are free again: whether another process or this one
// holds the lock it waits for.
func TestHoldSlugsStopsWaitingWhenItsContextEnds(t *testing.T) {
	for _, c := range []struct {
		name   string
		holder func(p *twoProcesses) *Manager
	}{
		{"another process holds it", func(p *twoProcesses) *Manager { return p.b }},
		{"this process holds it", func(p *twoProcesses) *Manager { return p.a }},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newTwoProcesses(t)
			release := sync.OnceFunc(mustLock(t, c.holder(p), "keeper"))
			t.Cleanup(release)
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				// example comes first in sorted order, so it is taken before
				// the wait for keeper.
				_, held, err := p.a.HoldSlugs(ctx, []string{"keeper", "example"})
				if err == nil {
					held()
				}
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("HoldSlugs = %v, want the context's end", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("HoldSlugs kept waiting after its context ended")
			}
			for _, m := range []*Manager{p.a, p.b} {
				free, err := m.lockSlug(context.Background(), "example", false)
				if err != nil {
					t.Fatalf("example stayed held: %v", err)
				}
				free()
			}
		})
	}
}
