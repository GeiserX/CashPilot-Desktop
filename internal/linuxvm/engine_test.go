package linuxvm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	"github.com/GeiserX/CashPilot-Desktop/internal/workerapi"
)

// fakeWorker is the guest's worker as the engine sees it.
type fakeWorker struct {
	mu        sync.Mutex
	status    WorkerStatus
	statusErr error
	list      []Container
	listErr   error
	calls     int
	targets   []string
	keyPaths  []string
	// The writes' script, and what was asked.
	state      func(slug string) (workerapi.DeployTargetState, error)
	deploy     func(ctx context.Context, slug string) (workerapi.DeployResult, error)
	remove     func(slug string) (RemoveReply, error)
	stateCalls []string
	deploys    []workerapi.DeploySpec
	timeouts   []time.Duration
	removes    []string
}

func (f *fakeWorker) Status(context.Context) (WorkerStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.status, f.statusErr
}

func (f *fakeWorker) Containers(context.Context) ([]Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.list, f.listErr
}

// DeployState, DeployChecked and Remove answer through the lab's script
// (place_test.go). With none set, each refuses, and records the call.
func (f *fakeWorker) DeployState(_ context.Context, slug string) (workerapi.DeployTargetState, error) {
	f.mu.Lock()
	f.stateCalls = append(f.stateCalls, slug)
	fn := f.state
	f.mu.Unlock()
	if fn == nil {
		return workerapi.DeployTargetState{}, errors.New("the lab has no deploy state")
	}
	return fn(slug)
}

func (f *fakeWorker) DeployChecked(ctx context.Context, slug string, spec workerapi.DeploySpec, timeout time.Duration) (workerapi.DeployResult, error) {
	f.mu.Lock()
	f.deploys = append(f.deploys, spec)
	f.timeouts = append(f.timeouts, timeout)
	fn := f.deploy
	f.mu.Unlock()
	if fn == nil {
		return workerapi.DeployResult{}, errors.New("the lab deploys nothing")
	}
	return fn(ctx, slug)
}

func (f *fakeWorker) Remove(_ context.Context, slug string) (RemoveReply, error) {
	f.mu.Lock()
	f.removes = append(f.removes, slug)
	fn := f.remove
	f.mu.Unlock()
	if fn == nil {
		return RemoveReply{}, errors.New("the lab removes nothing")
	}
	return fn(slug)
}

// run is one root call the lab answered.
type run struct {
	stdout, stderr string
	exit           int
	err            error
	// before runs inside the call, as root would act while pkexec waits.
	before func()
}

// engineLab is an engine over a temporary root, with a fake /proc, a fake
// worker and a fake pkexec that records every argv.
type engineLab struct {
	t        *testing.T
	root     string
	cache    string
	key      string
	now      time.Time
	uptime   float64
	lockHeld bool
	host     HostView
	worker   *fakeWorker
	argvs    [][]string
	next     []run
	lookErr  error
	copies   allow.Scan
	copyErr  error
	// seen are the install_ids InstallSeen was told; seenLines is what it
	// answers.
	seen      []string
	seenLines []string
	e         *Engine
}

func newEngineLab(t *testing.T) *engineLab {
	t.Helper()
	l := &engineLab{
		t: t, root: t.TempDir(), cache: t.TempDir(), key: keyFixture(t, 11),
		now: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC), uptime: fixtureUptime,
		host:   HostView{MainDefault: routep("eth0", "192.0.2.1"), Addrs: []string{"192.0.2.10", "198.51.100.7"}},
		worker: &fakeWorker{status: WorkerStatus{ClientID: "c-1", DockerAvailable: true}, list: []Container{{Slug: "repocket", Name: "cashpilot-repocket", ContainerID: "0123456789ab"}}},
	}
	// This computer can host the VM.
	l.mkdir(SystemdDir)
	l.writeFile(KVMDevice, "", 0o644)
	l.e = NewEngineWith(Deps{
		Root:       l.root,
		Now:        func() time.Time { return l.now },
		Uptime:     func() (float64, error) { return l.uptime, nil },
		BootID:     func() (string, error) { return fixtureBootID, nil },
		Getuid:     func() int { return fixtureUID },
		Arch:       "amd64",
		CharDevice: func(p string) bool { _, err := os.Stat(p); return err == nil },
		LockHeld: func(p string) (bool, error) {
			if p != filepath.Join(l.root, filepath.FromSlash(InstallLock)) {
				t.Errorf("the lock is read at %s", p)
			}
			return l.lockHeld, nil
		},
		HostView: func(netBase string) (HostView, error) {
			if netBase != fixtureNetBase {
				t.Errorf("own view read without the guest's base, %q", netBase)
			}
			return l.host, nil
		},
		Worker: func(tg Target, keyPath string, uid int) Worker {
			l.worker.mu.Lock()
			l.worker.targets = append(l.worker.targets, tg.URL)
			l.worker.keyPaths = append(l.worker.keyPaths, keyPath)
			l.worker.mu.Unlock()
			return l.worker
		},
		Run: func(_ context.Context, argv []string) ([]byte, []byte, int, error) {
			l.argvs = append(l.argvs, slices.Clone(argv))
			if len(l.next) == 0 {
				t.Fatalf("unexpected root call %q", argv)
			}
			r := l.next[0]
			l.next = l.next[1:]
			if r.before != nil {
				r.before()
			}
			return []byte(r.stdout), []byte(r.stderr), r.exit, r.err
		},
		LookPath:   func(f string) (string, error) { return "/usr/bin/" + f, l.lookErr },
		CacheDir:   func() (string, error) { return l.cache, nil },
		HostCopies: func(context.Context) (allow.Scan, error) { return l.copies, l.copyErr },
		InstallSeen: func(id string) []string {
			l.seen = append(l.seen, id)
			return l.seenLines
		},
		Poll: time.Millisecond,
	})
	return l
}

func (l *engineLab) path(p string) string { return filepath.Join(l.root, filepath.FromSlash(p)) }

func (l *engineLab) mkdir(p string) {
	l.t.Helper()
	if err := os.MkdirAll(l.path(p), 0o755); err != nil {
		l.t.Fatal(err)
	}
}

func (l *engineLab) writeFile(p, content string, mode os.FileMode) {
	l.t.Helper()
	if err := os.MkdirAll(filepath.Dir(l.path(p)), 0o755); err != nil {
		l.t.Fatal(err)
	}
	_ = os.Chmod(l.path(p), 0o600)
	if err := os.WriteFile(l.path(p), []byte(content), mode); err != nil {
		l.t.Fatal(err)
	}
	if err := os.Chmod(l.path(p), mode); err != nil {
		l.t.Fatal(err)
	}
}

func (l *engineLab) writeJSON(p string, v any) {
	l.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		l.t.Fatal(err)
	}
	l.writeFile(p, string(b), 0o644)
}

// built leaves what a finished install leaves: the folder, install.json,
// the key, the wrapper, the script, and a fresh status.json with a green
// proof of the gen in force.
func (l *engineLab) built() {
	l.mkdir(DesktopDir)
	l.writeJSON(InstallFile, installFixture(l.t))
	l.writeFile(KeyFile, l.key, 0o400)
	l.writeFile(Wrapper, "#!/bin/sh\n", 0o755)
	l.writeFile(InstalledScript, "#!/bin/bash\n", 0o755)
	l.writeJSON(StatusFile, statusFixture(l.t))
}

func (l *engineLab) status() securevm.Status { return l.e.Status(context.Background()) }

// undoRefuses is Undo refusing with want before any root call (the lab fails
// on one).
func undoRefuses(t *testing.T, l *engineLab, want string) {
	t.Helper()
	if want == "" {
		t.Fatal("no refusal to expect")
	}
	if _, err := l.e.Undo(context.Background(), nil); err == nil || err.Error() != want || len(l.argvs) != 0 {
		t.Fatalf("Undo = %v, root calls %q; want %q", err, l.argvs, want)
	}
}

func TestStatusReadsHeldFromRootsFiles(t *testing.T) {
	l := newEngineLab(t)
	l.built()
	st := l.status()
	if !st.Installed || st.Fence != securevm.FenceHeld || st.Network != securevm.NetConnected || st.Platform != "linux" || !st.NoScreen {
		t.Fatalf("status %+v", st)
	}
	if st.Proof == nil || !st.Proof.Green || st.Cost.MemoryGB != 2 || st.Cost.Cores != 2 || st.Cost.DiskGB != 20 {
		t.Fatalf("proof %+v cost %+v", st.Proof, st.Cost)
	}
	if len(l.worker.targets) != 1 || l.worker.targets[0] != "http://10.213.0.6:8081" || l.worker.keyPaths[0] != l.path(KeyFile) {
		t.Fatalf("the worker was asked at %q with the key at %q", l.worker.targets, l.worker.keyPaths)
	}
}

// Desktop keeps its worker reply for at most 10 s, and drops it when gen,
// the tap, the guest, the boot or the install changes.
func TestTheWorkerReplyIsCachedTenSecondsAtMost(t *testing.T) {
	l := newEngineLab(t)
	l.built()
	l.status()
	l.status()
	if l.worker.calls != 1 {
		t.Fatalf("two reads in the same second asked the worker %d times", l.worker.calls)
	}
	l.now = l.now.Add(WorkerFresh + time.Second)
	l.status()
	if l.worker.calls != 2 {
		t.Fatalf("a reply older than 10 s was reused (%d calls)", l.worker.calls)
	}
	s := statusFixture(t)
	s.Gen++
	s.Proof.Gen++
	l.writeJSON(StatusFile, s)
	l.status()
	if l.worker.calls != 3 {
		t.Fatalf("a new gen reused the old reply (%d calls)", l.worker.calls)
	}
	// With the tap down, nothing asks the worker, and the network is not
	// connected whatever the cache holds.
	s.Tap = TapDown
	l.writeJSON(StatusFile, s)
	if st := l.status(); st.Network == securevm.NetConnected || l.worker.calls != 3 {
		t.Fatalf("tap down: network %q after %d calls", st.Network, l.worker.calls)
	}
}

// heldWorker answers Status only once the test releases it, after it says
// the call came in.
type heldWorker struct {
	entered, release chan struct{}
	status           WorkerStatus
	err              error
}

func (h *heldWorker) Status(context.Context) (WorkerStatus, error) {
	if h.entered != nil {
		close(h.entered)
		<-h.release
	}
	return h.status, h.err
}

func (h *heldWorker) Containers(context.Context) ([]Container, error) { return nil, nil }

// The placement calls are never made here.
func (h *heldWorker) DeployState(context.Context, string) (workerapi.DeployTargetState, error) {
	return workerapi.DeployTargetState{}, errors.New("not in this test")
}
func (h *heldWorker) DeployChecked(context.Context, string, workerapi.DeploySpec, time.Duration) (workerapi.DeployResult, error) {
	return workerapi.DeployResult{}, errors.New("not in this test")
}
func (h *heldWorker) Remove(context.Context, string) (RemoveReply, error) {
	return RemoveReply{}, errors.New("not in this test")
}

func TestTheLaterWorkerCallKeepsTheCache(t *testing.T) {
	failed := errors.New("worker gone")
	for _, c := range []struct {
		name         string
		first, later *heldWorker
		wantErr      error
	}{
		// The first call times out after a later one got an answer.
		{"an older failure", &heldWorker{err: failed}, &heldWorker{status: WorkerStatus{ClientID: "c-1"}}, nil},
		// The first call answers after a later one saw the worker die.
		{"an older answer", &heldWorker{status: WorkerStatus{ClientID: "c-1"}}, &heldWorker{err: failed}, failed},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newEngineLab(t)
			l.built()
			var mu sync.Mutex
			now := l.now
			setNow := func(d time.Duration) { mu.Lock(); now = l.now.Add(d); mu.Unlock() }
			workers := []Worker{c.first, c.later}
			calls := 0
			l.e.d.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
			l.e.d.Worker = func(Target, string, int) Worker {
				mu.Lock()
				defer mu.Unlock()
				calls++
				if len(workers) == 0 {
					t.Error("a third worker call")
					return c.later
				}
				w := workers[0]
				workers = workers[1:]
				return w
			}
			c.first.entered, c.first.release = make(chan struct{}), make(chan struct{})
			done := make(chan Readings, 1)
			go func() { done <- l.e.read(context.Background()) }()
			<-c.first.entered
			setNow(time.Second)
			if r := l.e.read(context.Background()); r.WorkerErr != c.wantErr {
				t.Fatalf("the later call read %v", r.WorkerErr)
			}
			close(c.first.release)
			<-done
			setNow(1500 * time.Millisecond)
			r := l.e.read(context.Background())
			if calls != 2 {
				t.Fatalf("%d worker calls", calls)
			}
			if r.WorkerErr != c.wantErr || (c.wantErr == nil) != (r.Worker != nil) || r.WorkerAge != 500*time.Millisecond {
				t.Fatalf("the cache kept the older call: worker %v, err %v, age %v", r.Worker, r.WorkerErr, r.WorkerAge)
			}
		})
	}
}

// listingHeldWorker is a heldWorker whose listing is list.
type listingHeldWorker struct {
	*heldWorker
	list []Container
}

func (h listingHeldWorker) Containers(context.Context) ([]Container, error) { return h.list, nil }

// A listing that succeeded reaches UndoPlan even when a later read, which
// failed, keeps the cache: the cache keeps the later error, and UndoPlan the
// older listing. A later listing that succeeds, an empty one too, still
// replaces it.
func TestAnOlderListingStillReachesUndo(t *testing.T) {
	failed := errors.New("worker gone")
	listed := []Container{{Slug: "honeygain", Name: "cashpilot-honeygain", ContainerID: "0123456789ab"}}
	for _, c := range []struct {
		name        string
		later       Worker
		wantErr     error
		wantEarners []string
	}{
		{"a later failure", &heldWorker{err: failed}, failed, []string{"honeygain"}},
		{"a later empty listing", listingHeldWorker{&heldWorker{status: WorkerStatus{ClientID: "c-1"}}, []Container{}}, nil, []string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newEngineLab(t)
			l.built()
			var mu sync.Mutex
			now := l.now
			setNow := func(d time.Duration) { mu.Lock(); now = l.now.Add(d); mu.Unlock() }
			first := listingHeldWorker{&heldWorker{status: WorkerStatus{ClientID: "c-1"}, entered: make(chan struct{}), release: make(chan struct{})}, listed}
			workers := []Worker{first, c.later}
			l.e.d.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
			l.e.d.Worker = func(Target, string, int) Worker {
				mu.Lock()
				defer mu.Unlock()
				if len(workers) == 0 {
					t.Error("a third worker call")
					return c.later
				}
				w := workers[0]
				workers = workers[1:]
				return w
			}
			done := make(chan Readings, 1)
			go func() { done <- l.e.read(context.Background()) }()
			<-first.entered
			setNow(time.Second)
			if r := l.e.read(context.Background()); r.WorkerErr != c.wantErr {
				t.Fatalf("the later call read %v", r.WorkerErr)
			}
			close(first.release)
			if r := <-done; !r.ListingOK || len(r.Listing) != 1 {
				t.Fatalf("the older call listed %+v, ok %v", r.Listing, r.ListingOK)
			}
			setNow(1500 * time.Millisecond)
			plan, err := l.e.UndoPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(plan.Earners, c.wantEarners) {
				t.Fatalf("UndoPlan names %q, want %q", plan.Earners, c.wantEarners)
			}
			if r := l.e.read(context.Background()); r.WorkerErr != c.wantErr {
				t.Fatalf("the cache now reads %v", r.WorkerErr)
			}
		})
	}
}

func TestStatusFromRootsFilesRowByRow(t *testing.T) {
	t.Run("nothing installed", func(t *testing.T) {
		l := newEngineLab(t)
		if st := l.status(); !st.Available || st.Installed || st.Leftovers || st.Network != securevm.NetAbsent {
			t.Fatalf("%+v", st)
		}
	})
	t.Run("no kvm", func(t *testing.T) {
		l := newEngineLab(t)
		if err := os.Remove(l.path(KVMDevice)); err != nil {
			t.Fatal(err)
		}
		if st := l.status(); st.Available || st.Unavailable != i18n.T("go.linuxvm.needKVM") {
			t.Fatalf("%+v", st)
		}
	})
	t.Run("server mode", func(t *testing.T) {
		l := newEngineLab(t)
		l.writeFile(ServerUnit, "[Unit]\n", 0o600)
		if st := l.status(); st.Available || st.Unavailable != i18n.T("go.linuxvm.serverInstall") {
			t.Fatalf("%+v", st)
		}
	})
	t.Run("leftover folder", func(t *testing.T) {
		l := newEngineLab(t)
		l.mkdir(DesktopDir)
		if st := l.status(); !st.Leftovers || st.Installed {
			t.Fatalf("%+v", st)
		}
	})
	t.Run("install running", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		in := installFixture(t)
		in.Phase, in.Step = PhaseInstalling, "packages"
		l.writeJSON(InstallFile, in)
		l.lockHeld = true
		if st := l.status(); st.Busy != "install" || st.Step != i18n.T("go.linuxvm.step.packages") {
			t.Fatalf("%+v", st)
		}
		l.lockHeld = false
		if st := l.status(); !st.Unfinished || st.Busy != "" {
			t.Fatalf("%+v", st)
		}
	})
	t.Run("unparsable install.json", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		l.writeFile(InstallFile, "{", 0o644)
		// No owner can be read: it may be another user's, so no Undo.
		st := l.status()
		if st.Available || st.Unfinished || st.Installed || st.Fence == securevm.FenceHeld {
			t.Fatalf("%+v", st)
		}
		undoRefuses(t, l, st.Unavailable)
	})
	t.Run("a newer install.json with a null owner", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		b, err := json.Marshal(installFixture(t))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		m["schema"], m["owner_uid"] = 2, nil
		l.writeJSON(InstallFile, m)
		st := l.status()
		// installOwnerUnread, which names the sudo line, not otherUser.
		if st.Available || !strings.Contains(st.Unavailable, SudoCommand(VerbRemove)) {
			t.Fatalf("%+v", st)
		}
		undoRefuses(t, l, st.Unavailable)
	})
	// A newer script's install.json: schema 2 and a field more. Its owner
	// still decides.
	newer := func(l *engineLab, owner int) {
		b, err := json.Marshal(installFixture(t))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		m["schema"], m["owner_uid"], m["a_newer_field"] = 2, owner, true
		l.writeJSON(InstallFile, m)
	}
	t.Run("a newer install.json of this user", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		newer(l, fixtureUID)
		if st := l.status(); !st.Available || !st.Unfinished || st.Installed {
			t.Fatalf("%+v", st)
		}
	})
	t.Run("a newer install.json of another user", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		newer(l, fixtureUID+1)
		if st := l.status(); st.Available || st.Unavailable != i18n.T("go.linuxvm.otherUser") || st.Unfinished {
			t.Fatalf("%+v", st)
		}
		undoRefuses(t, l, i18n.T("go.linuxvm.otherUser"))
	})
	t.Run("a symlinked status.json", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		real := filepath.Join(t.TempDir(), "status.json")
		b, _ := os.ReadFile(l.path(StatusFile))
		if err := os.WriteFile(real, b, 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(l.path(StatusFile))
		if err := os.Symlink(real, l.path(StatusFile)); err != nil {
			t.Skip(err)
		}
		if st := l.status(); st.Fence != securevm.FenceUnknown || st.Network != securevm.NetUnknown {
			t.Fatalf("%+v", st)
		}
	})
	t.Run("a stale status", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		l.uptime += 200
		if st := l.status(); st.Fence != securevm.FenceUnknown || st.Network != securevm.NetUnknown {
			t.Fatalf("%+v", st)
		}
	})
}

// Every root call is exactly [pkexec, wrapper, verb]: never the key, never its
// path, never a value from a file the user can write.
func TestKeyNeverInArgv(t *testing.T) {
	l := newEngineLab(t)
	l.built()
	removed := `{"removed": ["the guest"], "kept": [], "left": []}`
	l.next = []run{{}, {}, {stdout: removed}, {exit: 127}}
	ctx := context.Background()
	if err := l.e.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := l.e.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := l.e.Undo(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := l.e.Verify(ctx, nil); err != nil {
		t.Fatal(err)
	}
	_ = l.e.Start(ctx)
	want := [][]string{
		{"pkexec", Wrapper, VerbStart}, {"pkexec", Wrapper, VerbStop},
		{"pkexec", Wrapper, VerbRemove}, {"pkexec", Wrapper, VerbStart},
	}
	if len(l.argvs) != len(want) {
		t.Fatalf("root calls %q, want %q", l.argvs, want)
	}
	for i, argv := range l.argvs {
		if !slices.Equal(argv, want[i]) {
			t.Errorf("root call %d is %q, want %q", i, argv, want[i])
		}
		for _, a := range argv {
			if strings.Contains(a, l.key) || strings.Contains(a, "worker.key") || strings.Contains(a, l.root) {
				t.Errorf("root call %q carries the key, its path or a user path", argv)
			}
		}
	}
	// The sudo line for a 127 carries no key either.
	if cmd := l.status().AdminCommand; cmd != SudoCommand(VerbStart) {
		t.Fatalf("admin command %q", cmd)
	}
}

func TestWrapperExitCodesMapToWhatThePageSays(t *testing.T) {
	cases := []struct {
		name     string
		run      run
		lookErr  error
		noScript bool
		wantErr  string
		admin    string
	}{
		{name: "0 is done", run: run{}},
		{name: "1 with the script's reason", run: run{exit: 1, stderr: "x\ncashpilot-vm: not installed\n"},
			wantErr: i18n.T("go.linuxvm.failed", "code", 1, "detail", "cashpilot-vm: not installed")},
		{name: "1 with no stderr", run: run{exit: 1}, wantErr: i18n.T("go.linuxvm.failedSilent", "code", 1)},
		{name: "2 is the wrapper refusing", run: run{exit: 2}, wantErr: i18n.T("go.linuxvm.badWrapper", "code", 2)},
		{name: "3 is no Desktop folder", run: run{exit: 3}, wantErr: i18n.T("go.linuxvm.badWrapper", "code", 3)},
		{name: "126 is cancelled", run: run{exit: 126}, wantErr: i18n.T("go.linuxvm.adminCancelled")},
		{name: "127 is no agent", run: run{exit: 127},
			wantErr: i18n.T("go.linuxvm.noAgent", "command", SudoCommand(VerbStop)), admin: SudoCommand(VerbStop)},
		{name: "127 with the script gone is a broken install", run: run{exit: 127}, noScript: true,
			wantErr: i18n.T("go.linuxvm.brokenInstall")},
		{name: "pkexec missing", lookErr: exec.ErrNotFound,
			wantErr: i18n.T("go.linuxvm.noAgent", "command", SudoCommand(VerbStop)), admin: SudoCommand(VerbStop)},
		{name: "pkexec vanished between look and run", run: run{exit: -1, err: exec.ErrNotFound},
			wantErr: i18n.T("go.linuxvm.noAgent", "command", SudoCommand(VerbStop)), admin: SudoCommand(VerbStop)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newEngineLab(t)
			l.built()
			if c.noScript {
				_ = os.Remove(l.path(InstalledScript))
			}
			l.lookErr = c.lookErr
			if c.lookErr == nil {
				l.next = []run{c.run}
			}
			err := l.e.Stop(context.Background())
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != c.wantErr {
				t.Fatalf("error %q, want %q", got, c.wantErr)
			}
			st := l.status()
			if st.AdminCommand != c.admin {
				t.Fatalf("admin command %q, want %q", st.AdminCommand, c.admin)
			}
			if c.lookErr != nil && len(l.argvs) != 0 {
				t.Fatalf("ran %q without pkexec", l.argvs)
			}
			if c.admin != "" {
				// The sudo line stays until the next action.
				l.next, l.lookErr = []run{{}}, nil
				if err := l.e.Start(context.Background()); err != nil {
					t.Fatal(err)
				}
				if st := l.status(); st.AdminCommand != "" {
					t.Fatalf("the sudo line outlived the next action: %q", st.AdminCommand)
				}
			}
		})
	}
}

func TestUndoReadsOnlyThisRunsResult(t *testing.T) {
	stale := `{"removed": ["an older remove"], "kept": [], "left": ["something old"]}`
	fresh := `{"removed": ["the guest", "the worker key"], "kept": [{"what": "IPv4 forwarding, which the install turned on", "undo": "sudo sysctl -w net.ipv4.ip_forward=0"}], "left": []}`
	// cut is a stdout that remove started but that does not parse: only then
	// does remove.json count, and only by its identity.
	cut := `{"removed": ["the gu`
	writeRemove := func(l *engineLab, body string, at time.Time) {
		l.writeFile(RemoveFile, body, 0o644)
		if err := os.Chtimes(l.path(RemoveFile), at, at); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("a fresh remove.json on exit 0", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		l.next = []run{{stdout: cut, before: func() { writeRemove(l, fresh, l.now.Add(time.Second)) }}}
		res, err := l.e.Undo(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		want := securevm.RemoveResult{Removed: []string{"the guest", "the worker key"},
			Kept: []string{"IPv4 forwarding, which the install turned on: sudo sysctl -w net.ipv4.ip_forward=0"}, Left: []string{}}
		if !slices.Equal(res.Removed, want.Removed) || !slices.Equal(res.Kept, want.Kept) || len(res.Left) != 0 {
			t.Fatalf("result %+v, want %+v", res, want)
		}
	})
	t.Run("an older remove.json is not this run's", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		writeRemove(l, stale, l.now.Add(-time.Minute))
		l.next = []run{{stdout: fresh}}
		res, err := l.e.Undo(context.Background(), nil)
		if err != nil || slices.Contains(res.Removed, "an older remove") || len(res.Removed) != 2 {
			t.Fatalf("result %+v, %v; want stdout's", res, err)
		}
	})
	// The wall clock stepped back after an earlier Undo: the old file's mtime
	// is now ahead. Its identity has not changed, so it is not this run's.
	t.Run("an older remove.json with an mtime ahead of the clock", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		writeRemove(l, stale, time.Now().Add(time.Hour))
		l.next = []run{{exit: 1, stdout: cut, stderr: "cashpilot-vm: the guard lock is busy\n"}}
		res, err := l.e.Undo(context.Background(), nil)
		if len(res.Removed)+len(res.Kept)+len(res.Left) != 0 ||
			err == nil || err.Error() != i18n.T("go.linuxvm.failed", "code", 1, "detail", "cashpilot-vm: the guard lock is busy") {
			t.Fatalf("result %+v, %v; want no result and the stderr line", res, err)
		}
	})
	// Another remove rewrote remove.json after this one printed its result:
	// remove's own stdout is this run's.
	t.Run("stdout wins over a remove.json another run wrote", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		l.next = []run{{stdout: fresh, before: func() { writeRemove(l, stale, time.Now()) }}}
		res, err := l.e.Undo(context.Background(), nil)
		if err != nil || slices.Contains(res.Removed, "an older remove") || len(res.Removed) != 2 {
			t.Fatalf("result %+v, %v; want stdout's", res, err)
		}
	})
	// A stdout cut short: a remove.json that replaced the one noted before
	// counts, whatever its mtime says.
	t.Run("a replaced remove.json counts with an mtime in the past", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		writeRemove(l, stale, l.now.Add(-time.Hour))
		l.next = []run{{stdout: cut, before: func() {
			tmp := l.path(RemoveFile) + ".new"
			if err := os.WriteFile(tmp, []byte(fresh), 0o644); err != nil {
				t.Fatal(err)
			}
			old := l.now.Add(-2 * time.Hour)
			if err := os.Chtimes(tmp, old, old); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(tmp, l.path(RemoveFile)); err != nil {
				t.Fatal(err)
			}
		}}}
		res, err := l.e.Undo(context.Background(), nil)
		if err != nil || len(res.Removed) != 2 {
			t.Fatalf("result %+v, %v; want the new file's", res, err)
		}
	})
	// A second remove that left the same items writes the same bytes through
	// a rename: same size, and here the same mtime too. The new inode and
	// change time make it this run's.
	t.Run("a replaced remove.json with the same bytes and mtime counts", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		at := l.now.Add(-time.Hour)
		writeRemove(l, fresh, at)
		// Only the inode and change time tell the two apart, and only Linux
		// and macOS read them. The engine itself runs only on Linux.
		if !noteFile(l.path(RemoveFile)).stamped {
			t.Skip("no inode or change time on this system")
		}
		l.next = []run{{stdout: cut, before: func() {
			tmp := l.path(RemoveFile) + ".new"
			if err := os.WriteFile(tmp, []byte(fresh), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(tmp, at, at); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(tmp, l.path(RemoveFile)); err != nil {
				t.Fatal(err)
			}
		}}}
		res, err := l.e.Undo(context.Background(), nil)
		if err != nil || len(res.Removed) != 2 || len(res.Kept) != 1 {
			t.Fatalf("result %+v, %v; want the new file's", res, err)
		}
	})
	// The same inode rewritten in place to the same size and mtime: only its
	// change time moved, and that is enough where Desktop can read it.
	t.Run("a remove.json rewritten in place counts by its change time", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		at := l.now.Add(-time.Hour)
		writeRemove(l, fresh, at)
		other := strings.Replace(fresh, "the guest", "the Guest", 1)
		if len(other) != len(fresh) || other == fresh {
			t.Fatal("the two bodies must differ at the same size")
		}
		before := noteFile(l.path(RemoveFile))
		if !before.stamped {
			t.Skip("no change time on this system")
		}
		l.next = []run{{stdout: cut, before: func() {
			// The kernel's clock for ctime can be coarse: write until it
			// moves, so the test never hangs on one tick.
			for deadline := time.Now().Add(5 * time.Second); ; {
				f, err := os.OpenFile(l.path(RemoveFile), os.O_WRONLY|os.O_TRUNC, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, werr := f.WriteString(other)
				if err := errors.Join(werr, f.Close(), os.Chtimes(l.path(RemoveFile), at, at)); err != nil {
					t.Fatal(err)
				}
				now := noteFile(l.path(RemoveFile))
				if now.ino != before.ino || now.size != before.size || !now.fi.ModTime().Equal(before.fi.ModTime()) {
					t.Fatalf("not the same inode, size and mtime: %+v vs %+v", now, before)
				}
				if now.ctime != before.ctime {
					return
				}
				if time.Now().After(deadline) {
					t.Fatal("the change time never moved")
				}
				time.Sleep(5 * time.Millisecond)
			}
		}}}
		res, err := l.e.Undo(context.Background(), nil)
		if err != nil || !slices.Contains(res.Removed, "the Guest") {
			t.Fatalf("result %+v, %v; want the rewritten file's", res, err)
		}
	})
	// remove.json could not be noted before the run (its folder unreadable),
	// and the old file reads fine after it: Desktop cannot prove it is new,
	// so there is no result.
	t.Run("a remove.json not noted before never counts", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads a mode 000 folder")
		}
		l := newEngineLab(t)
		l.built()
		writeRemove(l, stale, l.now.Add(-time.Minute))
		dir := l.path(StatusDir)
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		if id := noteFile(l.path(RemoveFile)); id.state != "unread" {
			t.Skipf("a mode 000 folder still reads here (%s)", id.state)
		}
		l.next = []run{{stdout: cut, before: func() {
			if err := os.Chmod(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}}}
		res, err := l.e.Undo(context.Background(), nil)
		if len(res.Removed)+len(res.Kept)+len(res.Left) != 0 || err == nil || err.Error() != i18n.T("go.linuxvm.noResult") {
			t.Fatalf("result %+v, %v; want no result", res, err)
		}
	})
	for _, exit := range []int{126, 2, 3} {
		t.Run(fmt.Sprintf("exit %d never reads remove.json", exit), func(t *testing.T) {
			l := newEngineLab(t)
			l.built()
			// Even one with a new mtime: the script never ran.
			l.next = []run{{exit: exit, stdout: fresh, before: func() { writeRemove(l, stale, l.now.Add(time.Second)) }}}
			res, err := l.e.Undo(context.Background(), nil)
			if err == nil || len(res.Removed)+len(res.Kept)+len(res.Left) != 0 {
				t.Fatalf("exit %d: result %+v, %v", exit, res, err)
			}
		})
	}
	t.Run("a die before any result, with the lock held", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		writeRemove(l, stale, l.now.Add(-time.Minute))
		l.lockHeld = true
		l.next = []run{{exit: 1, stderr: "cashpilot-vm: an install is still running; nothing was changed\n"}}
		res, err := l.e.Undo(context.Background(), nil)
		if err == nil || err.Error() != i18n.T("go.linuxvm.otherRunning") || len(res.Removed)+len(res.Left) != 0 {
			t.Fatalf("result %+v, %v", res, err)
		}
	})
	t.Run("a die before any result, lock free", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		l.next = []run{{exit: 1, stderr: "cashpilot-vm: the fence lock is busy\n"}}
		_, err := l.e.Undo(context.Background(), nil)
		if err == nil || err.Error() != i18n.T("go.linuxvm.failed", "code", 1, "detail", "cashpilot-vm: the fence lock is busy") {
			t.Fatalf("%v", err)
		}
	})
	// This run died on the install lock before it printed anything; the
	// lock holder, another remove, then wrote its own remove.json. An empty
	// stdout says this run has no result, whatever the file's identity says.
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("another remove's result after a lock die is not this run's (lock held %v)", held), func(t *testing.T) {
			l := newEngineLab(t)
			l.built()
			l.lockHeld = held
			line := "cashpilot-vm: an install is still running; nothing was changed. Run remove again once it has ended"
			l.next = []run{{exit: 1, stderr: line + "\n", before: func() { writeRemove(l, fresh, l.now.Add(time.Second)) }}}
			res, err := l.e.Undo(context.Background(), nil)
			want := i18n.T("go.linuxvm.failed", "code", 1, "detail", line)
			if held {
				want = i18n.T("go.linuxvm.otherRunning")
			}
			if len(res.Removed)+len(res.Kept)+len(res.Left) != 0 || err == nil || err.Error() != want {
				t.Fatalf("result %+v, %v; want no result and %q", res, err, want)
			}
		})
	}
	t.Run("exit 1 with leftovers", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		left := `{"removed": [], "kept": [], "left": ["the guest (it could not be cut off, so its fence stays)"]}`
		l.next = []run{{exit: 1, stdout: cut, before: func() { writeRemove(l, left, l.now) }}}
		res, err := l.e.Undo(context.Background(), nil)
		if len(res.Left) != 1 || err == nil || err.Error() != i18n.T("go.linuxvm.leftBehind") {
			t.Fatalf("result %+v, %v", res, err)
		}
	})
	t.Run("exit 0 with no result", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		l.next = []run{{}}
		if _, err := l.e.Undo(context.Background(), nil); err == nil || err.Error() != i18n.T("go.linuxvm.noResult") {
			t.Fatalf("%v", err)
		}
	})
}

// pkexec could not ask, so Undo showed the sudo line. The user runs it in a
// terminal; remove writes remove.json through a rename, and the page shows
// that result. The file noted before the line showed never counts.
func TestTheSudoLinesRemovalShowsOnThePage(t *testing.T) {
	stale := `{"removed": ["an older remove"], "kept": [], "left": ["something old"]}`
	fresh := `{"removed": ["the guest", "the worker key"], "kept": [{"what": "IPv4 forwarding, which the install turned on", "undo": "sudo sysctl -w net.ipv4.ip_forward=0"}], "left": []}`
	// renameRemove is how remove writes its result: it deletes the old
	// file and writes the new one through a rename.
	renameRemove := func(l *engineLab, body string) {
		t.Helper()
		_ = os.Remove(l.path(RemoveFile))
		tmp := l.path(RemoveFile) + ".new"
		if err := os.MkdirAll(filepath.Dir(tmp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, l.path(RemoveFile)); err != nil {
			t.Fatal(err)
		}
	}
	// sudoRemove is what the printed line does: it writes remove.json and
	// here takes the VM away in full.
	sudoRemove := func(l *engineLab, body string) {
		t.Helper()
		renameRemove(l, body)
		for _, p := range []string{DesktopDir, Wrapper, InstalledScript} {
			if err := os.RemoveAll(l.path(p)); err != nil {
				t.Fatal(err)
			}
		}
	}
	noAgents := []struct {
		name  string
		setup func(l *engineLab)
	}{
		{"pkexec missing", func(l *engineLab) { l.lookErr = exec.ErrNotFound }},
		{"no polkit agent", func(l *engineLab) { l.next = []run{{exit: 127}} }},
	}
	undoNoAgent := func(t *testing.T, l *engineLab, setup func(*engineLab)) {
		t.Helper()
		setup(l)
		_, err := l.e.Undo(context.Background(), nil)
		if err == nil || err.Error() != i18n.T("go.linuxvm.noAgent", "command", SudoCommand(VerbRemove)) {
			t.Fatalf("Undo = %v", err)
		}
		l.lookErr = nil
		if st := l.status(); st.Removal != nil || st.AdminCommand != SudoCommand(VerbRemove) {
			t.Fatalf("before the sudo line ran: removal %+v, admin %q", st.Removal, st.AdminCommand)
		}
	}
	for _, na := range noAgents {
		t.Run(na.name+": the new file's result shows", func(t *testing.T) {
			l := newEngineLab(t)
			l.built()
			l.writeFile(RemoveFile, stale, 0o644)
			undoNoAgent(t, l, na.setup)
			sudoRemove(l, fresh)
			st := l.status()
			if st.Removal == nil || !slices.Equal(st.Removal.Removed, []string{"the guest", "the worker key"}) ||
				!slices.Equal(st.Removal.Kept, []string{"IPv4 forwarding, which the install turned on: sudo sysctl -w net.ipv4.ip_forward=0"}) ||
				len(st.Removal.Left) != 0 {
				t.Fatalf("removal %+v", st.Removal)
			}
			// The sudo line ran: its error and the line itself go.
			if st.LastError != "" || st.AdminCommand != "" || st.Installed || st.Leftovers {
				t.Fatalf("status %+v", st)
			}
			// It stays on the page until the next action.
			if st := l.status(); st.Removal == nil {
				t.Fatal("the result went before the next action")
			}
			l.next = []run{{}}
			if err := l.e.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			if st := l.status(); st.Removal != nil {
				t.Fatalf("the result outlived the next action: %+v", st.Removal)
			}
		})
	}
	t.Run("the older file that did not change never shows", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		l.writeFile(RemoveFile, stale, 0o644)
		undoNoAgent(t, l, noAgents[0].setup)
		for range 3 {
			if st := l.status(); st.Removal != nil {
				t.Fatalf("the older file shows as this run's: %+v", st.Removal)
			}
		}
	})
	t.Run("a result with leftovers says so", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		undoNoAgent(t, l, noAgents[0].setup)
		left := `{"removed": [], "kept": [], "left": ["the guest (it could not be cut off, so its fence stays)"]}`
		tmp := l.path(RemoveFile) + ".new"
		l.writeFile(RemoveFile+".new", left, 0o644)
		if err := os.Rename(tmp, l.path(RemoveFile)); err != nil {
			t.Fatal(err)
		}
		st := l.status()
		if st.Removal == nil || len(st.Removal.Left) != 1 || st.LastError != i18n.T("go.linuxvm.leftBehind") {
			t.Fatalf("removal %+v, last error %q", st.Removal, st.LastError)
		}
	})
	// remove left something, so the folder, install.json (phase=removed),
	// the wrapper and the sudo line stay. The user runs the same line
	// again, and its result replaces the first one on the page.
	t.Run("a second run of the sudo line replaces the first result", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		undoNoAgent(t, l, noAgents[0].setup)
		left := `{"removed": ["the worker key"], "kept": [], "left": ["the guest (it could not be cut off, so its fence stays)"]}`
		renameRemove(l, left)
		in := installFixture(t)
		in.Phase = PhaseRemoved
		l.writeJSON(InstallFile, in)
		st := l.status()
		if st.Removal == nil || len(st.Removal.Left) != 1 || st.LastError != i18n.T("go.linuxvm.leftBehind") ||
			!st.Leftovers || st.AdminCommand != SudoCommand(VerbRemove) {
			t.Fatalf("after the first run: %+v", st)
		}
		// The same file read again changes nothing.
		if st := l.status(); st.Removal == nil || len(st.Removal.Left) != 1 {
			t.Fatalf("the first result went on a second read: %+v", st.Removal)
		}
		sudoRemove(l, fresh)
		_ = os.Remove(l.path(InstallFile))
		st = l.status()
		if st.Removal == nil || !slices.Equal(st.Removal.Removed, []string{"the guest", "the worker key"}) || len(st.Removal.Left) != 0 {
			t.Fatalf("after the second run: removal %+v", st.Removal)
		}
		if st.LastError != "" || st.Installed || st.Leftovers {
			t.Fatalf("after the second run: %+v", st)
		}
	})
	// Undo failed for a reason no sudo line fixes, so no sudo line shows.
	// A remove.json someone writes later is never this Undo's result.
	for _, c := range []struct {
		name    string
		setup   func(l *engineLab)
		wantErr string
	}{
		{"cancelled", func(l *engineLab) { l.next = []run{{exit: 126}} }, i18n.T("go.linuxvm.adminCancelled")},
		{"pkexec could not run", func(l *engineLab) { l.next = []run{{exit: -1, err: errors.New("fork failed")}} },
			i18n.T("go.linuxvm.runFailed", "error", "fork failed")},
		{"a broken install", func(l *engineLab) {
			_ = os.Remove(l.path(InstalledScript))
			l.next = []run{{exit: 127}}
		}, i18n.T("go.linuxvm.brokenInstall")},
		{"the wrapper refusing", func(l *engineLab) { l.next = []run{{exit: 2}} }, i18n.T("go.linuxvm.badWrapper", "code", 2)},
	} {
		t.Run(c.name+": a later remove.json never shows", func(t *testing.T) {
			l := newEngineLab(t)
			l.built()
			l.writeFile(RemoveFile, stale, 0o644)
			c.setup(l)
			if _, err := l.e.Undo(context.Background(), nil); err == nil || err.Error() != c.wantErr {
				t.Fatalf("Undo = %v, want %q", err, c.wantErr)
			}
			if st := l.status(); st.AdminCommand != "" || st.Removal != nil || st.LastError != c.wantErr {
				t.Fatalf("after Undo: %+v", st)
			}
			renameRemove(l, fresh)
			for range 2 {
				if st := l.status(); st.Removal != nil || st.LastError != c.wantErr {
					t.Fatalf("a later remove.json shows as this Undo's: removal %+v, last error %q", st.Removal, st.LastError)
				}
			}
		})
	}
	// The page reads remove.json while the user starts another action: the
	// result read across that action never lands in it.
	t.Run("a result read across a new action is dropped", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		undoNoAgent(t, l, noAgents[0].setup)
		renameRemove(l, `{"removed": [], "kept": [], "left": ["the guest (it could not be cut off, so its fence stays)"]}`)
		var end func(error) error
		l.e.afterRemoveRead = func() {
			l.e.afterRemoveRead = nil
			var err error
			if _, end, err = l.e.begin("start", nil); err != nil {
				t.Fatal(err)
			}
		}
		st := l.status()
		if end == nil {
			t.Fatal("the hook never ran: remove.json was not read")
		}
		if st.Busy != "start" || st.Removal != nil || st.LastError != "" {
			t.Fatalf("during the new action: busy %q, removal %+v, last error %q", st.Busy, st.Removal, st.LastError)
		}
		if err := end(nil); err != nil {
			t.Fatal(err)
		}
		if st := l.status(); st.Removal != nil || st.LastError != "" {
			t.Fatalf("after the new action: removal %+v, last error %q", st.Removal, st.LastError)
		}
	})
	t.Run("a new action drops the noted file", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		undoNoAgent(t, l, noAgents[0].setup)
		l.next = []run{{}}
		if err := l.e.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		sudoRemove(l, fresh)
		if st := l.status(); st.Removal != nil {
			t.Fatalf("a result after another action shows as Undo's: %+v", st.Removal)
		}
	})
	t.Run("pkexec asked: Undo returns the result itself", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		l.next = []run{{stdout: fresh}}
		if _, err := l.e.Undo(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		sudoRemove(l, fresh)
		if st := l.status(); st.Removal != nil {
			t.Fatalf("pkexec's Undo also shows a status removal: %+v", st.Removal)
		}
	})
}

func TestInstallShowsTheCommandOnlyWithNoHostCopy(t *testing.T) {
	t.Run("the list cannot be read", func(t *testing.T) {
		l := newEngineLab(t)
		l.copyErr = errors.New("this build cannot check this computer's earners yet")
		err := l.e.Install(context.Background(), nil)
		if err == nil || err.Error() != i18n.T("go.linuxvm.hostCopiesUnread", "error", l.copyErr.Error()) {
			t.Fatalf("Install = %v", err)
		}
		if st := l.status(); st.AdminCommand != "" || st.LastError != err.Error() {
			t.Fatalf("status %+v", st)
		}
		l.noScriptCached()
	})
	ours := allow.HostCopy{Name: "cashpilot-repocket", Slug: "repocket", Ours: true}
	ours2 := allow.HostCopy{Engine: "unix:///run/podman/podman.sock", Name: "cashpilot-iproyal", Slug: "iproyal", Ours: true}
	other := allow.HostCopy{Addr: "unix:///var/run/docker.sock", Name: "repocket-from-compose", Slug: "repocket"}
	podman := allow.HostCopy{Engine: "unix:///run/podman/podman.sock", Addr: "unix:///run/podman/podman.sock", Name: "cashpilot-honeygain", Slug: "honeygain", State: "exited"}
	otherCmd := "repocket-from-compose: env -u DOCKER_TLS -u DOCKER_TLS_VERIFY docker -H unix:///var/run/docker.sock rm -f repocket-from-compose"
	for _, c := range []struct {
		name       string
		copies     []allow.HostCopy
		want       string
		removeOurs bool
	}{
		{"copies Desktop made", []allow.HostCopy{ours, ours2, ours}, i18n.T("go.linuxvm.hostCopies", "names", "cashpilot-iproyal, cashpilot-repocket"), true},
		{"copies made outside CashPilot", []allow.HostCopy{other}, i18n.T("go.linuxvm.hostCopiesOther", "commands", otherCmd), false},
		{"both", []allow.HostCopy{other, ours}, i18n.T("go.linuxvm.hostCopies", "names", "cashpilot-repocket") + " " + i18n.T("go.linuxvm.hostCopiesOther", "commands", otherCmd), true},
		// A stopped copy refuses too, and its command names its engine.
		{"a stopped copy on Podman", []allow.HostCopy{podman}, i18n.T("go.linuxvm.hostCopiesOther", "commands",
			"cashpilot-honeygain: podman --url unix:///run/podman/podman.sock rm -f cashpilot-honeygain"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newEngineLab(t)
			l.copies = allow.Scan{Copies: c.copies}
			err := l.e.Install(context.Background(), nil)
			if err == nil || err.Error() != c.want {
				t.Fatalf("Install = %v, want %q", err, c.want)
			}
			st := l.status()
			if st.AdminCommand != "" {
				t.Fatalf("the command shows beside host copies: %q", st.AdminCommand)
			}
			if st.RemoveHostCopies != c.removeOurs {
				t.Fatalf("RemoveHostCopies %v, want %v", st.RemoveHostCopies, c.removeOurs)
			}
			l.noScriptCached()
			// The next action starts over, even one that stops before the list.
			l.copyErr = errors.New("the engine went away")
			if err := l.e.Install(context.Background(), nil); err == nil {
				t.Fatal("Install with no list")
			}
			if l.status().RemoveHostCopies {
				t.Fatal("the offer outlived the next action")
			}
		})
	}
	t.Run("skipped sockets do not block", func(t *testing.T) {
		if goruntime.GOOS == "windows" {
			t.Skip("the command carries a Linux path; a Windows cache folder is not one")
		}
		l := newEngineLab(t)
		l.copies = allow.Scan{Skipped: []string{"/run/podman/podman.sock", "/var/run/docker.sock"}}
		if err := l.e.Install(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		st := l.status()
		want := i18n.T("go.linuxvm.socketsSkipped", "sockets", "/run/podman/podman.sock, /var/run/docker.sock")
		if st.AdminCommand == "" || st.Hint != want || st.RemoveHostCopies {
			t.Fatalf("status %+v, want the command and the hint %q", st, want)
		}
		l.copyErr = errors.New("the engine went away")
		_ = l.e.Install(context.Background(), nil)
		if st := l.status(); st.Hint != "" {
			t.Fatalf("the hint outlived the next action: %q", st.Hint)
		}
	})
	t.Run("no host copy", func(t *testing.T) {
		if goruntime.GOOS == "windows" {
			t.Skip("the command carries a Linux path; a Windows cache folder is not one")
		}
		l := newEngineLab(t)
		l.copies = allow.Scan{}
		if err := l.e.Install(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(l.cache, "cashpilot", "cashpilot-vm-"+ScriptSHA256)
		want, err := InstallCommand(path, fixtureUID, ScriptSHA256, ScriptCommit)
		if err != nil {
			t.Fatal(err)
		}
		st := l.status()
		if st.AdminCommand != want || st.Installed || st.Busy != "" {
			t.Fatalf("status %+v, want the command %q", st, want)
		}
		b, err := os.ReadFile(path)
		if err != nil || checkPin(b) != nil {
			t.Fatalf("the cached script is not the pinned one: %v", err)
		}
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o644 {
			t.Fatalf("the cached script is %v, want 0644 so root reads it", fi.Mode().Perm())
		}
		left, _ := filepath.Glob(filepath.Join(l.cache, "cashpilot", ".cashpilot-vm-*"))
		if len(left) != 0 {
			t.Fatalf("temporary files left: %q", left)
		}
		if len(l.argvs) != 0 {
			t.Fatalf("Install ran %q; it must only print the command", l.argvs)
		}
		// Once install.json is there, the command goes.
		l.built()
		if st := l.status(); st.AdminCommand != "" {
			t.Fatalf("an installed VM still shows %q", st.AdminCommand)
		}
	})
	t.Run("a leftover folder", func(t *testing.T) {
		l := newEngineLab(t)
		l.mkdir(DesktopDir)
		if err := l.e.Install(context.Background(), nil); err == nil || err.Error() != i18n.T("go.linuxvm.undoFirst") {
			t.Fatalf("Install = %v", err)
		}
	})
	t.Run("this computer cannot host it", func(t *testing.T) {
		l := newEngineLab(t)
		_ = os.Remove(l.path(KVMDevice))
		if err := l.e.Install(context.Background(), nil); err == nil || err.Error() != i18n.T("go.linuxvm.needKVM") {
			t.Fatalf("Install = %v", err)
		}
	})
}

// Each copy made outside CashPilot gets the command that removes it from
// the engine the list read, by its container ID, which no later container
// takes. The command names that engine, so a terminal whose DOCKER_HOST or
// context differs from Desktop's cannot send it to another one: a socket by
// -H, Podman's by podman --url, the resolved engine over tcp by the context
// that named it, in the config folder Desktop read it from, or by
// DOCKER_HOST's address with the TLS Desktop used. The terminal's
// DOCKER_TLS and DOCKER_TLS_VERIFY cannot turn on TLS, or its check, that
// Desktop did not use, on a docker socket or over tcp. TLS without the check names no CA file, so the
// docker CLI does not open a ca.pem that Desktop never read. An address a
// shell would split is quoted.
func TestOtherCopyCommands(t *testing.T) {
	id := func(c byte) string { return strings.Repeat(string(c), 64) }
	scan := allow.Scan{Copies: []allow.HostCopy{
		{Engine: "unix:///run/podman/podman.sock", Addr: "unix:///run/podman/podman.sock", ID: id('1'), Name: "cashpilot-honeygain", Slug: "honeygain"},
		{Engine: "unix:///run/user/1000/podman/podman.sock", Addr: "unix:///run/user/1000/podman/podman.sock", ID: id('2'), Name: "hg", Slug: "honeygain"},
		{Addr: "unix:///var/run/docker.sock", ID: id('3'), Name: "repocket-mine", Slug: "repocket"},
		{Addr: "unix:///var/run/docker.sock", ID: id('3'), Name: "repocket-mine", Slug: "repocket"},
		{Engine: "unix:///home/user/VM Tools/docker.sock", Addr: "unix:///home/user/VM Tools/docker.sock", ID: id('4'), Name: "repocket-spaced", Slug: "repocket"},
		// Read through one of Podman's paths, linked to a socket with another
		// name; the same socket read through a docker path keeps docker.
		{Engine: "unix:///run/user/1000/api.sock", Addr: "unix:///run/user/1000/api.sock", ID: id('9'), Name: "linked", Slug: "honeygain", Podman: true},
		{Engine: "unix:///run/user/1000/api.sock", Addr: "unix:///run/user/1000/api.sock", ID: id('a'), Name: "linked-docker", Slug: "honeygain"},
		{Addr: "tcp://192.0.2.5:2376", Context: "remote", Config: "/home/user/docker config", ID: id('5'), Name: "pop", Slug: "proxyrack"},
		{Addr: "tcp://192.0.2.6:2375", ID: id('6'), Name: "pip", Slug: "proxyrack"},
		{Addr: "tcp://192.0.2.7:2376", CertPath: "/home/user/docker certs", TLSVerify: true, ID: id('7'), Name: "pep", Slug: "proxyrack"},
		{Addr: "tcp://192.0.2.8:2376", CertPath: "/home/user/certs", ID: id('8'), Name: "pup", Slug: "proxyrack"},
		// A context with no TLS of its own that Desktop reached with
		// DOCKER_CERT_PATH's: the docker CLI would speak plain HTTP to it
		// through the context, so the command names the address and files.
		{Addr: "tcp://192.0.2.9:2376", Context: "remote", Config: "/home/user/.docker", CertPath: "/home/user/certs", TLSVerify: true, ID: id('b'), Name: "pap", Slug: "proxyrack"},
		{Addr: "tcp://192.0.2.10:2376", Context: "remote", CertPath: "/home/user/certs", ID: id('c'), Name: "pyp", Slug: "proxyrack"},
		// A scan made by hand, with no ID, names the container.
		{Addr: "unix:///var/run/docker.sock", Name: "earn", Slug: "earnfm"},
		{Name: "cashpilot-repocket", Slug: "repocket", Ours: true},
	}}
	want := []string{
		"cashpilot-honeygain: podman --url unix:///run/podman/podman.sock rm -f " + id('1'),
		"earn: env -u DOCKER_TLS -u DOCKER_TLS_VERIFY docker -H unix:///var/run/docker.sock rm -f earn",
		"hg: podman --url unix:///run/user/1000/podman/podman.sock rm -f " + id('2'),
		"linked-docker: env -u DOCKER_TLS -u DOCKER_TLS_VERIFY docker -H unix:///run/user/1000/api.sock rm -f " + id('a'),
		"linked: podman --url unix:///run/user/1000/api.sock rm -f " + id('9'),
		"pap: docker -H tcp://192.0.2.9:2376 --tlsverify --tlscacert /home/user/certs/ca.pem " +
			"--tlscert /home/user/certs/cert.pem --tlskey /home/user/certs/key.pem rm -f " + id('b'),
		"pep: docker -H tcp://192.0.2.7:2376 --tlsverify --tlscacert '/home/user/docker certs/ca.pem' " +
			"--tlscert '/home/user/docker certs/cert.pem' --tlskey '/home/user/docker certs/key.pem' rm -f " + id('7'),
		"pip: env -u DOCKER_TLS -u DOCKER_TLS_VERIFY docker -H tcp://192.0.2.6:2375 rm -f " + id('6'),
		"pop: docker --config '/home/user/docker config' --context remote rm -f " + id('5'),
		"pup: env -u DOCKER_TLS -u DOCKER_TLS_VERIFY docker -H tcp://192.0.2.8:2376 --tls --tlscacert '' --tlscert /home/user/certs/cert.pem --tlskey /home/user/certs/key.pem rm -f " + id('8'),
		"pyp: env -u DOCKER_TLS -u DOCKER_TLS_VERIFY docker -H tcp://192.0.2.10:2376 --tls --tlscacert '' --tlscert /home/user/certs/cert.pem --tlskey /home/user/certs/key.pem rm -f " + id('c'),
		"repocket-mine: env -u DOCKER_TLS -u DOCKER_TLS_VERIFY docker -H unix:///var/run/docker.sock rm -f " + id('3'),
		"repocket-spaced: env -u DOCKER_TLS -u DOCKER_TLS_VERIFY docker -H 'unix:///home/user/VM Tools/docker.sock' rm -f " + id('4'),
	}
	if got := OtherCopyCommands(scan); !slices.Equal(got, want) {
		t.Fatalf("commands\n got %q\nwant %q", got, want)
	}
}

// The words for host copies say a copy is on this computer, never that it
// runs: the list counts stopped, exited and created containers too.
func TestHostCopyWordsSayPresentNotRunning(t *testing.T) {
	runWord := regexp.MustCompile(`(?i)\brun(s|ning)?\b`)
	for _, key := range []string{"go.linuxvm.hostCopies", "go.linuxvm.hostCopiesOther", "go.linuxvm.sweptOthers",
		"go.linuxvm.runsHere", "go.linuxvm.runsHereUnread"} {
		if text := i18n.T(key); runWord.MatchString(text) {
			t.Errorf("%s says the copy runs: %q", key, text)
		}
	}
}

func (l *engineLab) noScriptCached() {
	l.t.Helper()
	if _, err := os.Stat(filepath.Join(l.cache, "cashpilot")); err == nil {
		l.t.Fatal("the script was cached although no command shows")
	}
}

func TestVerifyWaitsForAProofOfTheGenInForce(t *testing.T) {
	t.Run("a current proof returns at once", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		p, err := l.e.Verify(context.Background(), nil)
		if err != nil || !p.Green || p.Steps[0].ID != StepRed {
			t.Fatalf("Verify = %+v, %v", p, err)
		}
	})
	t.Run("a pending proof is waited for", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		s := statusFixture(t)
		s.Proof.Gen, s.Proof.OK = fixtureGen-1, false
		l.writeJSON(StatusFile, s)
		l.e.d.VerifyWait = 10 * time.Second
		next, err := json.Marshal(statusFixture(t))
		if err != nil {
			t.Fatal(err)
		}
		// The proof lands only once Verify says it waits, so a pass proves
		// the wait ran. Verify calls progress on this goroutine.
		var written bool
		var werr error
		wait := func(step string, _ float64) {
			if written || step != i18n.T("go.linuxvm.waitingProof") {
				return
			}
			written = true
			// As root writes it: a temporary file, then a rename.
			tmp := l.path(StatusFile) + ".tmp"
			if werr = os.WriteFile(tmp, next, 0o644); werr == nil {
				werr = os.Rename(tmp, l.path(StatusFile))
			}
		}
		l.e.d.Now = time.Now
		p, err := l.e.Verify(context.Background(), wait)
		if werr != nil {
			t.Fatal(werr)
		}
		if !written {
			t.Fatal("Verify never said it waits for the proof")
		}
		if err != nil || !p.Green {
			t.Fatalf("Verify = %+v, %v", p, err)
		}
	})
	t.Run("a red proof is returned with its lines", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		s := statusFixture(t)
		s.Proof.OK = false
		s.Proof.Lines = append(s.Proof.Lines, "FAIL  internet by name does not work")
		l.writeJSON(StatusFile, s)
		p, err := l.e.Verify(context.Background(), nil)
		if err != nil || p.Green || p.Why != i18n.T("go.linuxvm.proofRed", "lines", "internet by name does not work") {
			t.Fatalf("Verify = %+v, %v", p, err)
		}
	})
	t.Run("a leak", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		s := statusFixture(t)
		s.Tap, s.Proof.OK, s.Proof.Leak = TapDown, false, true
		s.Proof.Lines = []string{"FAIL  lan-device 192.0.2.20:22 answered the guest (reached)"}
		l.writeJSON(StatusFile, s)
		p, err := l.e.Verify(context.Background(), nil)
		if err != nil || p.Green || p.Why != i18n.T("go.linuxvm.proofLeak", "lines", "lan-device 192.0.2.20:22 answered the guest (reached)") {
			t.Fatalf("Verify = %+v, %v", p, err)
		}
	})
	// A leak of an older gen is not this gen's result, even with the tap
	// down: Start may have lifted its hold already. Verify waits, then says
	// why the guest is cut off.
	t.Run("a leak of an older gen", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		s := statusFixture(t)
		s.Tap, s.Proof.OK, s.Proof.Leak = TapDown, false, true
		s.Proof.Gen = fixtureGen - 1
		s.Guard.State, s.Guard.Reason = GuardFailed, "the path check failed"
		s.Proof.Lines = []string{"FAIL  lan-device 192.0.2.20:22 answered the guest (reached)"}
		l.writeJSON(StatusFile, s)
		l.e.d.Now, l.e.d.VerifyWait = time.Now, 20*time.Millisecond
		p, err := l.e.Verify(context.Background(), nil)
		want := i18n.T("go.linuxvm.cut") + " " + i18n.T("go.linuxvm.lastLeak")
		if err == nil || err.Error() != want || len(p.Steps) != 0 {
			t.Fatalf("Verify = %+v, %v; want no proof and %q", p, err, want)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		s := statusFixture(t)
		s.Stopped, s.Tap = true, TapDown
		l.writeJSON(StatusFile, s)
		if _, err := l.e.Verify(context.Background(), nil); err == nil || err.Error() != i18n.T("go.linuxvm.stopped") {
			t.Fatalf("Verify = %v", err)
		}
	})
	t.Run("no Docker, so no proof starts", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		s := statusFixture(t)
		s.ProofRunning = false
		s.Proof.Gen = fixtureGen - 1
		l.writeJSON(StatusFile, s)
		l.worker.status.DockerAvailable = false
		l.e.d.Now, l.e.d.VerifyWait = time.Now, 20*time.Millisecond
		if _, err := l.e.Verify(context.Background(), nil); err == nil || err.Error() != i18n.T("go.linuxvm.proofWaitsDocker") {
			t.Fatalf("Verify = %v", err)
		}
	})
	t.Run("a proof still running at the deadline", func(t *testing.T) {
		l := newEngineLab(t)
		l.built()
		s := statusFixture(t)
		s.ProofRunning = true
		l.writeJSON(StatusFile, s)
		l.e.d.Now, l.e.d.VerifyWait = time.Now, 20*time.Millisecond
		if _, err := l.e.Verify(context.Background(), nil); err == nil || err.Error() != i18n.T("go.linuxvm.proofTimeout") {
			t.Fatalf("Verify = %v", err)
		}
	})
	t.Run("not installed", func(t *testing.T) {
		l := newEngineLab(t)
		if _, err := l.e.Verify(context.Background(), nil); err == nil || err.Error() != i18n.T("go.linuxvm.notInstalled") {
			t.Fatalf("Verify = %v", err)
		}
	})
}

func TestOpenScreenRefuses(t *testing.T) {
	l := newEngineLab(t)
	l.built()
	if err := l.e.OpenScreen(context.Background(), "repocket"); err == nil || err.Error() != i18n.T("go.linuxvm.noScreen") {
		t.Fatalf("OpenScreen = %v", err)
	}
	if len(l.argvs) != 0 {
		t.Fatalf("root calls %q", l.argvs)
	}
}

func TestOneActionAtATime(t *testing.T) {
	l := newEngineLab(t)
	l.built()
	// Stop's root call proves Stop is past begin, so Start can only lose;
	// a fixed deadline could let Start win and take Stop's blocked run.
	block, entered := make(chan struct{}), make(chan struct{})
	var release sync.Once
	unblock := func() { release.Do(func() { close(block) }) }
	t.Cleanup(unblock)
	l.next = []run{{before: func() { close(entered); <-block }}}
	done := make(chan error, 1)
	go func() { done <- l.e.Stop(context.Background()) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop never reached the root call")
	}
	if got := l.status().Busy; got != "stop" {
		t.Fatalf("busy while Stop runs = %q", got)
	}
	if err := l.e.Start(context.Background()); err == nil || err.Error() != i18n.T("go.macvm.busy", "action", "stop") {
		t.Fatalf("a second action while Stop runs: %v", err)
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Each read tells InstallSeen this user's install_id, in any phase but
// removed, and its answer shows as Changes.
func TestStatusTellsTheSweepOfThisInstall(t *testing.T) {
	l := newEngineLab(t)
	l.seenLines = []string{"CashPilot removed cashpilot-repocket from this computer."}
	if st := l.status(); len(l.seen) != 0 || st.Changes != nil {
		t.Fatalf("no install, but InstallSeen was told %q and Changes are %q", l.seen, st.Changes)
	}
	l.built()
	st := l.status()
	if !slices.Equal(l.seen, []string{fixtureInstallID}) || !slices.Equal(st.Changes, l.seenLines) {
		t.Fatalf("told %q, Changes %q", l.seen, st.Changes)
	}
	in := installFixture(t)
	in.Phase = PhaseInstalling
	l.writeJSON(InstallFile, in)
	l.status()
	if len(l.seen) != 2 {
		t.Fatalf("an install under way was not told: %q", l.seen)
	}
	in.Phase = PhaseRemoved
	l.writeJSON(InstallFile, in)
	l.status()
	if len(l.seen) != 2 {
		t.Fatalf("a removed install was told: %q", l.seen)
	}
	in.Phase = PhaseReady
	in.OwnerUID = intp(fixtureUID + 1)
	l.writeJSON(InstallFile, in)
	l.status()
	if len(l.seen) != 2 {
		t.Fatalf("another user's install was told: %q", l.seen)
	}
	// An engine with no sweep reads the status all the same.
	l.built()
	l.e.d.InstallSeen = nil
	if st := l.status(); st.Changes != nil {
		t.Fatalf("Changes %q with no sweep", st.Changes)
	}
}
