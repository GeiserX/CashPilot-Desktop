package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/proxies"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// Each test here is a decision the proxy tick in one Desktop process (p.b)
// makes from its read, and a change the other one (p.a) makes after that read
// and before the tick takes the service's lock. The tick acts on the copy as
// it is under the lock (readCopyNow), so the other change wins.

// proxiedCopy is p's copy of the example service through p.proxy.
func (p *twoProcesses) proxiedCopy(t *testing.T) (earner, tunnel string) {
	t.Helper()
	if _, err := p.a.DeployProxied(timeout(t), "example", p.proxy); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("cashpilot-example-p%d", p.proxy), fmt.Sprintf("cashpilot-tunnel-example-p%d", p.proxy)
}

// record is the example copy's row as p.sb reads it now.
func (p *twoProcesses) record(t *testing.T) store.ProxiedCopy {
	t.Helper()
	records, err := p.sb.ListProxiedCopies(p.proxy)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if r.Slug == "example" {
			return r
		}
	}
	t.Fatal("the example copy has no record")
	return store.ProxiedCopy{}
}

// trip makes the copy's tunnel watchdog stop it, as cp-watch does.
func (p *twoProcesses) trip(earner, tunnel string) {
	p.docker.SetExited(tunnel, runtime.TripExit)
	p.docker.SetState(earner, "exited")
}

// beforeTickHold makes f run once, right before the tick tries the example
// service's lock for change, and fails the test if it never ran.
func beforeTickHold(t *testing.T, change string, f func()) {
	t.Helper()
	prev := tickBeforeHold
	var once sync.Once
	ran := false
	tickBeforeHold = func(c, slug string) {
		if c == change && slug == "example" {
			once.Do(func() { ran = true; f() })
		}
	}
	t.Cleanup(func() {
		tickBeforeHold = prev
		if !ran {
			t.Errorf("the tick never tried the lock for %s", change)
		}
	})
}

// B2 item 2. A tripped copy is recorded as tripped under its service's lock,
// never while another change holds it: the tick does not wait, and the next
// tick, once the service is free, records it.
func TestATripIsRecordedOnlyUnderItsServicesLock(t *testing.T) {
	p := newTwoProcesses(t)
	p.trip(p.proxiedCopy(t))
	release := sync.OnceFunc(mustLock(t, p.a, "example"))
	t.Cleanup(release)
	within(t, 10*time.Second, func() {
		if _, err := p.b.ProxyTick(timeout(t)); err != nil {
			t.Error(err)
		}
	}, release)
	if p.record(t).Tripped {
		t.Fatal("the trip was recorded while another process held the service")
	}
	release()
	if _, err := p.b.ProxyTick(timeout(t)); err != nil {
		t.Fatal(err)
	}
	if !p.record(t).Tripped {
		t.Fatal("the trip was never recorded once the service was free")
	}
}

// B2 item 2. The tick read the copy tripped. Before it took the lock, the
// owner started it again in the other process, which clears the trip. The
// tick must not record the trip it saw: that mark would keep the copy from
// ever coming back on its own.
func TestATripTheOwnerClearedSinceTheReadIsNotRecorded(t *testing.T) {
	p := newTwoProcesses(t)
	earner, tunnel := p.proxiedCopy(t)
	p.trip(earner, tunnel)
	beforeTickHold(t, "trip", func() {
		if err := p.a.StartProxied(timeout(t), "example", p.proxy); err != nil {
			t.Errorf("the owner's Start: %v", err)
		}
	})
	if _, err := p.b.ProxyTick(timeout(t)); err != nil {
		t.Fatal(err)
	}
	if p.record(t).Tripped {
		t.Fatal("the tick recorded a trip the owner's Start had cleared")
	}
	if got := p.stateOf(earner); got != "running" {
		t.Fatalf("the earner is %q, want it running after the owner's Start", got)
	}
}

// B2 item 3. The cap's mark of a copy that runs is cleared, but the tick read
// it running before it crashed: under the lock it is down, so the mark stays
// and the next pass starts it as the cap's.
func TestACapMarkOfACopyThatStoppedSinceTheReadStays(t *testing.T) {
	p := newTwoProcesses(t)
	earner, tunnel := p.proxiedCopy(t)
	if err := p.sa.SetProxiedCopyCapped(slughold.MintForTest("example"), p.proxy, "example", true); err != nil {
		t.Fatal(err)
	}
	beforeTickHold(t, "clear", func() {
		p.docker.SetState(earner, "exited")
		p.docker.SetState(tunnel, "exited")
	})
	if _, err := p.b.ProxyTick(timeout(t)); err != nil {
		t.Fatal(err)
	}
	if !p.record(t).StoppedByCap {
		t.Fatal("the tick cleared the cap's mark of a copy that is down")
	}
}

// B2 item 3. The tick read the proxy at its cap and the copy running. Before
// it took the lock, a reset in the other process lifted the cap. The copy is
// left running: never stopped, and never stopped and started again.
func TestACapLiftedSinceTheReadStopsNothing(t *testing.T) {
	p := newTwoProcesses(t)
	earner, tunnel := p.proxiedCopy(t)
	if err := p.a.patchState(p.proxy, func(s *proxies.State) {
		s.CappedAt, s.CapReason = "2026-11-07T00:00:00Z", "Gate reached its cap"
	}); err != nil {
		t.Fatal(err)
	}
	beforeTickHold(t, "cap-stop", func() {
		if err := p.a.patchState(p.proxy, func(s *proxies.State) { s.CappedAt, s.CapReason = "", "" }); err != nil {
			t.Error(err)
		}
		p.docker.ResetCalls()
	})
	if _, err := p.b.ProxyTick(timeout(t)); err != nil {
		t.Fatal(err)
	}
	for _, c := range p.docker.Calls() {
		if strings.HasSuffix(c, "/stop") && (strings.Contains(c, earner) || strings.Contains(c, tunnel) || strings.Contains(c, "/containers/ctr")) {
			t.Fatalf("the tick stopped the copy of a proxy no longer at its cap: %v", p.docker.Calls())
		}
	}
	if got := p.stateOf(earner); got != "running" {
		t.Fatalf("the earner is %q, want it left running", got)
	}
}

// B2 item 3. In one pass the cap retry starts a copy the cap stopped. The
// same pass then looks at the copies it read down before the retry: the copy
// runs now, so it is not started again, which would restart it.
func TestACopyTheCapRetryStartedIsNotStartedAgainInTheSamePass(t *testing.T) {
	p := newTwoProcesses(t)
	earner, tunnel := p.proxiedCopy(t)
	if err := p.sa.SetProxiedCopyCapped(slughold.MintForTest("example"), p.proxy, "example", true); err != nil {
		t.Fatal(err)
	}
	p.docker.SetState(earner, "exited")
	p.docker.SetState(tunnel, "exited")
	p.docker.ResetCalls()
	if _, err := p.b.ProxyTick(timeout(t)); err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, c := range p.docker.Calls() {
		for _, name := range []string{earner, tunnel} {
			for _, action := range []string{"start", "stop", "restart"} {
				if c == "POST /containers/"+name+"/"+action {
					count[name+" "+action]++
				}
			}
		}
	}
	want := map[string]int{earner + " start": 1, tunnel + " start": 1}
	if fmt.Sprint(count) != fmt.Sprint(want) {
		t.Fatalf("the pass made %v, want only the retry's start %v: %v", count, want, p.docker.Calls())
	}
	if got := p.stateOf(earner); got != "running" {
		t.Fatalf("the earner is %q after the retry, want running", got)
	}
}

// B2 item 5. A checked update holds the automatic restarts' stop lock for
// its whole deploy. A Stop with a deadline waits for that lock only until its
// deadline, and fails with it, as it does for the service's own lock.
func TestAStopWaitsForACheckedUpdateOnlyUntilItsDeadline(t *testing.T) {
	p := newTwoProcesses(t)
	entered, proceed := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(unblock)
	p.docker.BeforeCall("POST /containers/create", func() {
		close(entered)
		<-proceed
	})
	updated := make(chan error, 1)
	go func() {
		_, err := p.a.DeployWith(timeout(t), "example", exampleCreds, DeployOptions{CheckedAt: time.Now()})
		updated <- err
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the checked update never reached its deploy")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	var err error
	within(t, 5*time.Second, func() { err = p.a.Stop(ctx, "example") }, unblock)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop = %v, want its deadline", err)
	}
	unblock()
	if err := <-updated; err != nil {
		t.Fatalf("the checked update: %v", err)
	}
	if got := p.stateOf("cashpilot-example"); got != "running" {
		t.Fatalf("the service is %q: the Stop that gave up must change nothing", got)
	}
}

// B2 item 6. A refresh where Docker's list fails (it timed out) and the
// native runtime lists one service must not take Docker's rows for gone: the
// failed list says nothing about them. Since #564 a failed list aborts the
// whole refresh, so every row stays and the failure is reported.
func TestARefreshKeepsTheRowsOfARuntimeWhoseListFailed(t *testing.T) {
	st := newTestStore(t)
	docker := &fakeProvider{listErr: errors.New("the Docker read timed out")}
	native := &fakeProvider{listResult: []runtime.ContainerInfo{{Slug: "native-one", Name: "native-one", Status: "running"}}}
	m := NewManager(docker, newTestCatalog(t), st)
	m.Register(nativeRuntimeKind, native)
	for _, dep := range []store.Deployment{
		{Slug: "example", Name: "cashpilot-example", Status: "running"},
		{Slug: "native-one", Name: "native-one", Status: "running", Runtime: nativeRuntimeKind},
		{Slug: "native-gone", Name: "native-gone", Status: "running", Runtime: nativeRuntimeKind},
	} {
		if err := st.UpsertDeployment(dep); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Refresh(context.Background()); err == nil {
		t.Fatal("Refresh must report the failed Docker list")
	}
	for slug, want := range map[string]bool{"example": true, "native-one": true, "native-gone": true} {
		if _, ok, err := st.GetDeployment(slug); err != nil || ok != want {
			t.Errorf("%s: row kept = %v (err %v), want %v", slug, ok, err, want)
		}
	}
}

// A copy the cap could not stop because another change held its service is
// named with that reason, in the notice of the crossing and in the stored
// notices, and neither says "Stopped". Once a pass stops it, both do.
func TestACapNoticeNamesTheCopyABusyServiceKeptRunning(t *testing.T) {
	m, p, st := newProxyManager(t)
	ctx := context.Background()
	deployExample(t, st)
	view, err := m.SaveProxy(ctx, 0, map[string]string{"name": "Gate", "kind": "socks5", "host": "203.0.113.50", "port": "7000", "cap_gb": "1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.DeployProxied(ctx, "example", view.ID); err != nil {
		t.Fatal(err)
	}
	k := key("example", view.ID)
	p.rx[k] = 950_000_000
	release := mustLock(t, m, "example")
	crossed, err := m.ProxyTick(ctx)
	release()
	const kept = "example (another change of the service is running)"
	if err != nil || len(crossed) != 1 || strings.HasPrefix(crossed[0].Message, "Stopped") || !strings.Contains(crossed[0].Message, kept) {
		t.Fatalf("the crossing's notice with the service busy: %+v %v", crossed, err)
	}
	if notices := m.CapNotices(); len(notices) != 1 || strings.HasPrefix(notices[0].Message, "Stopped") || !strings.Contains(notices[0].Message, kept) {
		t.Fatalf("the stored notice with the service busy: %+v", notices)
	}
	if !p.running[k] {
		t.Fatal("a copy whose service was busy is not stopped in that pass")
	}
	if _, err := m.ProxyTick(ctx); err != nil {
		t.Fatal(err)
	}
	if notices := m.CapNotices(); len(notices) != 1 || !strings.HasPrefix(notices[0].Message, "Stopped: Gate reached 90%") {
		t.Fatalf("the notice once the next pass stopped it: %+v", notices)
	}
}

// hungStops is a fakeProxyProvider whose stops the runtime never answers:
// each waits for its context.
type hungStops struct{ *fakeProxyProvider }

func (f hungStops) StopProxied(ctx context.Context, _ slughold.HeldSlug, _ string, _ int64, _ int) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

// A tick change holds its service's lock, which every change of the service
// in every Desktop process waits for. A cap stop the runtime never answers
// ends at the change's bound, even when the tick itself has no deadline, and
// the lock is free again.
func TestACapStopTheRuntimeNeverAnswersEndsAtItsBound(t *testing.T) {
	old := detectOwnIP
	detectOwnIP = func(context.Context) string { return "192.0.2.1" }
	t.Cleanup(func() { detectOwnIP = old })
	prev := autoBound
	autoBound = func(int) time.Duration { return 100 * time.Millisecond }
	t.Cleanup(func() { autoBound = prev })
	st := newTestStore(t)
	fake := newFakeProxyProvider()
	m := NewManager(hungStops{fake}, newTestCatalog(t), st)
	ctx := context.Background()
	deployExample(t, st)
	view, err := m.SaveProxy(ctx, 0, map[string]string{"name": "Gate", "kind": "socks5", "host": "203.0.113.50", "port": "7000", "cap_gb": "1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.DeployProxied(ctx, "example", view.ID); err != nil {
		t.Fatal(err)
	}
	fake.rx[key("example", view.ID)] = 950_000_000
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = m.ProxyTick(ctx)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the tick still holds the service's lock on a stop the runtime never answers")
	}
	_, release, ok := m.tryLockSlug("example")
	if !ok {
		t.Fatal("the service's lock is still held after the tick")
	}
	release()
}

// hungStarts is a fakeProxyProvider whose starts the runtime never answers:
// each waits for its context.
// Until hang is set, it starts as the fake does.
type hungStarts struct {
	*fakeProxyProvider
	hang *bool
}

func (f hungStarts) StartProxied(ctx context.Context, h slughold.HeldSlug, slug string, id int64, timeout int, spec runtime.ProxySpec, ownIP string, unlessTripped bool) (runtime.Exit, error) {
	if !*f.hang {
		return f.fakeProxyProvider.StartProxied(ctx, h, slug, id, timeout, spec, ownIP, unlessTripped)
	}
	<-ctx.Done()
	return runtime.Exit{}, ctx.Err()
}

// On its reset day the tick starts the copies the cap stopped, each under its
// service's lock (releaseCapped, without waiting for the lock). A start the
// runtime never answers ends at the bound the lock came with, though the
// tick has no deadline, and the lock is free again.
func TestTheResetDaysStartEndsAtTheLocksBound(t *testing.T) {
	old := detectOwnIP
	detectOwnIP = func(context.Context) string { return "192.0.2.1" }
	t.Cleanup(func() { detectOwnIP = old })
	st := newTestStore(t)
	fake := newFakeProxyProvider()
	hang := false
	m := NewManager(hungStarts{fake, &hang}, newTestCatalog(t), st)
	ctx := context.Background()
	deployExample(t, st)
	view, err := m.SaveProxy(ctx, 0, map[string]string{"name": "Gate", "kind": "socks5", "host": "203.0.113.50", "port": "7000", "cap_gb": "1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.DeployProxied(ctx, "example", view.ID); err != nil {
		t.Fatal(err)
	}
	fake.rx[key("example", view.ID)] = 950_000_000
	if crossed, err := m.ProxyTick(ctx); err != nil || len(crossed) != 1 {
		t.Fatalf("crossing the cap: %v %v", crossed, err)
	}
	if r := record(t, st, view.ID); !r.StoppedByCap {
		t.Fatalf("the cap did not mark the copy: %+v", r)
	}
	prev := autoBound
	autoBound = func(int) time.Duration { return 100 * time.Millisecond }
	t.Cleanup(func() { autoBound = prev })
	m.proxy.proxyMu.Lock()
	d, s, err := m.loadProxy(view.ID)
	if err == nil {
		err = m.saveState(view.ID, proxies.ResetState(s, proxyNow().UTC()))
	}
	m.proxy.proxyMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	hang = true
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = m.releaseCapped(ctx, view.ID, d, false)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the reset day's start still holds the service's lock on a start the runtime never answers")
	}
	_, release, ok := m.tryLockSlug("example")
	if !ok {
		t.Fatal("the service's lock is still held after the reset day's start")
	}
	release()
}
