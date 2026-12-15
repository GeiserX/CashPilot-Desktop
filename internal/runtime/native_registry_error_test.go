package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// mustRegistry is p's registry, read as the provider reads it.
func mustRegistry(t *testing.T, p *NativeProcessProvider) *nativeRegistry {
	t.Helper()
	reg, err := p.readRegistry()
	if err != nil {
		t.Fatalf("readRegistry: %v", err)
	}
	return reg
}

// failRegistryWrites makes every registry write of p fail from here: its
// temp file is a folder.
func failRegistryWrites(t *testing.T, p *NativeProcessProvider) {
	t.Helper()
	if err := os.Mkdir(p.statePath+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(p.statePath + ".tmp") })
}

// runningFrom reports whether a process runs binPath.
func runningFrom(t *testing.T, binPath string) bool {
	t.Helper()
	err := exec.Command("pgrep", "-f", binPath).Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false
	}
	if err != nil {
		t.Fatalf("pgrep: %v", err)
	}
	return true
}

// Only a registry that does not exist reads as empty. One that cannot be
// decoded, or holds a bare null the registry never writes, is an error, and a
// write leaves it as it is instead of putting a registry with one entry in its
// place.
func TestAnUnreadableRegistryIsAnErrorAndIsNotWrittenOver(t *testing.T) {
	for name, garbage := range map[string]string{"broken JSON": "{not json", "null": "null\n"} {
		t.Run(name, func(t *testing.T) {
			p := NewNativeProcessProvider(t.TempDir())
			if reg, err := p.readRegistry(); err != nil || len(reg.Entries) != 0 {
				t.Fatalf("absent registry = %v, %v; want empty, nil", reg, err)
			}
			if err := os.MkdirAll(p.baseDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p.statePath, []byte(garbage), 0o600); err != nil {
				t.Fatal(err)
			}
			if reg, err := p.readRegistry(); err == nil {
				t.Fatalf("a registry holding %q read as %+v, nil", garbage, reg)
			}
			if err := p.mutateRegistry(func(reg *nativeRegistry) { reg.Entries["x"] = &nativeRegistryEntry{Slug: "x"} }); err == nil {
				t.Fatalf("a write over a registry holding %q succeeded", garbage)
			}
			if got, _ := os.ReadFile(p.statePath); string(got) != garbage {
				t.Fatalf("the registry is now %q; the write replaced the entries it could not read", got)
			}
		})
	}
}

// The registry cannot be read for a while when the child crashes. That is no
// news that the service was removed or stopped: the supervisor waits and
// tries again, and respawns the child once the registry reads again.
func TestASupervisorKeepsItsChildWhileTheRegistryCannotBeRead(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the child is killed by Unix signal")
	}
	p := NewNativeProcessProvider(t.TempDir())
	p.backoffMin = 10 * time.Millisecond
	p.backoffMax = 40 * time.Millisecond
	p.maxRestarts = 0
	p.stopTimeout = 3 * time.Second
	p.SetSlugLocks(slughold.New(filepath.Join(t.TempDir(), "locks")))
	mp, pid := supervisedEarner(t, p, "held")
	t.Cleanup(func() { _ = p.Remove(context.Background(), slughold.MintForTest("held"), "held", RemoveOptions{}) })

	good, err := os.ReadFile(p.statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.statePath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	_ = proc.Kill()
	if !waitFor(t, 5*time.Second, func() bool { return !p.procAlive(mp) }) {
		t.Fatal("the killed child still runs")
	}
	// Several of the supervisor's tries find the registry unreadable.
	time.Sleep(300 * time.Millisecond)
	select {
	case <-mp.doneCh:
		t.Fatal("the supervisor retired its child because the registry could not be read")
	default:
	}
	if err := os.WriteFile(p.statePath, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if !waitFor(t, 10*time.Second, func() bool {
		c := mp.getCmd()
		return c != nil && c.Process != nil && c.Process.Pid != pid && p.procAlive(mp)
	}) {
		t.Fatal("the supervisor never respawned its child once the registry read again")
	}
}

// Start relaunches a service whose entry says stopped, and the registry write
// fails. The entry would still say stopped, and the child's supervisor would
// retire at its first crash, leaving the service down. Start fails instead,
// and leaves no child running that the registry does not name.
func TestAStartOverAStoppedEntryWhoseWriteFailsLeavesNoChild(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("pgrep finds the child")
	}
	p := NewNativeProcessProvider(t.TempDir())
	p.backoffMin = 10 * time.Millisecond
	p.backoffMax = 40 * time.Millisecond
	p.stopTimeout = 3 * time.Second
	p.SetSlugLocks(slughold.New(filepath.Join(t.TempDir(), "locks")))
	supervisedEarner(t, p, "held")
	t.Cleanup(func() { _ = p.Remove(context.Background(), slughold.MintForTest("held"), "held", RemoveOptions{}) })
	h := slughold.MintForTest("held")
	if err := p.Stop(context.Background(), h, "held", 0); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	e := mustRegistry(t, p).Entries["held"]
	if e == nil || e.Desired != "stopped" {
		t.Fatalf("entry after Stop = %+v, want stopped", e)
	}
	if runningFrom(t, e.BinPath) {
		t.Fatal("the stopped service still runs")
	}

	failRegistryWrites(t, p)
	if err := p.Start(context.Background(), h, "held"); err == nil {
		t.Fatal("Start succeeded, but the registry still says the service is stopped")
	}
	if runningFrom(t, e.BinPath) {
		t.Fatal("Start left a child running that the registry does not name")
	}
	p.mu.Lock()
	left := p.procs["held"]
	p.mu.Unlock()
	if left != nil {
		t.Fatal("the provider still supervises the child of the failed Start")
	}
}

// eventLog records a provider's supervisor events.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) record(slug, event, detail string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event+": "+detail)
}

func (l *eventLog) find(prefix string) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.events {
		if strings.HasPrefix(e, prefix) {
			return e, true
		}
	}
	return "", false
}

// supervisorGivingUp is a provider whose supervisor gives up after two failed
// respawns, with its events recorded.
func supervisorGivingUp(t *testing.T) (*NativeProcessProvider, *eventLog) {
	t.Helper()
	p := NewNativeProcessProvider(t.TempDir())
	p.backoffMin = 10 * time.Millisecond
	p.backoffMax = 40 * time.Millisecond
	p.maxRestarts = 2
	p.stopTimeout = 3 * time.Second
	p.SetSlugLocks(slughold.New(filepath.Join(t.TempDir(), "locks")))
	events := &eventLog{}
	p.SetEventRecorder(events.record)
	return p, events
}

// A respawn whose pid write fails would run a child the registry on disk
// does not name. The child goes, and the respawn counts as a failed one:
// after maxRestarts of them the supervisor gives up, and no child is left.
func TestARespawnWhosePidWriteFailsLeavesNoChildAndCountsAsFailed(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("pgrep finds the child")
	}
	p, events := supervisorGivingUp(t)
	mp, pid := supervisedEarner(t, p, "held")
	t.Cleanup(func() { _ = p.Remove(context.Background(), slughold.MintForTest("held"), "held", RemoveOptions{}) })
	binPath := mustRegistry(t, p).Entries["held"].BinPath

	failRegistryWrites(t, p)
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	_ = proc.Kill()
	select {
	case <-mp.doneCh:
	case <-time.After(10 * time.Second):
		t.Fatal("the supervisor never gave up: a respawn whose pid write failed counted as a good one")
	}
	if e, ok := events.find("restarted"); ok {
		t.Fatalf("event %q: a respawn whose pid write failed counted as a restart", e)
	}
	if _, ok := events.find("restart_error: gave up after 2 restarts"); !ok {
		t.Fatalf("events %v, want the supervisor to give up after 2 restarts", events.events)
	}
	if runningFrom(t, binPath) {
		t.Fatal("a respawned child the registry does not name still runs")
	}
}

// The registry cannot be read for good. The supervisor gives up, and its
// event names the file and what to do about it, which is what the person
// sees in the service's history.
func TestTheSupervisorsGiveUpNamesTheUnreadableRegistry(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the child is killed by Unix signal")
	}
	p, events := supervisorGivingUp(t)
	mp, pid := supervisedEarner(t, p, "held")
	t.Cleanup(func() {
		_ = os.Remove(p.statePath)
		_ = p.Remove(context.Background(), slughold.MintForTest("held"), "held", RemoveOptions{})
	})
	if err := os.WriteFile(p.statePath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	_ = proc.Kill()
	select {
	case <-mp.doneCh:
	case <-time.After(10 * time.Second):
		t.Fatal("the supervisor never gave up")
	}
	e, ok := events.find("restart_error: gave up")
	if !ok {
		t.Fatalf("events %v, want the supervisor to give up", events.events)
	}
	for _, want := range []string{p.statePath, "move that file aside"} {
		if !strings.Contains(e, want) {
			t.Fatalf("give-up event %q does not say %q", e, want)
		}
	}
}
