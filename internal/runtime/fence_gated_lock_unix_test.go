//go:build !windows

package runtime

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/filelock"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// A gated node whose service lock fails (not busy) is not started, and the
// failure is named in the fence status instead of being skipped in silence.
func TestAGatedNodeWhoseLockFailsIsNamed(t *testing.T) {
	node := map[string]any{
		"Id": "myst", "Names": []string{"/cashpilot-mysterium"}, "State": "exited",
		"Labels":          map[string]string{LabelManaged: "true", LabelService: "mysterium", LabelFenceGated: "true"},
		"HostConfig":      map[string]any{"NetworkMode": FenceNetwork},
		"NetworkSettings": map[string]any{"Networks": map[string]any{FenceNetwork: map[string]any{"NetworkID": "fencenet"}}},
	}
	fake := &fakeDocker{earners: []map[string]any{node}}
	fake.start(t)
	p := NewDockerProvider()
	p.SetIsolationSetting(func() string { return "on" })
	p.SetSlugLocks(slughold.New(filepath.Join(t.TempDir(), "locks")))
	t.Cleanup(filelock.SetFlockForTest(func(int, int) error { return syscall.EIO }))
	p.ReconcileFence(context.Background())
	if st := p.FenceStatus(); !strings.Contains(st.Error, "cashpilot-mysterium") {
		t.Fatalf("status error = %q, want the node whose lock failed named", st.Error)
	}
	if slices.Contains(fake.recorded(), "POST /containers/myst/start") {
		t.Fatal("the node started without its service lock")
	}
}

// A lock another holder keeps stays a silent skip: nothing is named.
func TestAGatedNodeWhoseLockIsBusyIsSkipped(t *testing.T) {
	node := map[string]any{
		"Id": "myst", "Names": []string{"/cashpilot-mysterium"}, "State": "exited",
		"Labels":          map[string]string{LabelManaged: "true", LabelService: "mysterium", LabelFenceGated: "true"},
		"HostConfig":      map[string]any{"NetworkMode": FenceNetwork},
		"NetworkSettings": map[string]any{"Networks": map[string]any{FenceNetwork: map[string]any{"NetworkID": "fencenet"}}},
	}
	fake := &fakeDocker{earners: []map[string]any{node}}
	fake.start(t)
	p := NewDockerProvider()
	p.SetIsolationSetting(func() string { return "on" })
	locks := slughold.New(filepath.Join(t.TempDir(), "locks"))
	p.SetSlugLocks(locks)
	_, release, err := locks.TryLock("mysterium")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	p.ReconcileFence(context.Background())
	if st := p.FenceStatus(); strings.Contains(st.Error, "cashpilot-mysterium") {
		t.Fatalf("a busy lock was reported as a failure: %q", st.Error)
	}
	if slices.Contains(fake.recorded(), "POST /containers/myst/start") {
		t.Fatal("the node started while another holder kept its lock")
	}
}
