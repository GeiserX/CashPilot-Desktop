package runtime

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// recountLabels are a managed earner's labels; n > 1 makes it copy n.
func recountLabels(slug string, n int) map[string]string {
	labels := map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: slug}
	if n > 1 {
		labels[LabelInstance] = strconv.Itoa(n)
	}
	return labels
}

// fencedDaemon is the harness daemon with the fence on and in place, and the
// earners in it counted once, as the last FenceRecheck left them.
func fencedDaemon(t *testing.T, seed func(*harness.Docker)) (*harness.Docker, *DockerProvider) {
	t.Helper()
	docker, p, _ := rollbackDaemon(t)
	seed(docker)
	cli, err := dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	p.fence.setStatus(func(s *FenceStatus) { s.Mode, s.State = FenceModeOn, "applied" })
	p.fence.refreshOutside(context.Background(), cli)
	return docker, p
}

// eventually waits up to two seconds for the fence to count want behind it.
// The recount runs after the change returns, so a test waits for it.
func eventually(t *testing.T, p *DockerProvider, after string, want ...string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := p.FenceStatus().Inside
		if slices.Equal(got, want) || (len(got) == 0 && len(want) == 0) {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("after %s: inside = %v, want %v; the fence line keeps the old count", after, got, want)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// DI-2: after URnetwork was removed, the dashboard's fence line still said "In
// place: 2 running earners" next to "Containers up 1", and a reload did not fix
// it. The line reads the cached fence status, which only a deploy and the
// five-minute recheck recounted: a removal, a stop or a start left the old count
// until the next recheck, so whether a person saw it depended on when they
// looked. Each of them now recounts, as a deploy does.
func TestAnEarnerChangeRecountsTheFence(t *testing.T) {
	ctx := context.Background()
	_, p := fencedDaemon(t, func(docker *harness.Docker) {
		for _, slug := range []string{"earnfm", "proxybase", "urnetwork"} {
			docker.Seed(harness.Container{Name: containerName(slug), Image: "example/" + slug + ":1.0.0", State: "running", Labels: recountLabels(slug, 1), NetworkMode: FenceNetwork})
		}
	})
	if got := p.FenceStatus().Inside; !slices.Equal(got, []string{"earnfm", "proxybase", "urnetwork"}) {
		t.Fatalf("precondition: inside = %v, want [earnfm proxybase urnetwork]", got)
	}
	cli, err := dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	// The removal on one engine's session (the sweep's) recounts too.
	if err := p.On(cli).Remove(ctx, slughold.MintForTest("earnfm"), "earnfm", RemoveOptions{}); err != nil {
		t.Fatalf("bound Remove: %v", err)
	}
	eventually(t, p, "the bound removal of earnfm", "proxybase", "urnetwork")

	if err := p.Remove(ctx, slughold.MintForTest("urnetwork"), "urnetwork", RemoveOptions{}); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	eventually(t, p, "removing urnetwork", "proxybase")

	if err := p.Stop(ctx, slughold.MintForTest("proxybase"), "proxybase", 1); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	eventually(t, p, "stopping proxybase")

	if err := p.Start(ctx, slughold.MintForTest("proxybase"), "proxybase"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	eventually(t, p, "starting proxybase", "proxybase")
}

// The review found counts that stayed stale after a restart of a stopped
// primary, and after a start or a stop of a service's only running copy, a
// numbered one. Every change to which earners run recounts.
func TestEveryLifecycleChangeRecountsTheFence(t *testing.T) {
	ctx := context.Background()
	_, p := fencedDaemon(t, func(docker *harness.Docker) {
		docker.Seed(harness.Container{Name: containerName("earnfm"), Image: "example/earnfm:1.0.0", State: "exited", Labels: recountLabels("earnfm", 1), NetworkMode: FenceNetwork})
		// Honeygain's primary is stopped; its copy 2 is the one that runs.
		docker.Seed(harness.Container{Name: containerName("honeygain"), Image: "example/honeygain:1.0.0", State: "exited", Labels: recountLabels("honeygain", 1), NetworkMode: FenceNetwork})
		docker.Seed(harness.Container{Name: copyName("honeygain", 2), Image: "example/honeygain:1.0.0", State: "running", Labels: recountLabels("honeygain", 2), NetworkMode: FenceNetwork})
	})
	eventually(t, p, "the first count", "honeygain")
	held := func(slug string) slughold.HeldSlug { return slughold.MintForTest(slug) }

	if err := p.Restart(ctx, held("earnfm"), "earnfm", 1); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	eventually(t, p, "restarting the stopped earnfm", "earnfm", "honeygain")

	if err := p.StopCopy(ctx, held("honeygain"), "honeygain", 2, 1); err != nil {
		t.Fatalf("StopCopy: %v", err)
	}
	eventually(t, p, "stopping honeygain's only running copy", "earnfm")

	if err := p.StartCopy(ctx, held("honeygain"), "honeygain", 2); err != nil {
		t.Fatalf("StartCopy: %v", err)
	}
	eventually(t, p, "starting honeygain's copy 2", "earnfm", "honeygain")

	if err := p.StopCopy(ctx, held("honeygain"), "honeygain", 2, 1); err != nil {
		t.Fatalf("StopCopy: %v", err)
	}
	eventually(t, p, "stopping honeygain's copy 2 again", "earnfm")
	if err := p.RestartCopy(ctx, held("honeygain"), "honeygain", 2, 1); err != nil {
		t.Fatalf("RestartCopy: %v", err)
	}
	eventually(t, p, "restarting honeygain's stopped copy 2", "earnfm", "honeygain")

	if err := p.RemoveCopy(ctx, held("honeygain"), "honeygain", 2, 1, nil); err != nil {
		t.Fatalf("RemoveCopy: %v", err)
	}
	eventually(t, p, "removing honeygain's copy 2", "earnfm")
}

// A removal of a copy on one engine's session (the sweep's) recounts on that
// session too, before it closes.
func TestABoundCopyRemovalRecountsTheFence(t *testing.T) {
	_, p := fencedDaemon(t, func(docker *harness.Docker) {
		docker.Seed(harness.Container{Name: copyName("earnapp", 2), Image: "example/earnapp:1.0.0", State: "running", Labels: recountLabels("earnapp", 2), NetworkMode: FenceNetwork})
	})
	eventually(t, p, "the first count", "earnapp")
	cli, err := dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	if err := p.On(cli).RemoveCopy(context.Background(), slughold.MintForTest("earnapp"), "earnapp", 2, 1, nil); err != nil {
		t.Fatalf("bound RemoveCopy: %v", err)
	}
	eventually(t, p, "the bound removal of earnapp's copy 2")
}

// A restore ends with the node started: the fence counts it then, not only
// when its container was created and still stopped.
func TestARestoreRecountsTheFenceWhenItEnds(t *testing.T) {
	docker, p := fencedDaemon(t, func(*harness.Docker) {})
	svc := keeper(false)
	// What the engine shows once the restore started the node. The restore's
	// steps run on their own fake; the recount reads this engine.
	docker.Seed(harness.Container{Name: containerName(svc.Slug), Image: svc.Docker.Image, State: "running", Labels: recountLabels(svc.Slug, 1), NetworkMode: FenceNetwork})
	r := newRestoreRun()
	r.p = p
	if _, err := r.restore(t, svc, map[string][]byte{"keeper": keeperArchive(t)}); err != nil {
		t.Fatal(err)
	}
	if !r.started {
		t.Fatal("the restore did not start the node")
	}
	eventually(t, p, "the restore", svc.Slug)
}

// blockedList answers the earners' list with a fixed reply, once release is
// closed. entered is closed when the list starts.
type blockedList struct {
	fenceAPI
	items   []container.Summary
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockedList) ContainerList(ctx context.Context, _ client.ContainerListOptions) (client.ContainerListResult, error) {
	b.once.Do(func() { close(b.entered) })
	select {
	case <-b.release:
	case <-ctx.Done():
		return client.ContainerListResult{}, ctx.Err()
	}
	return client.ContainerListResult{Items: b.items}, nil
}

func fencedSummary(t *testing.T, slug string) container.Summary {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"Id": slug, "Names": []string{"/" + containerName(slug)}, "State": "running", "Labels": recountLabels(slug, 1),
		"HostConfig":      map[string]any{"NetworkMode": FenceNetwork},
		"NetworkSettings": map[string]any{"Networks": map[string]any{FenceNetwork: map[string]any{"NetworkID": "fence"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var c container.Summary
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// The review found a recount that started before a removal and answered after
// the next recount brought the removed earner back. A list that started earlier
// never replaces one that started later.
func TestAStaleRecountNeverReplacesANewerOne(t *testing.T) {
	var f fence
	f.setStatus(func(s *FenceStatus) { s.Mode = FenceModeOn })
	// The slow list read Docker while urnetwork still ran.
	slow := &blockedList{items: []container.Summary{fencedSummary(t, "earnfm"), fencedSummary(t, "urnetwork")}, entered: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.refreshOutside(context.Background(), slow)
	}()
	<-slow.entered
	// urnetwork was removed; the recount after it answers first.
	fresh := &blockedList{items: []container.Summary{fencedSummary(t, "earnfm")}, entered: make(chan struct{}), release: make(chan struct{})}
	close(fresh.release)
	f.refreshOutside(context.Background(), fresh)
	if got := f.Status().Inside; !slices.Equal(got, []string{"earnfm"}) {
		t.Fatalf("after the newer recount: inside = %v, want [earnfm]", got)
	}
	close(slow.release)
	<-done
	if got := f.Status().Inside; !slices.Equal(got, []string{"earnfm"}) {
		t.Errorf("after the older recount answered late: inside = %v, want [earnfm]; the removed earner came back", got)
	}
}

// A recount never holds the change that asked for it: the review found each
// one run under the service's lock with a twelve-minute bound. A stop returns
// while the earners' list still hangs, and the stops made meanwhile share one
// more recount instead of one each.
func TestARecountNeverHoldsTheChangeAndBulkChangesShareOne(t *testing.T) {
	ctx := context.Background()
	slugs := []string{"earnfm", "proxybase", "urnetwork", "honeygain"}
	docker, p := fencedDaemon(t, func(docker *harness.Docker) {
		for _, slug := range slugs {
			docker.Seed(harness.Container{Name: containerName(slug), Image: "example/" + slug + ":1.0.0", State: "running", Labels: recountLabels(slug, 1), NetworkMode: FenceNetwork})
		}
	})
	release := make(chan struct{})
	var releaseOnce sync.Once
	free := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(free)
	// The first list after this hangs until released, or three seconds pass.
	docker.BeforeCall("GET /containers/json", func() {
		select {
		case <-release:
		case <-time.After(3 * time.Second):
		}
	})
	before := len(docker.Calls())

	start := time.Now()
	for _, slug := range slugs {
		if err := p.Stop(ctx, slughold.MintForTest(slug), slug, 1); err != nil {
			t.Fatalf("Stop %s: %v", slug, err)
		}
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("four stops took %v while the recount's list hung; a stop waited for the recount", took)
	}
	free()
	eventually(t, p, "stopping every earner")
	// Let any recount still queued answer before counting.
	time.Sleep(200 * time.Millisecond)
	lists := 0
	for _, c := range docker.Calls()[before:] {
		if c == "GET /containers/json" {
			lists++
		}
	}
	if n := lists; n > 2 {
		t.Errorf("the four stops listed the earners %d times, want at most 2: the one running and one for the rest", n)
	}
}

// hold makes the next call on the harness wait until the test releases it, or
// ten seconds pass. entered closes when the call arrives.
func hold(t *testing.T, docker *harness.Docker, call string) (entered <-chan struct{}, release func()) {
	t.Helper()
	in, out := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(out) }) }
	t.Cleanup(release)
	docker.BeforeCall(call, func() {
		close(in)
		select {
		case <-out:
		case <-time.After(10 * time.Second):
		}
	})
	return in, release
}

// The review found a recount that undid a newer isolation decision. A check
// that turns isolation off had listed the earners and was still reading the
// networks; an earner stopped, and its recount answered with the old mode,
// "on". The check's own list was then older, so it was dropped with its mode:
// the line said isolation on, earnfm inside, with the setting off. A recount
// sets no mode; the check's decision stands, with the newer list.
func TestARecountNeverUndoesANewerIsolationDecision(t *testing.T) {
	ctx := context.Background()
	docker, p := fencedDaemon(t, func(docker *harness.Docker) {
		for _, slug := range []string{"earnfm", "urnetwork"} {
			docker.Seed(harness.Container{Name: containerName(slug), Image: "example/" + slug + ":1.0.0", State: "running", Labels: recountLabels(slug, 1), NetworkMode: FenceNetwork})
		}
	})
	eventually(t, p, "the first count", "earnfm", "urnetwork")
	p.SetIsolationSetting(func() string { return "off" })
	entered, release := hold(t, docker, "GET /networks")
	checked := make(chan struct{})
	go func() {
		defer close(checked)
		p.ReconcileFence(ctx)
	}()
	<-entered
	if err := p.Stop(ctx, slughold.MintForTest("urnetwork"), "urnetwork", 1); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	eventually(t, p, "stopping urnetwork while the check ran", "earnfm")
	release()
	<-checked
	p.fence.recounts.wait()
	if st := p.FenceStatus(); st.Mode != FenceModeOff || len(st.Inside) != 0 {
		t.Errorf("after the check turned isolation off: Mode %q, Setting %q, Inside %v; want Mode off and nothing inside", st.Mode, st.Setting, st.Inside)
	}
}

// The review found a recount asked for before the first check dropped: the
// first check could have listed the earners before the change, and showed
// that list until the next FenceRecheck. The request waits for the mode.
func TestARecountAskedBeforeTheFirstCheckRunsAfterIt(t *testing.T) {
	ctx := context.Background()
	docker, p, _ := rollbackDaemon(t)
	for _, slug := range []string{"earnfm", "urnetwork"} {
		docker.Seed(harness.Container{Name: containerName(slug), Image: "example/" + slug + ":1.0.0", State: "running", Labels: recountLabels(slug, 1), NetworkMode: "bridge"})
	}
	entered, release := hold(t, docker, "GET /networks")
	checked := make(chan struct{})
	go func() {
		defer close(checked)
		p.ReconcileFence(ctx)
	}()
	<-entered
	if err := p.Stop(ctx, slughold.MintForTest("urnetwork"), "urnetwork", 1); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	release()
	<-checked
	if st := p.FenceStatus(); st.Mode != FenceModeLegacy {
		t.Fatalf("precondition: Mode = %q, want legacy (earners on the default bridge)", st.Mode)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := p.FenceStatus().Outside
		if slices.Equal(got, []string{"earnfm"}) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("outside = %v, want [earnfm]: the stop before the first check never recounted", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The review found Shutdown left the recount running on a detached context.
// StopFenceRecounts cancels it, waits for it to end, and no change after it
// starts another.
func TestShutdownStopsTheRecount(t *testing.T) {
	ctx := context.Background()
	docker, p := fencedDaemon(t, func(docker *harness.Docker) {
		docker.Seed(harness.Container{Name: containerName("earnfm"), Image: "example/earnfm:1.0.0", State: "running", Labels: recountLabels("earnfm", 1), NetworkMode: FenceNetwork})
	})
	stopper, ok := any(p).(interface{ StopFenceRecounts() })
	if !ok {
		t.Fatal("the provider has no way to stop the recount for Shutdown")
	}
	entered, _ := hold(t, docker, "GET /containers/json")
	if err := p.Stop(ctx, slughold.MintForTest("earnfm"), "earnfm", 1); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	<-entered
	start := time.Now()
	stopper.StopFenceRecounts()
	if took := time.Since(start); took > time.Second {
		t.Errorf("StopFenceRecounts took %v while the recount's list hung: it did not cancel the recount", took)
	}
	if err := p.Start(ctx, slughold.MintForTest("earnfm"), "earnfm"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	p.fence.recounts.mu.Lock()
	running := p.fence.recounts.running
	p.fence.recounts.mu.Unlock()
	if running {
		t.Error("a change after StopFenceRecounts started a recount")
	}
}

// Switching from engine A to engine B must keep a newer recount on B that
// finishes before B's first check publishes, while still rejecting late
// recounts from retired engine A.
func TestFenceAdoptsPendingNewEngineRecountAndRejectsRetired(t *testing.T) {
	var f fence
	runningA := []fenceEarner{{Slug: "earnfm", Running: true, Networks: map[string]string{"bridge": "b1"}}}
	runningB := []fenceEarner{{Slug: "urnetwork", Running: true, Networks: map[string]string{"bridge": "b1"}}}
	stoppedB := []fenceEarner{{Slug: "urnetwork", Running: false, Networks: map[string]string{"bridge": "b1"}}}

	// Engine A is active at list 1.
	f.setOutsideFrom("unix:///a.sock", 1, FenceModeLegacy, runningA)
	if got := f.Status().Outside; !slices.Equal(got, []string{"earnfm"}) {
		t.Fatalf("initial A outside = %v, want [earnfm]", got)
	}
	// Engine B check starts at list 2 (saw urnetwork running), then a stop on B
	// completes a newer recount at list 3 (urnetwork stopped) before B's check
	// publishes. A concurrent recount from a third engine C at list 4 must not
	// overwrite B's pending recount, and A's display stays untouched until B
	// activates.
	f.setEarnersFrom("unix:///b.sock", 3, stoppedB)
	f.setEarnersFrom("unix:///c.sock", 4, runningA)
	if got := f.Status().Outside; !slices.Equal(got, []string{"earnfm"}) {
		t.Fatalf("pending B/C recount polluted A: outside = %v", got)
	}
	// B's check finishes at list 2 and activates B: it adopts B's newer list 3.
	f.setOutsideFrom("unix:///b.sock", 2, FenceModeLegacy, runningB)
	if got := f.Status().Outside; len(got) != 0 {
		t.Fatalf("after B activated: outside = %v, want [] (adopted post-stop recount)", got)
	}
	if got := f.Status().OutsideStopped; !slices.Equal(got, []string{"urnetwork"}) {
		t.Fatalf("after B activated: outsideStopped = %v, want [urnetwork]", got)
	}
	// A late recount from retired engine A must not affect active engine B.
	f.setEarnersFrom("unix:///a.sock", 5, runningA)
	if got := f.Status().Outside; len(got) != 0 {
		t.Fatalf("late retired-A recount polluted B: outside = %v", got)
	}
}
