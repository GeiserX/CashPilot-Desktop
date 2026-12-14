package runtime

import (
	"context"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// B2 item 7. The window runs a native earner under its supervisor. The
// --daemon helper, another Desktop process on the same folder, stops it: it
// signals the child and records it stopped, under the service's lock. The
// supervisor sees the child exit, but reads the registry again under that
// lock before it respawns, and leaves the Stop as it is.
func TestTheSupervisorDoesNotUndoAStopFromAnotherProcess(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("another process's Stop finds the child by Unix process identity")
	}
	dir := t.TempDir()
	locks := filepath.Join(t.TempDir(), "locks")
	settings := func(p *NativeProcessProvider) {
		p.backoffMin = 10 * time.Millisecond
		p.backoffMax = 40 * time.Millisecond
		p.stopTimeout = 3 * time.Second
		p.SetSlugLocks(slughold.New(locks))
	}
	window := NewNativeProcessProvider(dir)
	settings(window)
	art := tarGzArtifact(t, stubBinName(), stubBinaryBytes(t))
	url := serveArtifact(t, window, art)
	svc := nativeService("held", url, sha256hex(art), "tar.gz")
	if _, err := window.Deploy(context.Background(), slughold.MintForTest("held"), DeploySpec{Slug: "held", Service: svc, Env: stubEnv(filepath.Join(t.TempDir(), "marker"))}, nil); err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	t.Cleanup(func() { _ = window.Remove(context.Background(), slughold.MintForTest("held"), "held", RemoveOptions{}) })
	var pid int
	if !waitFor(t, 5*time.Second, func() bool {
		ci, ok := listEntry(t, window, "held")
		pid, _ = strconv.Atoi(ci.ContainerID)
		return ok && ci.Status == "running" && pid > 0
	}) {
		t.Fatal("the earner never ran under the window")
	}

	window.mu.Lock()
	supervised := window.procs["held"]
	window.mu.Unlock()

	helper := NewNativeProcessProvider(dir)
	settings(helper)
	h, release, err := helper.slugs.get().Lock(context.Background(), "held")
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Stop(context.Background(), h, "held", 0); err != nil {
		release()
		t.Fatalf("the helper's Stop: %v", err)
	}
	release()

	// The supervisor ends once it reads the Stop; one that respawns the
	// earner keeps supervising it.
	select {
	case <-supervised.doneCh:
	case <-time.After(10 * time.Second):
		t.Fatalf("the supervisor still runs the earner after the helper's Stop (pid was %d)", pid)
	}
	window.mu.Lock()
	mp := window.procs["held"]
	window.mu.Unlock()
	if mp != nil && window.procAlive(mp) {
		t.Fatalf("the supervisor started the earner again after the helper's Stop (pid was %d)", pid)
	}
	if e := mustRegistry(t, window).Entries["held"]; e == nil || e.Desired != "stopped" {
		t.Fatalf("registry entry %+v, want it stopped", e)
	}
}
