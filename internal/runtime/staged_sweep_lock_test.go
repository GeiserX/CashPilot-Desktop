package runtime

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

const stagedName = "cashpilot-tunnel-example-p1" + stagedSuffix

// stagedDaemon is a fake Docker with one staged tunnel of the example
// service's copy through proxy 1, old enough to sweep (the fake reports every
// container made at the epoch), and a provider on its own lock folder.
func stagedDaemon(t *testing.T) (*harness.Docker, *DockerProvider, string) {
	t.Helper()
	docker := harness.NewDocker()
	t.Cleanup(docker.Close)
	for key, value := range map[string]string{"DOCKER_HOST": docker.Host(), "DOCKER_TLS_VERIFY": "", "DOCKER_CERT_PATH": "", "DOCKER_API_VERSION": ""} {
		t.Setenv(key, value)
	}
	docker.Seed(harness.Container{Name: stagedName, Image: "example/cashpilot-tunnel:1.66.0", State: "running", Labels: map[string]string{
		LabelManaged: "true", LabelRuntime: desktopRuntime, LabelRole: RoleTunnel, LabelProxy: "1", LabelService: "example",
	}})
	locks := filepath.Join(t.TempDir(), "locks")
	p := NewDockerProvider()
	p.SetSlugLocks(slughold.New(locks))
	return docker, p, locks
}

// B2 item 4. The status read removes a staged tunnel a deploy left behind,
// but never while another Desktop process holds its service: that process's
// deploy may still be waiting to swap it in. The next read, once the service
// is free, removes it.
func TestTheSweepLeavesAStagedTunnelAnotherProcessHolds(t *testing.T) {
	docker, p, locks := stagedDaemon(t)
	_, release, err := slughold.New(locks).Lock(context.Background(), "example")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if _, err := p.ProxiedStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := docker.Container(stagedName); !ok {
		t.Fatal("the sweep removed a staged tunnel while another process held its service")
	}
	release()
	if _, err := p.ProxiedStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := docker.Container(stagedName); ok {
		t.Fatal("the staged tunnel stayed once its service was free")
	}
}

// B2 item 4. The sweep listed the staged tunnel; before it took the lock,
// the other process's deploy promoted it to the copy's tunnel (a rename, so
// the same container). The sweep looks the staged name up again under the
// lock, and leaves the promoted tunnel alone.
func TestTheSweepLeavesAStagedTunnelPromotedSinceTheList(t *testing.T) {
	docker, p, _ := stagedDaemon(t)
	final := "cashpilot-tunnel-example-p1"
	ran := false
	prev := ownChangeBeforeHold
	ownChangeBeforeHold = func(change, slug string) {
		if change != "staged" || ran {
			return
		}
		ran = true
		cli, err := dockerClient()
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := cli.ContainerRename(context.Background(), stagedName, client.ContainerRenameOptions{NewName: final}); err != nil {
			t.Errorf("promote: %v", err)
		}
	}
	t.Cleanup(func() { ownChangeBeforeHold = prev })
	if _, err := p.ProxiedStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("the sweep never tried the staged tunnel's lock")
	}
	if _, ok := docker.Container(final); !ok {
		t.Fatalf("the sweep removed the tunnel the deploy promoted: %v", docker.Calls())
	}
}

// sweepWithHungStop runs the status read with ctx while the daemon never
// answers the staged tunnel's stop, and fails unless the read ends, and frees
// the service's lock, within 10 s.
func sweepWithHungStop(t *testing.T, ctx context.Context) {
	t.Helper()
	docker, p, locks := stagedDaemon(t)
	unblock := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(unblock) }) }
	t.Cleanup(free)
	docker.BeforeCall("POST /containers/"+stagedName+"/stop", func() { <-unblock })
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = p.ProxiedStatus(ctx)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		free()
		<-done
		t.Fatal("the sweep still holds the service's lock on a stop the daemon never answers")
	}
	_, release, err := slughold.New(locks).TryLock("example")
	if err != nil {
		t.Fatalf("the service's lock after the sweep: %v", err)
	}
	release()
}

// The sweep holds the service's lock, which every change of the service in
// every Desktop process waits for. A stop the daemon never answers ends with
// the read's own deadline, and the lock is free again.
func TestTheStagedSweepEndsWithItsCallersDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	sweepWithHungStop(t, ctx)
}

// With no deadline from its caller, the sweep's own bound ends it.
func TestTheStagedSweepHasABoundOfItsOwn(t *testing.T) {
	prev := cleanupSlack
	cleanupSlack = 150 * time.Millisecond
	t.Cleanup(func() { cleanupSlack = prev })
	// The stop's 2 s grace is part of the bound.
	sweepWithHungStop(t, context.Background())
}

// hungStarts is the fake whose earner starts the daemon never answers: each
// waits for its context.
type hungStarts struct{ *fakeTunnelDocker }

func (f hungStarts) start(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func setHeldChangeBound(t *testing.T, d time.Duration) {
	t.Helper()
	prev := heldChangeBound
	heldChangeBound = d
	t.Cleanup(func() { heldChangeBound = prev })
}

// The status read starts an earner whose tunnel is ready again, under the
// service's lock. A start the daemon never answers ends at the bound the
// lock came with, though the read itself has no deadline, and the lock is
// free again.
func TestTheStatusReadsStartEndsAtTheLocksBound(t *testing.T) {
	withTestTunnel(t)
	setHeldChangeBound(t, 100*time.Millisecond)
	f := newFakeTunnelDocker()
	if _, err := deployProxied(context.Background(), f, deployRequest()); err != nil {
		t.Fatal(err)
	}
	f.containers["cashpilot-earner-p3"].state = "exited"
	dir := filepath.Join(t.TempDir(), "locks")
	locks := slughold.New(dir)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = readProxiedUnder(context.Background(), hungStarts{f}, true, locks)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the status read still holds the service's lock on a start the daemon never answers")
	}
	_, release, err := slughold.New(dir).TryLock("earner")
	if err != nil {
		t.Fatalf("the service's lock after the read: %v", err)
	}
	release()
}

// hungInspects is the fake whose inspects the daemon never answers: each
// waits for its context.
// entered closes once one is waiting.
type hungInspects struct {
	*fakeTunnelDocker
	entered chan struct{}
	once    *sync.Once
}

func (f hungInspects) inspect(ctx context.Context, _ string) (container.InspectResponse, bool, error) {
	f.once.Do(func() { close(f.entered) })
	<-ctx.Done()
	return container.InspectResponse{}, false, ctx.Err()
}

// The status read reads each copy under proxiedSwap, which every proxied
// deploy of this process waits for. A read the daemon never answers ends at
// the bound the mutex came with, though the read itself has no deadline, and
// another proxied operation gets the mutex.
func TestTheStatusReadLetsTheSwapGoAtItsBound(t *testing.T) {
	withTestTunnel(t)
	setHeldChangeBound(t, 100*time.Millisecond)
	f := newFakeTunnelDocker()
	if _, err := deployProxied(context.Background(), f, deployRequest()); err != nil {
		t.Fatal(err)
	}
	hung := hungInspects{f, make(chan struct{}), &sync.Once{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = readProxiedUnder(context.Background(), hung, false, slughold.New(""))
	}()
	// The read holds the mutex once it waits on the daemon.
	select {
	case <-hung.entered:
	case <-done:
		t.Fatal("the read ended before it read a copy")
	}
	took := make(chan struct{})
	go func() {
		proxiedSwap.Lock()
		proxiedSwap.Unlock()
		close(took)
	}()
	select {
	case <-took:
	case <-time.After(10 * time.Second):
		t.Fatal("another proxied operation still waits for proxiedSwap behind a read the daemon never answers")
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the status read never ended")
	}
}
