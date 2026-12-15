package services

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/proxies"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// Each test here is a change in one Desktop process (p.b) of a service whose
// lock the other one (p.a) holds, as the window and the --daemon helper do.

var exampleCreds = map[string]string{"TOKEN": "sample-value"}

// dockerOf is m's Docker provider: what a change that holds the lock sends.
func dockerOf(m *Manager) *runtime.DockerProvider {
	return m.providers[defaultRuntimeKind].(*runtime.DockerProvider)
}

// stateOf is the state of container name on the engine, "" when it is gone.
func (p *twoProcesses) stateOf(name string) string {
	c, ok := p.docker.Container(name)
	if !ok {
		return ""
	}
	return c.State
}

// held runs op in p.b while p.a holds the example service's lock, and fails
// unless op waits for it. Then p.a lets go, after during runs while op
// still waits, and op's error is returned.
func (p *twoProcesses) held(t *testing.T, during func(), op func() error) error {
	t.Helper()
	release := sync.OnceFunc(mustLock(t, p.a, "example"))
	t.Cleanup(release)
	var err error
	done, waited := runWaiting(t, func() { err = op() })
	select {
	case <-done:
		t.Fatalf("the change ran while another process held the service (err %v)", err)
	default:
	}
	if !waited() {
		t.Fatal("the change did not wait for the service's lock")
	}
	if during != nil {
		during()
	}
	release()
	<-done
	return err
}

// within fails unless op returns within d, and lets go of what blocks it
// afterwards so the test can end.
func within(t *testing.T, d time.Duration, op func(), unblock func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		op()
	}()
	select {
	case <-done:
	case <-time.After(d):
		unblock()
		<-done
		t.Fatalf("still waiting after %v", d)
	}
}

// Item 1. The other process's deploy has set copy 1 aside and made its
// replacement, which has not started yet. This process starts and recovers
// set-aside copies: it waits for the deploy, and leaves what it made.
func TestASetAsideRecoveryWaitsForTheDeployThatSetItAside(t *testing.T) {
	p := newTwoProcesses(t)
	reached, goOn := make(chan struct{}), make(chan struct{})
	p.docker.BeforeCall("POST /containers/cashpilot-example/start", func() {
		close(reached)
		<-goOn
	})
	deployed := make(chan error, 1)
	go func() {
		_, err := p.a.DeployWith(timeout(t), "example", exampleCreds, DeployOptions{})
		deployed <- err
	}()
	<-reached
	if _, ok := p.docker.Container("cashpilot-example-replaced"); !ok {
		t.Fatal("the deploy did not set copy 1 aside")
	}
	done := runQueued(t, func() { dockerOf(p.b).RecoverSetAside(timeout(t)) })
	select {
	case <-done:
		close(goOn)
		t.Fatal("the recovery ran while the deploy held the service")
	default:
	}
	close(goOn)
	if err := <-deployed; err != nil {
		t.Fatalf("the deploy: %v", err)
	}
	<-done
	p.consistent(t)
	if got := p.stateOf("cashpilot-example"); got != "running" {
		t.Fatalf("the new copy 1 is %q", got)
	}
}

// Item 2. Every change of a proxied copy, and the routed dispatch of Stop,
// Start and Restart, waits for the service's lock another process holds.
func TestProxiedChangesWaitForTheServicesLock(t *testing.T) {
	for _, c := range []struct {
		name   string
		routed bool
		op     func(p *twoProcesses) error
	}{
		{"StartProxied", false, func(p *twoProcesses) error { return p.b.StartProxied(timeout(t), "example", p.proxy) }},
		{"StopProxied", false, func(p *twoProcesses) error { return p.b.StopProxied(timeout(t), "example", p.proxy) }},
		{"ResetProxy", false, func(p *twoProcesses) error {
			if err := p.sa.SetProxiedCopyCapped(slughold.MintForTest("example"), p.proxy, "example", true); err != nil {
				return err
			}
			_, err := p.b.ResetProxy(timeout(t), p.proxy)
			return err
		}},
		{"an automatic restart of the copy", false, func(p *twoProcesses) error {
			return p.b.RestartStuckCopy(timeout(t), "example", 0, p.proxy, time.Now().Add(-time.Minute), "stuck")
		}},
		{"Stop of a routed service", true, func(p *twoProcesses) error { return p.b.Stop(timeout(t), "example") }},
		{"Start of a routed service", true, func(p *twoProcesses) error { return p.b.Start(timeout(t), "example") }},
		{"Restart of a routed service", true, func(p *twoProcesses) error { return p.b.Restart(timeout(t), "example") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newTwoProcesses(t)
			if c.routed {
				if err := p.a.Remove(timeout(t), "example", false, false); err != nil {
					t.Fatal(err)
				}
				if _, err := p.a.DeployRouted(timeout(t), "example", exampleCreds, p.proxy); err != nil {
					t.Fatal(err)
				}
			} else if _, err := p.a.DeployProxied(timeout(t), "example", p.proxy); err != nil {
				t.Fatal(err)
			}
			if err := p.held(t, nil, func() error { return c.op(p) }); err != nil {
				t.Fatalf("after the wait: %v", err)
			}
		})
	}
}

// Item 2. The status read starts an earner whose tunnel is ready, but never
// while another process holds the service: that change may be stopping or
// replacing the copy. The next read, once it is done, starts it.
func TestTheProxiedStatusReadLeavesAServiceAChangeHolds(t *testing.T) {
	p := newTwoProcesses(t)
	if _, err := p.a.DeployProxied(timeout(t), "example", p.proxy); err != nil {
		t.Fatal(err)
	}
	earner := fmt.Sprintf("cashpilot-example-p%d", p.proxy)
	p.docker.SetState(earner, "exited")
	release := sync.OnceFunc(mustLock(t, p.a, "example"))
	t.Cleanup(release)
	if _, err := p.b.ProxyTick(timeout(t)); err != nil {
		t.Fatal(err)
	}
	if got := p.stateOf(earner); got != "exited" {
		t.Fatalf("the earner is %q: the status read started it while another process held the service", got)
	}
	release()
	if _, err := p.b.ProxyTick(timeout(t)); err != nil {
		t.Fatal(err)
	}
	if got := p.stateOf(earner); got != "running" {
		t.Fatalf("the earner is %q once the service was free, want running", got)
	}
}

// Item 2. The tick's own changes of a proxied copy (startDownCopy,
// retryCapStart, stopCappedCopy) never act while another process holds the
// service, and act on the next tick once it is free.
func TestTheProxyTickLeavesAServiceAChangeHolds(t *testing.T) {
	for _, c := range []struct {
		name   string
		set    func(p *twoProcesses) error
		before string // the earner's state set up, and kept while held
		after  string // the earner's state once the tick acts
	}{
		{"a copy whose tunnel went down (startDownCopy)", nil, "exited", "running"},
		{"a copy the cap stopped, after a reset (retryCapStart)", func(p *twoProcesses) error {
			return p.sa.SetProxiedCopyCapped(slughold.MintForTest("example"), p.proxy, "example", true)
		}, "exited", "running"},
		{"a running copy of a capped proxy (stopCappedCopy)", func(p *twoProcesses) error {
			return p.a.patchState(p.proxy, func(s *proxies.State) {
				s.CappedAt, s.CapReason = "2026-11-07T00:00:00Z", "Gate reached its cap"
			})
		}, "running", "exited"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newTwoProcesses(t)
			if _, err := p.a.DeployProxied(timeout(t), "example", p.proxy); err != nil {
				t.Fatal(err)
			}
			earner := fmt.Sprintf("cashpilot-example-p%d", p.proxy)
			tunnel := fmt.Sprintf("cashpilot-tunnel-example-p%d", p.proxy)
			if c.before == "exited" {
				p.docker.SetState(earner, "exited")
				p.docker.SetState(tunnel, "exited")
			}
			if c.set != nil {
				if err := c.set(p); err != nil {
					t.Fatal(err)
				}
			}
			release := sync.OnceFunc(mustLock(t, p.a, "example"))
			t.Cleanup(release)
			if _, err := p.b.ProxyTick(timeout(t)); err != nil {
				t.Fatal(err)
			}
			if got := p.stateOf(earner); got != c.before {
				t.Fatalf("the earner is %q: the tick changed it while another process held the service", got)
			}
			release()
			if _, err := p.b.ProxyTick(timeout(t)); err != nil {
				t.Fatal(err)
			}
			if got := p.stateOf(earner); got != c.after {
				t.Fatalf("the earner is %q once the service was free, want %q", got, c.after)
			}
		})
	}
}

// Item 3. An automatic restart, a checked update and an automatic restart of
// copy 2 read whether the service runs under its lock: a Stop the other
// process makes while they wait is kept.
func TestAutomaticChangesReadTheServiceUnderItsLock(t *testing.T) {
	for _, c := range []struct {
		name, container string
		copies          int
		stop            func(p *twoProcesses) error
		op              func(p *twoProcesses) error
	}{
		{"RestartStuck", "cashpilot-example", 1,
			func(p *twoProcesses) error {
				return dockerOf(p.a).Stop(timeout(t), slughold.MintForTest("example"), "example", 0)
			},
			func(p *twoProcesses) error {
				return p.b.RestartStuck(timeout(t), "example", time.Now().Add(-time.Minute), "stuck")
			}},
		{"a checked update", "cashpilot-example", 1,
			func(p *twoProcesses) error {
				return dockerOf(p.a).Stop(timeout(t), slughold.MintForTest("example"), "example", 0)
			},
			func(p *twoProcesses) error {
				_, err := p.b.DeployWith(timeout(t), "example", exampleCreds, DeployOptions{CheckedAt: time.Now().Add(-time.Minute)})
				if err == nil {
					return errors.New("the update ran on a stopped service")
				}
				return nil
			}},
		{"RestartStuckCopy", "cashpilot-example-2", 2,
			func(p *twoProcesses) error {
				return dockerOf(p.a).StopCopy(timeout(t), slughold.MintForTest("example"), "example", 2, 0)
			},
			func(p *twoProcesses) error {
				return p.b.RestartStuckCopy(timeout(t), "example", 2, 0, time.Now().Add(-time.Minute), "stuck")
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newTwoProcesses(t)
			if c.copies > 1 {
				p.deploy(t, p.a, c.copies)
			}
			if got := p.stateOf(c.container); got != "running" {
				t.Fatalf("%s is %q before the test", c.container, got)
			}
			err := p.held(t, func() {
				if err := c.stop(p); err != nil {
					t.Fatal(err)
				}
			}, func() error { return c.op(p) })
			if err != nil {
				t.Fatal(err)
			}
			if got := p.stateOf(c.container); got != "exited" {
				t.Fatalf("%s is %q: the Stop made while the change waited was undone", c.container, got)
			}
		})
	}
}

// Item 4. A wait for a service's lock ends with its context, in this process
// and across processes.
func TestALockWaitEndsWithItsContext(t *testing.T) {
	p := newTwoProcesses(t)
	for _, c := range []struct {
		name string
		m    *Manager
	}{{"another process", p.b}, {"this process", p.a}} {
		t.Run(c.name, func(t *testing.T) {
			release := sync.OnceFunc(mustLock(t, p.a, "example"))
			defer release()
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			var err error
			within(t, 5*time.Second, func() { err = c.m.Stop(ctx, "example") }, release)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Stop = %v, want the deadline", err)
			}
		})
	}
}

// Item 4. HoldSlugs whose context ends while it waits for one lock lets go
// of the ones it took.
func TestHoldSlugsThatRunsOutOfTimeHoldsNone(t *testing.T) {
	p := newTwoProcesses(t)
	release := sync.OnceFunc(mustLock(t, p.a, "keeper"))
	t.Cleanup(release)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var err error
	within(t, 5*time.Second, func() {
		var done func()
		if _, done, err = p.b.HoldSlugs(ctx, []string{"example", "keeper"}); err == nil {
			done()
		}
	}, release)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("HoldSlugs = %v, want the deadline", err)
	}
	_, free, terr := p.a.Locks().TryLock("example")
	if terr != nil {
		t.Fatalf("example stayed held: %v", terr)
	}
	free()
}

// Item 4. A refresh whose read hangs ends it after refreshTimeout, and lets
// go of the locks it took, so a change of the service does not wait on it.
func TestARefreshThatHangsLetsGoOfItsLocks(t *testing.T) {
	p := newTwoProcesses(t)
	old := refreshTimeout
	refreshTimeout = 300 * time.Millisecond
	t.Cleanup(func() { refreshTimeout = old })
	stuck := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(stuck) })
	t.Cleanup(unblock)
	p.docker.BeforeCall("GET /containers/json", func() { <-stuck })
	within(t, 5*time.Second, func() { _, _ = p.b.Refresh(context.Background()) }, unblock)
	_, free, err := p.a.Locks().TryLock("example")
	if err != nil {
		t.Fatalf("example stayed held after the refresh: %v", err)
	}
	free()
}

// Item 4. HoldDirect never waits for a service's lock: the fence's loop runs
// it. A service another change holds is stopped by the next run.
func TestHoldDirectNeverWaitsForAChange(t *testing.T) {
	p := newTwoProcesses(t)
	t.Setenv(ProxiedOnlyEnv, "1")
	release := sync.OnceFunc(mustLock(t, p.a, "example"))
	t.Cleanup(release)
	var stopped []string
	within(t, 5*time.Second, func() { stopped = p.b.HoldDirect(timeout(t)) }, release)
	if len(stopped) != 0 || p.stateOf("cashpilot-example") != "running" {
		t.Fatalf("stopped %v while another process held the service", stopped)
	}
	release()
	if stopped := p.b.HoldDirect(timeout(t)); len(stopped) != 1 || p.stateOf("cashpilot-example") != "exited" {
		t.Fatalf("the next run stopped %v, the copy is %q", stopped, p.stateOf("cashpilot-example"))
	}
}

// Item 5. The other process removes the service while a refresh here finds
// its lock taken. The refresh after keeps no copy of it: the service is
// tried for its copies here, with no row and nothing listed.
func TestARefreshDropsTheCopiesOfAServiceRemovedElsewhere(t *testing.T) {
	p := newTwoProcesses(t)
	p.deploy(t, p.a, 2)
	if _, err := p.b.Refresh(timeout(t)); err != nil {
		t.Fatal(err)
	}
	if len(p.b.Copies()["example"]) != 1 {
		t.Fatalf("copies before: %+v", p.b.Copies())
	}
	release := sync.OnceFunc(mustLock(t, p.a, "example"))
	t.Cleanup(release)
	// The removal, under the lock p.a holds.
	if err := dockerOf(p.a).RemoveCopy(timeout(t), slughold.MintForTest("example"), "example", 2, 0, nil); err != nil {
		t.Fatal(err)
	}
	if err := dockerOf(p.a).Remove(timeout(t), slughold.MintForTest("example"), "example", runtime.RemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := p.sa.DeleteDeployment("example"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.b.Refresh(timeout(t)); err != nil {
		t.Fatal(err)
	}
	release()
	if _, err := p.b.Refresh(timeout(t)); err != nil {
		t.Fatal(err)
	}
	if copies := p.b.Copies()["example"]; len(copies) != 0 {
		t.Fatalf("the refresh kept copies of a removed service: %+v", copies)
	}
}

// The token: a change given no token, another service's, or one released
// fails loudly in a test binary.
func TestAChangeWithoutItsServicesLockPanics(t *testing.T) {
	p := newTwoProcesses(t)
	h, release, err := p.a.lockSlug(timeout(t), "keeper")
	if err != nil {
		t.Fatal(err)
	}
	for name, h := range map[string]HeldSlug{"no token": {}, "another service's": h} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("the change ran")
				}
			}()
			_ = p.a.stop(timeout(t), h, "example")
		})
	}
	release()
	t.Run("released", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("the change ran")
			}
		}()
		_ = p.a.stop(timeout(t), h, "keeper")
	})
	t.Run("another Locker's", func(t *testing.T) {
		h, release, err := p.b.lockSlug(timeout(t), "example")
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		defer func() {
			if recover() == nil {
				t.Fatal("the change ran")
			}
		}()
		_ = p.a.stop(timeout(t), h, "example")
	})
}

// failedStartsNow is a failedStartProvider whose list a test changes while a
// pass waits: what Docker reports once another process changed the container.
type failedStartsNow struct {
	*failedStartProvider
	now atomic.Pointer[[]runtime.FailedStart]
}

func (f *failedStartsNow) FailedStarts(context.Context) ([]runtime.FailedStart, error) {
	return *f.now.Load(), nil
}

// StartFailedStarts reads its list before it takes a service's lock. Another
// process holds the lock meanwhile, starts the earner and the owner stops it
// there: Docker no longer reports it as a failed start. The pass reads it
// again under the lock and leaves it stopped.
func TestAFailedStartStoppedElsewhereStaysStopped(t *testing.T) {
	withStartRetryClock(t)
	dir, st := newTestStoreInDir(t)
	other, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	p := &failedStartsNow{failedStartProvider: &failedStartProvider{fakeProvider: &fakeProvider{}}}
	listed := []runtime.FailedStart{{ID: "a", Name: "cashpilot-example", Slug: "example", Instance: 1, Error: goferError}}
	p.now.Store(&listed)
	m := NewManager(p, newTestCatalog(t), st)
	elsewhere := NewManager(&fakeProvider{}, newTestCatalog(t), other)
	release := sync.OnceFunc(mustLock(t, elsewhere, "example"))
	t.Cleanup(release)
	var started []string
	done, waited := runWaiting(t, func() { started = m.StartFailedStarts(timeout(t)) })
	if !waited() {
		<-done
		t.Fatalf("the pass did not wait for the service's lock; started %v", started)
	}
	none := []runtime.FailedStart{}
	p.now.Store(&none) // started, then stopped by its owner, in the other process
	release()
	<-done
	if len(started) != 0 || len(p.starts) != 0 {
		t.Fatalf("started %v (starts %v): the stop the other process made was undone", started, p.starts)
	}
}
