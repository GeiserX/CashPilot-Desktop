package runtime

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/moby/moby/client"
)

// Item 6. Another Desktop process holds the node's service: its change may be
// the user's Stop, which this reconcile listed too early to see. The fence
// leaves the node down then, and the next reconcile, once the service is
// free, starts it.
func TestTheFenceStartsNoNodeAnotherProcessHolds(t *testing.T) {
	dir := t.TempDir()
	docker, p := gatedDaemon(t, filepath.Join(dir, "stopped"))
	p.SetSlugLocks(slughold.New(filepath.Join(dir, "locks")))
	other := slughold.New(filepath.Join(dir, "locks"))
	docker.SetState("cashpilot-mysterium", "exited")
	_, release, err := other.Lock(context.Background(), "mysterium")
	if err != nil {
		t.Fatal(err)
	}
	p.ReconcileFence(context.Background())
	if got := nodeState(docker); got != "exited" {
		release()
		t.Fatalf("state = %q: the fence started a node another process held", got)
	}
	release()
	p.ReconcileFence(context.Background())
	if got := nodeState(docker); got != "running" {
		t.Fatalf("state = %q once the service was free, want running", got)
	}
}

// B2 item 1. With isolation off the fence stops every fence-gated node before
// its drops go. A node whose service another process holds is not stopped
// under that change, and counts as a stop that failed: the fence stays in
// place, and the reconcile after the change stops the node and lets it go.
func TestAFenceGatedNodeAnotherProcessHoldsKeepsTheFence(t *testing.T) {
	dir := t.TempDir()
	docker, p := gatedDaemon(t, filepath.Join(dir, "stopped"))
	p.SetSlugLocks(slughold.New(filepath.Join(dir, "locks")))
	p.SetIsolationSetting(func() string { return "off" })
	other := slughold.New(filepath.Join(dir, "locks"))
	_, release, err := other.Lock(context.Background(), "mysterium")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	p.ReconcileFence(context.Background())
	if got := nodeState(docker); got != "running" {
		t.Fatalf("state = %q: the fence stopped a node another process held", got)
	}
	if st := p.FenceStatus(); st.State != "failed" || !strings.Contains(st.Error, "cashpilot-mysterium") {
		t.Fatalf("status %+v: the fence must stay while the node may run", st)
	}
	release()
	p.ReconcileFence(context.Background())
	if got := nodeState(docker); got != "exited" {
		t.Fatalf("state = %q once the service was free, want the node stopped", got)
	}
	if st := p.FenceStatus(); st.State == "failed" {
		t.Fatalf("status %+v: the fence was kept after the node stopped", st)
	}
}

// B2 item 1. The fence moves a node made with Docker's restart policy to
// none, but never while another process holds its service: that change may
// be replacing it. The next reconcile, once the service is free, moves it.
func TestTheFencePinsNoRestartPolicyOfANodeAnotherProcessHolds(t *testing.T) {
	dir := t.TempDir()
	docker, p := gatedDaemon(t, filepath.Join(dir, "stopped"))
	p.SetSlugLocks(slughold.New(filepath.Join(dir, "locks")))
	docker.SetRestartPolicy("cashpilot-mysterium", "unless-stopped")
	other := slughold.New(filepath.Join(dir, "locks"))
	_, release, err := other.Lock(context.Background(), "mysterium")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	p.ReconcileFence(context.Background())
	if c, _ := docker.Container("cashpilot-mysterium"); c.RestartPolicy != "unless-stopped" {
		t.Fatalf("policy %q: the fence changed a node another process held", c.RestartPolicy)
	}
	release()
	p.ReconcileFence(context.Background())
	if c, _ := docker.Container("cashpilot-mysterium"); c.RestartPolicy != "no" {
		t.Fatalf("policy %q once the service was free, want no", c.RestartPolicy)
	}
}

// B2 item 1. A node left on a removed copy of the fenced network is moved to
// the current one, but never while another process holds its service.
func TestTheFenceReattachesNoNodeAnotherProcessHolds(t *testing.T) {
	dir := t.TempDir()
	docker, p := gatedDaemon(t, filepath.Join(dir, "stopped"))
	p.SetSlugLocks(slughold.New(filepath.Join(dir, "locks")))
	p.SetIsolationSetting(func() string { return "on" })
	p.ReconcileFence(context.Background())
	docker.SetNetworkID("cashpilot-mysterium", FenceNetwork, "removed-network")
	docker.SetState("cashpilot-mysterium", "exited")
	other := slughold.New(filepath.Join(dir, "locks"))
	_, release, err := other.Lock(context.Background(), "mysterium")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	docker.ResetCalls()
	p.ReconcileFence(context.Background())
	if moved := networkCalls(docker); len(moved) > 0 {
		t.Fatalf("the fence moved a node another process held: %v", moved)
	}
	release()
	p.ReconcileFence(context.Background())
	if moved := networkCalls(docker); len(moved) == 0 {
		t.Fatalf("the fence never moved the node once the service was free: %v", docker.Calls())
	}
}

// networkCalls are the network connects and disconnects of the calls so far.
func networkCalls(docker *harness.Docker) []string {
	var out []string
	for _, c := range docker.Calls() {
		if strings.Contains(c, "/connect") || strings.Contains(c, "/disconnect") {
			out = append(out, c)
		}
	}
	return out
}

// B2 item 1. Each change of the fence acts on the node as it is under the
// service's lock, not as the reconcile listed it: another process's change
// that lands between the list and the lock wins.
func TestTheFenceActsOnTheNodeAsItIsUnderTheLock(t *testing.T) {
	t.Run("a node started since the list is not moved", func(t *testing.T) {
		dir := t.TempDir()
		docker, p := gatedDaemon(t, filepath.Join(dir, "stopped"))
		p.SetSlugLocks(slughold.New(filepath.Join(dir, "locks")))
		p.SetIsolationSetting(func() string { return "on" })
		p.ReconcileFence(context.Background())
		docker.SetNetworkID("cashpilot-mysterium", FenceNetwork, "removed-network")
		docker.SetState("cashpilot-mysterium", "exited")
		restore := setOwnChangeBeforeHold(t, "reattach", func() {
			// The other process repaired and started it, after this
			// reconcile listed it down on the removed network.
			docker.SetNetworkID("cashpilot-mysterium", FenceNetwork, currentFenceNetwork(t, docker))
			docker.SetState("cashpilot-mysterium", "running")
		})
		defer restore()
		docker.ResetCalls()
		p.ReconcileFence(context.Background())
		if moved := networkCalls(docker); len(moved) > 0 {
			t.Fatalf("the fence moved a node that runs now: %v", moved)
		}
	})
	t.Run("a node stopped since the list is not stopped again", func(t *testing.T) {
		dir := t.TempDir()
		docker, p := gatedDaemon(t, filepath.Join(dir, "stopped"))
		p.SetSlugLocks(slughold.New(filepath.Join(dir, "locks")))
		p.SetIsolationSetting(func() string { return "off" })
		restore := setOwnChangeBeforeHold(t, "stop", func() {
			// The other process stopped it: its own stop, recorded as the
			// user's.
			docker.SetState("cashpilot-mysterium", "exited")
		})
		defer restore()
		docker.ResetCalls()
		p.ReconcileFence(context.Background())
		for _, c := range docker.Calls() {
			if strings.HasSuffix(c, "/stop") && strings.Contains(c, "/containers/") && !strings.Contains(c, "FENCE") {
				t.Fatalf("the fence stopped a node that was down already: %v", docker.Calls())
			}
		}
	})
}

// setOwnChangeBeforeHold makes f run once, right before the first lock the
// fence tries for change, and fails the test if it never ran.
func setOwnChangeBeforeHold(t *testing.T, change string, f func()) (restore func()) {
	t.Helper()
	prev := ownChangeBeforeHold
	ran := false
	ownChangeBeforeHold = func(c, _ string) {
		if c == change && !ran {
			ran = true
			f()
		}
	}
	return func() {
		ownChangeBeforeHold = prev
		if !ran {
			t.Errorf("the fence never tried a lock for %s", change)
		}
	}
}

// currentFenceNetwork is the id of the fenced network on docker now.
func currentFenceNetwork(t *testing.T, docker *harness.Docker) string {
	t.Helper()
	cli, err := dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	res, err := cli.NetworkInspect(context.Background(), FenceNetwork, client.NetworkInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return res.Network.ID
}
