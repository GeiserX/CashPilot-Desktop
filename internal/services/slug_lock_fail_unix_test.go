//go:build !windows

package services

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/filelock"
)

// A service's lock that cannot be taken refuses the change, at once: the
// change never runs under this process's half of the lock alone, where
// another process would not see it, and never waits for a lock that will
// not come. A refresh leaves the service as it is.
func TestALockThatCannotBeTakenRefusesTheChange(t *testing.T) {
	type broken struct {
		name    string
		breakIt func(t *testing.T, p *twoProcesses) (tries func() int)
	}
	failures := []broken{
		{"the lock folder is a plain file", func(t *testing.T, p *twoProcesses) func() int {
			locks := filepath.Join(p.dir, "locks")
			if err := os.RemoveAll(locks); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(locks, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return nil
		}},
		{"the lock file cannot be opened", func(t *testing.T, p *twoProcesses) func() int {
			if os.Geteuid() == 0 {
				t.Skip("root opens any file")
			}
			path := p.a.Locks().Path("example")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(path, 0o600) })
			return nil
		}},
		{"flock fails", func(t *testing.T, p *twoProcesses) func() int {
			calls := 0
			t.Cleanup(filelock.SetFlockForTest(func(int, int) error {
				calls++
				return syscall.EIO
			}))
			return func() int { return calls }
		}},
	}
	ops := []struct {
		name string
		run  func(t *testing.T, p *twoProcesses) error
	}{
		{"stop", func(t *testing.T, p *twoProcesses) error { return p.a.Stop(timeout(t), "example") }},
		{"deploy", func(t *testing.T, p *twoProcesses) error {
			n := 2
			_, err := p.a.DeployWith(timeout(t), "example", map[string]string{"TOKEN": "sample-value"}, DeployOptions{Instances: &n})
			return err
		}},
		{"removal", func(t *testing.T, p *twoProcesses) error { return p.removeGen(t, p.a, p.gen(t)) }},
	}
	for _, f := range failures {
		for _, op := range ops {
			t.Run(f.name+", "+op.name, func(t *testing.T) {
				p := newTwoProcesses(t)
				before, _, _ := p.sa.GetDeployment("example")
				names := p.docker.Names()
				tries := f.breakIt(t, p)
				got := make(chan error, 1)
				go func() { got <- op.run(t, p) }()
				var err error
				select {
				case err = <-got:
				case <-time.After(10 * time.Second):
					t.Fatal("the change still waits for the lock")
				}
				if !errors.Is(err, ErrSlugLock) {
					t.Fatalf("the change answered %v, want ErrSlugLock", err)
				}
				if tries != nil && tries() != 1 {
					t.Fatalf("flock ran %d times, want 1", tries())
				}
				after, ok, _ := p.sa.GetDeployment("example")
				if !ok || after.Generation != before.Generation || after.Status != before.Status || after.ContainerID != before.ContainerID {
					t.Fatalf("the row changed: %+v, was %+v", after, before)
				}
				if c, ok := p.docker.Container("cashpilot-example"); !ok || c.ID != before.ContainerID || c.State != "running" {
					t.Fatalf("copy 1 changed: %+v, %v", c, ok)
				}
				if now := p.docker.Names(); len(now) != len(names) {
					t.Fatalf("containers %q, were %q", now, names)
				}
			})
		}
		t.Run(f.name+", refresh", func(t *testing.T) {
			p := newTwoProcesses(t)
			before, _, _ := p.sa.GetDeployment("example")
			p.docker.SetState("cashpilot-example", "exited")
			f.breakIt(t, p)
			deps, err := p.a.Refresh(timeout(t))
			if err != nil {
				t.Fatal(err)
			}
			if len(deps) != 1 || deps[0].Status != before.Status {
				t.Fatalf("a refresh wrote a service whose lock it could not take: %+v", deps)
			}
		})
	}
}

// HoldSlugs that cannot take one lock holds none.
func TestHoldSlugsThatCannotTakeALockHoldsNone(t *testing.T) {
	p := newTwoProcesses(t)
	takes := 0
	restore := filelock.SetFlockForTest(func(fd int, how int) error {
		if how&syscall.LOCK_UN == 0 {
			// example is taken first, keeper second.
			if takes++; takes == 2 {
				return syscall.EIO
			}
		}
		return syscall.Flock(fd, how)
	})
	t.Cleanup(restore)
	if _, release, err := p.a.HoldSlugs(timeout(t), []string{"keeper", "example"}); !errors.Is(err, ErrSlugLock) {
		release()
		t.Fatalf("HoldSlugs = %v, want ErrSlugLock", err)
	}
	restore()
	for _, m := range []*Manager{p.a, p.b} {
		_, release, err := m.Locks().TryLock("example")
		if err != nil {
			t.Fatalf("example stayed held: %v", err)
		}
		release()
	}
}

// breakLocks makes the lock folder a plain file, so no lock can be taken,
// and returns the undo.
func breakLocks(t *testing.T, p *twoProcesses) (undo func()) {
	t.Helper()
	locks := filepath.Join(p.dir, "locks")
	if err := os.RemoveAll(locks); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(locks, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(locks); err != nil {
			t.Fatal(err)
		}
	}
}

// A stop the lock refuses is not a stop: it records none, so an update or a
// restart checked before it goes on as if it never came.
func TestARefusedStopRecordsNoStop(t *testing.T) {
	p := newTwoProcesses(t)
	p.deploy(t, p.a, 2)
	checked := time.Now()
	undo := breakLocks(t, p)
	if err := p.a.Stop(timeout(t), "example"); !errors.Is(err, ErrSlugLock) {
		t.Fatalf("Stop = %v, want ErrSlugLock", err)
	}
	if err := p.a.StopCopy(timeout(t), "example", 2); !errors.Is(err, ErrSlugLock) {
		t.Fatalf("StopCopy = %v, want ErrSlugLock", err)
	}
	for _, key := range []string{"example", copyStopKey("example", 2)} {
		if p.a.stops.since(key, checked) {
			t.Errorf("a refused stop recorded a stop of %s", key)
		}
	}
	undo()
	before := p.gen(t)
	if _, _, err := p.a.DeployWallet(timeout(t), "example", map[string]string{"TOKEN": "sample-value"}, DeployOptions{CheckedAt: checked}); err != nil {
		t.Fatalf("the update checked before the refused stop: %v", err)
	}
	if p.gen(t) == before {
		t.Fatal("the update did not deploy")
	}
}

// The routed branch of Stop records the stop only once the lock is taken,
// as the direct one does: a stop the lock refuses holds no restart back.
func TestARefusedStopOfARoutedServiceRecordsNoStop(t *testing.T) {
	p := newTwoProcesses(t)
	if err := p.a.Remove(timeout(t), "example", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := p.a.DeployRouted(timeout(t), "example", exampleCreds, p.proxy); err != nil {
		t.Fatal(err)
	}
	checked := time.Now()
	undo := breakLocks(t, p)
	defer undo()
	if err := p.a.Stop(timeout(t), "example"); !errors.Is(err, ErrSlugLock) {
		t.Fatalf("Stop = %v, want ErrSlugLock", err)
	}
	if p.a.stops.since("example", checked) {
		t.Fatal("a refused stop of a routed service recorded a stop")
	}
}
