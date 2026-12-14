package runtime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// supervisedEarner deploys a native earner under p's supervisor and returns
// its managed process and pid once it runs.
func supervisedEarner(t *testing.T, p *NativeProcessProvider, slug string) (*managedProcess, int) {
	t.Helper()
	art := tarGzArtifact(t, stubBinName(), stubBinaryBytes(t))
	url := serveArtifact(t, p, art)
	svc := nativeService(slug, url, sha256hex(art), "tar.gz")
	if _, err := p.Deploy(context.Background(), slughold.MintForTest(slug), DeploySpec{Slug: slug, Service: svc, Env: stubEnv(filepath.Join(t.TempDir(), "marker"))}, nil); err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	// Read from the provider itself, not List: a test may make the registry
	// unwritable, and List reads the registry.
	var mp *managedProcess
	if !waitFor(t, 5*time.Second, func() bool {
		p.mu.Lock()
		mp = p.procs[slug]
		p.mu.Unlock()
		return mp != nil && p.procAlive(mp)
	}) {
		t.Fatal("the earner never ran")
	}
	return mp, mp.getCmd().Process.Pid
}

func waitSupervisorEnd(t *testing.T, mp *managedProcess, what string) {
	t.Helper()
	select {
	case <-mp.doneCh:
	case <-time.After(10 * time.Second):
		t.Fatalf("the old supervisor still runs after %s: it respawned a second copy", what)
	}
}

// Another Desktop process restarts the service (Stop, then Start) under its
// lock: the old child dies and the new one runs, recorded in the registry.
// The window's supervisor sees its child exit, but the registry now names
// another process, so it starts no second copy and leaves that one recorded.
func TestTheSupervisorDoesNotDuplicateARestartFromAnotherProcess(t *testing.T) {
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
	supervised, pid := supervisedEarner(t, window, "held")
	t.Cleanup(func() { _ = window.Remove(context.Background(), slughold.MintForTest("held"), "held", RemoveOptions{}) })

	helper := NewNativeProcessProvider(dir)
	settings(helper)
	h, release, err := helper.slugs.get().Lock(context.Background(), "held")
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Restart(context.Background(), h, "held", 0); err != nil {
		release()
		t.Fatalf("the helper's Restart: %v", err)
	}
	release()
	t.Cleanup(func() { _ = helper.Stop(context.Background(), slughold.MintForTest("held"), "held", 0) })
	helper.mu.Lock()
	theirs := helper.procs["held"]
	helper.mu.Unlock()
	if theirs == nil {
		t.Fatal("the helper's Restart left no process of its own")
	}
	theirPID := theirs.getCmd().Process.Pid

	waitSupervisorEnd(t, supervised, "another process's restart")
	if e := window.readRegistry().Entries["held"]; e == nil || e.PID != theirPID || e.Desired != "running" {
		t.Fatalf("registry entry %+v, want the helper's pid %d running (the window's was %d)", e, theirPID, pid)
	}
	window.mu.Lock()
	mine := window.procs["held"]
	window.mu.Unlock()
	if mine != nil && window.procAlive(mine) {
		t.Fatalf("the window runs a second copy beside the helper's")
	}
}

// The same in one process: a Start while the supervisor backs off after an
// exit launches a new child, and the old supervisor leaves it alone.
func TestTheSupervisorDoesNotDuplicateAStartInItsOwnProcess(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the child is killed by Unix signal")
	}
	p := NewNativeProcessProvider(t.TempDir())
	p.backoffMin = 10 * time.Millisecond
	p.backoffMax = 40 * time.Millisecond
	p.stopTimeout = 3 * time.Second
	p.SetSlugLocks(slughold.New(filepath.Join(t.TempDir(), "locks")))
	supervised, pid := supervisedEarner(t, p, "held")
	t.Cleanup(func() { _ = p.Remove(context.Background(), slughold.MintForTest("held"), "held", RemoveOptions{}) })

	// Under the service's lock, as a Start from the window takes it: the
	// supervisor's respawn waits for it.
	h, release, err := p.slugs.get().Lock(context.Background(), "held")
	if err != nil {
		t.Fatal(err)
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		release()
		t.Fatal(err)
	}
	_ = proc.Kill()
	if !waitFor(t, 5*time.Second, func() bool { return !p.procAlive(supervised) }) {
		release()
		t.Fatal("the killed child still runs")
	}
	if err := p.Start(context.Background(), h, "held"); err != nil {
		release()
		t.Fatalf("Start: %v", err)
	}
	release()
	p.mu.Lock()
	started := p.procs["held"]
	p.mu.Unlock()
	if started == supervised {
		t.Fatal("Start launched nothing new")
	}

	waitSupervisorEnd(t, supervised, "a Start in its own process")
	if p.procAlive(supervised) {
		t.Fatalf("the old supervisor runs a second copy (pid %d)", supervised.getCmd().Process.Pid)
	}
	if e := p.readRegistry().Entries["held"]; e == nil || e.PID != started.getCmd().Process.Pid {
		t.Fatalf("registry entry %+v, want the Start's pid %d", e, started.getCmd().Process.Pid)
	}
}

// Another Desktop process restarted the service and the OS gave its new child
// the old child's pid. The registry names that pid with the new process's
// creation time, so the supervisor still sees a process it did not start,
// and starts no second copy.
func TestTheSupervisorTellsAReusedPidApart(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the child is killed by Unix signal")
	}
	p := NewNativeProcessProvider(t.TempDir())
	p.backoffMin = 10 * time.Millisecond
	p.backoffMax = 40 * time.Millisecond
	p.stopTimeout = 3 * time.Second
	p.SetSlugLocks(slughold.New(filepath.Join(t.TempDir(), "locks")))
	supervised, pid := supervisedEarner(t, p, "held")
	t.Cleanup(func() { _ = p.Remove(context.Background(), slughold.MintForTest("held"), "held", RemoveOptions{}) })

	_, release, err := p.slugs.get().Lock(context.Background(), "held")
	if err != nil {
		t.Fatal(err)
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		release()
		t.Fatal(err)
	}
	_ = proc.Kill()
	if !waitFor(t, 5*time.Second, func() bool { return !p.procAlive(supervised) }) {
		release()
		t.Fatal("the killed child still runs")
	}
	// The other process's write: the same pid, another process.
	if err := p.mutateRegistry(func(reg *nativeRegistry) {
		e := reg.Entries["held"]
		e.CreateTime++
		e.Desired = "running"
	}); err != nil {
		release()
		t.Fatal(err)
	}
	release()

	waitSupervisorEnd(t, supervised, "another process's restart under a reused pid")
	if p.procAlive(supervised) {
		t.Fatalf("the old supervisor runs a second copy (pid %d)", supervised.getCmd().Process.Pid)
	}
}

// A redeploy whose registry write fails leaves the entry naming the child it
// replaced. The new child is still this supervisor's: after a crash it is
// respawned, not retired.
func TestARedeployWhoseRegistryWriteFailedIsStillRespawned(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the child is killed by Unix signal")
	}
	p := NewNativeProcessProvider(t.TempDir())
	p.backoffMin = 10 * time.Millisecond
	p.backoffMax = 40 * time.Millisecond
	p.stopTimeout = 3 * time.Second
	p.SetSlugLocks(slughold.New(filepath.Join(t.TempDir(), "locks")))
	supervisedEarner(t, p, "held")
	t.Cleanup(func() { _ = p.Remove(context.Background(), slughold.MintForTest("held"), "held", RemoveOptions{}) })

	// Every registry write fails from here: its temp file is a folder.
	if err := os.Mkdir(p.statePath+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(p.statePath + ".tmp") })
	mp, pid := supervisedEarner(t, p, "held")
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	_ = proc.Kill()
	if !waitFor(t, 10*time.Second, func() bool {
		c := mp.getCmd()
		return c != nil && c.Process != nil && c.Process.Pid != pid && p.procAlive(mp)
	}) {
		select {
		case <-mp.doneCh:
			t.Fatal("the supervisor retired a child it started, because its registry write had failed")
		default:
			t.Fatal("the supervisor never respawned its child")
		}
	}
}

// The supervisor's child had a pid but no creation time on record (sampling
// it failed). It died, and the OS gave its pid to another live process. An
// unknown creation time matches nothing: the supervisor starts no second
// copy beside a process it cannot tell apart from its own.
func TestAnUnknownCreationTimeDoesNotVouchForAReusedPid(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the child is killed by Unix signal")
	}
	p := NewNativeProcessProvider(t.TempDir())
	p.backoffMin = 10 * time.Millisecond
	p.backoffMax = 40 * time.Millisecond
	p.stopTimeout = 3 * time.Second
	p.SetSlugLocks(slughold.New(filepath.Join(t.TempDir(), "locks")))
	supervised, pid := supervisedEarner(t, p, "held")
	t.Cleanup(func() { _ = p.Remove(context.Background(), slughold.MintForTest("held"), "held", RemoveOptions{}) })

	// Another live process, standing in for the one the OS gave the pid to.
	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	reused := other.Process.Pid

	_, release, err := p.slugs.get().Lock(context.Background(), "held")
	if err != nil {
		t.Fatal(err)
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		release()
		t.Fatal(err)
	}
	_ = proc.Kill()
	if !waitFor(t, 5*time.Second, func() bool { return !p.procAlive(supervised) }) {
		release()
		t.Fatal("the killed child still runs")
	}
	// The record and the registry as a failed sampling leaves them, under the
	// pid the other process holds now.
	supervised.setRecorded(procIdentity{pid: reused})
	if err := p.mutateRegistry(func(reg *nativeRegistry) {
		e := reg.Entries["held"]
		e.PID, e.CreateTime, e.Desired = reused, 0, "running"
	}); err != nil {
		release()
		t.Fatal(err)
	}
	release()

	waitSupervisorEnd(t, supervised, "its pid went to another live process")
}
