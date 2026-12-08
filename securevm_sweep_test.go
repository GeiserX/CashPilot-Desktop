package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// sweepLab is a sweeper over fake engines, a real store and the real
// services manager. copies are the copies on every engine; removeSlug takes
// a service's copies off the resolved engine ("") only, as the manager does.
// at is the address the resolved engine has now: the list reads only its
// copies of the resolved engine, the manager reaches only it, and a removal
// by ID or through the manager on another address fails and touches
// nothing, as runtime.RemoveHostCopy and services.Manager.RemoveOnEngine do.
// The deployment rows are the store's, and whether a removal takes a row,
// records its event and marks it removed is the real manager's answer: it
// runs over an engine that holds no container, so its "no such container"
// clears the row of the generation it is given, and only that.
type sweepLab struct {
	t       *testing.T
	st      *store.Store
	m       *services.Manager
	s       *hostCopySweeper
	mu      sync.Mutex
	copies  []allow.HostCopy
	skipped []string
	listErr error
	// listErrAt is the one list that fails with listErr; 0 is every list.
	listErrAt int
	slugErr   error
	// slugErrOnce fails only the first removeSlug.
	slugErrOnce error
	idErr       error
	lists       int
	slugs       []string
	// pins are the engines each removeSlug was pinned to.
	pins []string
	ids  []string
	// addrs are the addresses each removeID was given.
	addrs []string
	// onList runs inside list n, before it answers.
	onList func(n int)
	// afterList runs inside list n, once it read every engine and before it
	// answers: what it changes comes after the read.
	afterList func(n int)
	// onSlug runs inside each removeSlug, before the manager resolves.
	onSlug func(slug string)
	// onID runs inside each removeID, once the copy went.
	onID func(id string)
	// at is the resolved engine's address now; "" is oursHere.Addr.
	at string
	// others are the addresses each list reads besides the resolved engine's,
	// as ListHostCopies reads the default socket and the home-folder ones.
	others []string
	// gateClosed is install.json naming sweepID with the gate closed.
	gateClosed bool
	// phase is the phase install.json names while gateClosed; "" is ready.
	phase string
	// gateUnread is install.json failing to read.
	gateUnread bool
	now        time.Time
	// canon is each process's canon, and how the lists name a socket, as
	// ListHostCopies does by its path after symlinks; nil keeps addresses as
	// they are.
	canon func(string) string
	// sockets are the socket files at each unix address as canon names it,
	// as the lists read them and the manager's session compares them. An address
	// without one has none, unless canon is set: then each real path gets
	// its own the first time a list reads it.
	sockets map[string]allow.SocketID
	// daemons are the IDs the engines give, by address as canon names it,
	// as the lists read them (allow.EngineRef.Daemon); none gives "".
	daemons map[string]string
	// tick lets each process's sweep loop run once more; done ends it.
	tick chan struct{}
	done chan struct{}
}

func newSweepLab(t *testing.T) *sweepLab {
	t.Helper()
	docker := harness.NewDocker()
	t.Cleanup(docker.Close)
	for key, value := range map[string]string{"DOCKER_HOST": docker.Host(), "DOCKER_CONTEXT": "", "DOCKER_TLS_VERIFY": "", "DOCKER_CERT_PATH": "", "DOCKER_API_VERSION": ""} {
		t.Setenv(key, value)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cat, err := catalog.LoadEmbedded(serviceFiles)
	if err != nil {
		t.Fatal(err)
	}
	l := &sweepLab{t: t, st: st, m: services.NewManager(runtime.NewDockerProvider(), cat, st), now: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC),
		gateClosed: true, tick: make(chan struct{}), done: make(chan struct{})}
	t.Cleanup(func() { close(l.done) })
	l.s = l.process()
	return l
}

// process is one more Desktop process's sweeper over the lab's engines and
// store, as the window and the --daemon helper each have, or a restart.
func (l *sweepLab) process() *hostCopySweeper {
	s := newHostCopySweeper(l.list, l.removeSlug, l.removeID, l.st)
	s.now = func() time.Time { l.mu.Lock(); defer l.mu.Unlock(); return l.now }
	s.gate = func(id string) sweepGate {
		l.mu.Lock()
		defer l.mu.Unlock()
		return readSweepGate(l.gateState(), id)
	}
	s.resolved = func() (string, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.resolvedAt(), nil }
	s.canon = l.canon
	s.pause = func() bool {
		select {
		case <-l.tick:
			return true
		case <-l.done:
			return false
		}
	}
	return s
}

// gateState is what allow.ReadGate reads of install.json now; the caller
// holds l.mu.
func (l *sweepLab) gateState() allow.GateState {
	switch {
	case l.gateUnread:
		return allow.GateState{Closed: true, Why: "install.json: permission denied"}
	case !l.gateClosed:
		return allow.GateState{Owned: true, InstallID: sweepID, Phase: linuxvm.PhaseRemoved}
	}
	return allow.GateState{Closed: true, Owned: true, InstallID: sweepID, Phase: cmp.Or(l.phase, linuxvm.PhaseReady)}
}

// deploy is the user deploying slug: a row as a deploy writes it, with a
// new generation over a row that is there too (store.RecordDeployment), and
// no removal mark. Its container is the lab's copy of slug on the resolved
// engine (rowIDs). It returns the row's generation.
func (l *sweepLab) deploy(slug string) string {
	l.t.Helper()
	return l.deployID(slug, rowIDs[slug])
}

// deployID is deploy with the container id.
func (l *sweepLab) deployID(slug, id string) string {
	l.t.Helper()
	if err := l.st.RecordDeployment(store.Deployment{Slug: slug, Name: "cashpilot-" + slug, ContainerID: id, Status: "running", Runtime: "existing-docker"}); err != nil {
		l.t.Fatal(err)
	}
	if err := l.st.ClearRemoved(slug); err != nil {
		l.t.Fatal(err)
	}
	return l.gen(slug)
}

// gen is the generation of slug's row, "" without one.
func (l *sweepLab) gen(slug string) string {
	l.t.Helper()
	dep, ok, err := l.st.GetDeployment(slug)
	if err != nil {
		l.t.Fatal(err)
	}
	if !ok {
		return ""
	}
	return dep.Generation
}

// row reports a deployment row of slug.
func (l *sweepLab) row(slug string) bool { return l.gen(slug) != "" }

// marked reports slug marked removed.
func (l *sweepLab) marked(slug string) bool {
	l.t.Helper()
	marks, err := l.st.RemovedSlugs()
	if err != nil {
		l.t.Fatal(err)
	}
	return marks[slug]
}

// stays fails unless slug's row is generation gen and not marked removed:
// the user's deploy is still there.
func (l *sweepLab) stays(slug, gen string) {
	l.t.Helper()
	if now := l.gen(slug); now != gen || l.marked(slug) {
		l.t.Fatalf("the user's deploy of %s went: row %q, want %q; marked removed %v", slug, now, gen, l.marked(slug))
	}
}

// resolvedAt is the resolved engine's address; the caller holds l.mu.
func (l *sweepLab) resolvedAt() string {
	if l.at == "" {
		return oursHere.Addr
	}
	return l.at
}

func (l *sweepLab) list(context.Context) (allow.Scan, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lists++
	// The engine this list reads; onList can move it for what follows.
	at := l.resolvedAt()
	if l.onList != nil {
		l.onList(l.lists)
	}
	if l.listErr != nil && (l.listErrAt == 0 || l.listErrAt == l.lists) {
		return allow.Scan{}, l.listErr
	}
	copies := slices.DeleteFunc(slices.Clone(l.copies), func(c allow.HostCopy) bool { return c.Engine == "" && c.Addr != at })
	var read []allow.EngineRef
	add := func(addr string) {
		if ref := l.ref(addr); !slices.Contains(read, ref) {
			read = append(read, ref)
		}
	}
	add(at)
	for _, addr := range l.others {
		add(addr)
	}
	for i, c := range copies {
		// A copy carries the engine as the list read it.
		ref := l.ref(c.Addr)
		copies[i].Addr, copies[i].Socket, copies[i].Daemon = ref.Addr, ref.Socket, ref.Daemon
		if c.Engine != "" {
			copies[i].Engine = ref.Addr
			add(c.Engine)
		}
	}
	if l.afterList != nil {
		l.afterList(l.lists)
	}
	return allow.Scan{Copies: copies, Skipped: l.skipped, Read: read}, nil
}

// ref is the engine at addr as a list reads it now: its address as canon
// names it, and the socket file there. The caller holds l.mu.
func (l *sweepLab) ref(addr string) allow.EngineRef {
	if addr == "" {
		return allow.EngineRef{}
	}
	if l.canon != nil {
		addr = l.canon(addr)
	}
	sock, ok := l.sockets[addr]
	if !ok && l.canon != nil && strings.HasPrefix(addr, "unix://") {
		if l.sockets == nil {
			l.sockets = map[string]allow.SocketID{}
		}
		sock = allow.SocketID{Dev: 1, Ino: uint64(len(l.sockets) + 1)}
		l.sockets[addr] = sock
	}
	daemon, ok := l.daemons[addr]
	if !ok {
		// An engine gives an ID of its own, as Docker does, unless daemons
		// names another, or none.
		daemon = "engine " + addr
	}
	return allow.EngineRef{Addr: addr, Socket: sock, Daemon: daemon}
}

// onFile reports a and b as the same address and socket file.
func onFile(a, b allow.EngineRef) bool { return a.Addr == b.Addr && a.Socket == b.Socket }

// pinPasses reports a session pinned to ref opening on the engine now as a
// list reads it, as enginesession.OpenPinned checks it: the same address;
// a ref that names something to check, over tcp the ID; when ref names an
// ID, the same ID; and on a unix socket with no ID, the same socket file.
func pinPasses(ref, now allow.EngineRef) bool {
	unix := strings.HasPrefix(ref.Addr, "unix://")
	switch {
	case ref.Addr != now.Addr:
		return false
	case ref.Daemon == "" && (!unix || !ref.Verifiable()):
		return false
	case unix && ref.Daemon == "" && ref.Socket != now.Socket:
		return false
	}
	return ref.Daemon == "" || ref.Daemon == now.Daemon
}

// entryOn is slug's entry of generation gen on the engine at addr, as a list
// that read that engine now writes it.
func (l *sweepLab) entryOn(slug, addr, gen string) store.SweepOwed {
	l.mu.Lock()
	defer l.mu.Unlock()
	ref := l.ref(addr)
	return store.SweepOwed{Slug: slug, Addr: ref.Addr, Socket: ref.Socket, Daemon: ref.Daemon, Gen: gen}
}

func (l *sweepLab) removeSlug(ctx context.Context, slug string, ref allow.EngineRef, gen string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.slugs = append(l.slugs, slug)
	l.pins = append(l.pins, ref.Addr)
	if l.onSlug != nil {
		l.onSlug(slug)
	}
	if l.slugErr != nil {
		return l.slugErr
	}
	// The manager reads the row first, under the service's deploy lock: a
	// row gone or of another generation is the answer, before any Docker
	// request.
	if gen != "" {
		if dep, ok, err := l.st.GetDeployment(slug); err != nil || !ok || dep.Generation != gen {
			return cmp.Or(err, services.ErrDeploymentSuperseded)
		}
	}
	// The manager's session (runtime.OpenEngine): the engine Desktop
	// resolves must be at ref's address, and pass for ref's engine.
	at := l.resolvedAt()
	if ref.Addr != "" && !pinPasses(ref, l.ref(at)) {
		return fmt.Errorf("%s, not %s: %w", at, ref.Addr, runtime.ErrEngineChanged)
	}
	if err := l.slugErrOnce; err != nil {
		l.slugErrOnce = nil
		return err
	}
	if err := l.m.RemoveOnEngine(ctx, slug, allow.EngineRef{}, gen); err != nil {
		return err
	}
	l.copies = slices.DeleteFunc(l.copies, func(c allow.HostCopy) bool { return c.Engine == "" && c.Addr == at && c.Slug == slug && c.Ours })
	return nil
}

func (l *sweepLab) removeID(_ context.Context, c allow.HostCopy) error {
	engine, addr, id := c.Engine, c.Addr, c.ID
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ids = append(l.ids, engine+" "+id)
	l.addrs = append(l.addrs, addr)
	if l.idErr != nil {
		return l.idErr
	}
	// The engine Desktop resolves must be at the copy's address, and the
	// session there must pass for the copy's engine (runtime.RemoveHostCopy).
	if engine == "" && l.ref(l.resolvedAt()).Addr != c.Addr || !pinPasses(c.Ref(), l.ref(c.Addr)) {
		return errors.New("the Docker engine changed during the list")
	}
	l.copies = slices.DeleteFunc(l.copies, func(x allow.HostCopy) bool {
		return l.ref(x.Engine) == l.ref(engine) && onFile(l.ref(x.Addr), c.Ref()) && x.ID == id
	})
	if l.onID != nil {
		l.onID(id)
	}
	return nil
}

// rowIDs are the containers the lab's deployment rows name: the ID of the
// slug's copy of Desktop's on the resolved engine (oursHere for repocket).
var rowIDs = map[string]string{"repocket": "a1", "honeygain": "h1"}

// sweepID is an install_id, built at run time so no literal looks like a key.
var sweepID = strings.Repeat("0123456789abcdef", 2)

var (
	oursHere  = allow.HostCopy{Addr: "unix:///var/run/docker.sock", ID: "a1", Name: "cashpilot-repocket", Slug: "repocket", Ours: true}
	oursHere2 = allow.HostCopy{Addr: "unix:///var/run/docker.sock", ID: "a2", Name: "cashpilot-repocket-2", Slug: "repocket", Ours: true}
	// Desktop's own copy on another engine: the manager cannot reach it.
	oursThere = allow.HostCopy{Engine: "unix:///home/u/.colima/default/docker.sock", Addr: "unix:///home/u/.colima/default/docker.sock",
		ID: "b1", Name: "cashpilot-iproyal", Slug: "iproyal", Ours: true}
	// A copy from an exported compose file: never removed.
	otherHere = allow.HostCopy{Addr: "unix:///var/run/docker.sock", ID: "c1", Name: "repocket-from-compose", Slug: "repocket"}
)

// owedOf is what rec owes, each entry with its slug and address only.
func owedOf(rec store.SecureVMSweep) []store.SweepOwed {
	var out []store.SweepOwed
	for _, o := range rec.Owed {
		out = append(out, store.SweepOwed{Slug: o.Slug, Addr: o.Addr})
	}
	return out
}

func (l *sweepLab) sweep() (bool, error) {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return l.s.sweep(ctx, sweepID)
}

// Desktop's own copies go, on every engine, the ones on the resolved engine
// through the manager. The others are named and stay. The record says so.
func TestSweepRemovesOursAndNamesOthers(t *testing.T) {
	l := newSweepLab(t)
	// A copy made outside CashPilot on Podman: its line names that engine.
	otherPodman := allow.HostCopy{Engine: "unix:///run/user/1000/podman/podman.sock", Addr: "unix:///run/user/1000/podman/podman.sock",
		ID: "e1", Name: "honeygain-mine", Slug: "honeygain", State: "exited"}
	l.copies = []allow.HostCopy{oursHere, oursHere2, oursThere, otherHere, otherPodman}
	l.skipped = []string{"/run/podman/podman.sock"}
	l.deploy("repocket")
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("sweep = %v, %v", ran, err)
	}
	if !slices.Equal(l.slugs, []string{"repocket"}) {
		t.Fatalf("the manager removed %q, want repocket once", l.slugs)
	}
	if !slices.Equal(l.ids, []string{oursThere.Engine + " b1"}) || !slices.Equal(l.addrs, []string{oursThere.Addr}) {
		t.Fatalf("removed by ID %q at %q, want only the copy the manager cannot reach", l.ids, l.addrs)
	}
	if !slices.Equal(l.copies, []allow.HostCopy{otherHere, otherPodman}) {
		t.Fatalf("left %+v", l.copies)
	}
	rec, ok, err := l.st.GetSecureVMSweep(sweepID)
	if err != nil || !ok {
		t.Fatalf("no record: %v", err)
	}
	others := []string{
		"honeygain-mine: podman --url unix:///run/user/1000/podman/podman.sock rm -f e1",
		"repocket-from-compose: env -u DOCKER_TLS -u DOCKER_TLS_VERIFY docker -H unix:///var/run/docker.sock rm -f c1",
	}
	if !slices.Equal(rec.Removed, []string{"cashpilot-iproyal", "cashpilot-repocket", "cashpilot-repocket-2"}) ||
		!slices.Equal(rec.Others, others) || !slices.Equal(rec.Skipped, l.skipped) || !rec.Done {
		t.Fatalf("record %+v", rec)
	}
	lines := sweepLines(rec)
	want := []string{
		i18n.T("go.linuxvm.sweptOurs", "names", "cashpilot-iproyal, cashpilot-repocket, cashpilot-repocket-2"),
		i18n.T("go.linuxvm.sweptOthers", "commands", strings.Join(others, "; ")),
		i18n.T("go.linuxvm.socketsSkipped", "sockets", "/run/podman/podman.sock"),
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("lines %q", lines)
	}
}

// The sweep runs once per install: a second read finds the record.
func TestSweepRunsOncePerInstall(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("first sweep = %v, %v", ran, err)
	}
	l.now = l.now.Add(time.Hour)
	l.copies = []allow.HostCopy{oursHere}
	lists := l.lists
	if ran, err := l.sweep(); ran || err != nil || l.lists != lists {
		t.Fatalf("second sweep = %v, %v after %d more lists", ran, err, l.lists-lists)
	}
	if len(l.copies) != 1 {
		t.Fatal("a second sweep removed a copy")
	}
}

// A sweep that fails records no finished sweep: at most what it removed,
// marked not done, so seen() starts it again. It runs again after a
// minute, not before.
func TestSweepErrorRecordsNothingAndRetries(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(l *sweepLab)
	}{
		{"the list fails", func(l *sweepLab) { l.listErr = errors.New("the engine went away") }},
		{"the second list fails", func(l *sweepLab) { l.listErr, l.listErrAt = errors.New("the engine went away"), 2 }},
		{"the manager fails", func(l *sweepLab) { l.slugErr = errors.New("still starting") }},
		{"a remove by ID fails", func(l *sweepLab) { l.idErr = errors.New("device busy") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newSweepLab(t)
			l.copies = []allow.HostCopy{oursHere, oursThere}
			l.deploy("repocket")
			c.set(l)
			if ran, err := l.sweep(); !ran || err == nil {
				t.Fatalf("sweep = %v, %v, want an error", ran, err)
			}
			if rec, ok, _ := l.st.GetSecureVMSweep(sweepID); ok && rec.Done {
				t.Fatalf("a failed sweep was recorded as done: %+v", rec)
			}
			l.listErr, l.slugErr, l.idErr = nil, nil, nil
			l.now = l.now.Add(sweepRetry - time.Second)
			if ran, _ := l.sweep(); ran {
				t.Fatal("ran again within a minute")
			}
			l.now = l.now.Add(2 * time.Second)
			if ran, err := l.sweep(); !ran || err != nil {
				t.Fatalf("retry = %v, %v", ran, err)
			}
			rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
			if !ok || !rec.Done {
				t.Fatalf("the retry was not recorded as done: %+v", rec)
			}
			// Every copy Desktop made shows in Changes, whichever run took it.
			if !slices.Equal(rec.Removed, []string{"cashpilot-iproyal", "cashpilot-repocket"}) {
				t.Fatalf("removed %q", rec.Removed)
			}
			if c.name == "the manager fails" && !slices.Contains(l.slugs[1:], "repocket") {
				t.Fatalf("the manager never removed repocket again: %q", l.slugs)
			}
		})
	}
}

// A failed sweep keeps what it removed: the copy is gone from this computer
// for good, so the line in Changes must stay, through a failed record write
// too.
func TestSweepKeepsWhatAFailedSweepRemoved(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(l *sweepLab)
	}{
		{"a remove by ID fails", func(l *sweepLab) { l.idErr = errors.New("device busy") }},
		{"the second list fails", func(l *sweepLab) { l.listErr, l.listErrAt = errors.New("the engine went away"), 2 }},
		{"the engine changed before the remove by ID", func(l *sweepLab) {
			l.idErr = errors.New("the Docker engine changed during the list")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newSweepLab(t)
			l.copies = []allow.HostCopy{oursHere, oursThere}
			l.deploy("repocket")
			c.set(l)
			if _, err := l.sweep(); err == nil {
				t.Fatal("no error")
			}
			if lines := l.s.seen(sweepID); lines != nil {
				t.Fatalf("seen answers %q for a sweep that did not finish", lines)
			}
			l.mu.Lock()
			l.listErr, l.idErr = nil, nil
			l.now = l.now.Add(sweepRetry + time.Second)
			l.mu.Unlock()
			if err := sweepAfterSeen(t, l); err != nil {
				t.Fatalf("retry: %v", err)
			}
			rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
			if !ok || !rec.Done || !slices.Equal(rec.Removed, []string{"cashpilot-iproyal", "cashpilot-repocket"}) {
				t.Fatalf("record %+v, %v", rec, ok)
			}
		})
	}
	t.Run("the first record write fails", func(t *testing.T) {
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere, oursThere}
		l.deploy("repocket")
		l.idErr = errors.New("device busy")
		fs := &failingSweepStore{Store: l.st, fail: 1}
		l.s.store = fs
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		l.idErr = nil
		l.now = l.now.Add(sweepRetry + time.Second)
		if _, err := l.sweep(); err != nil {
			t.Fatalf("retry: %v", err)
		}
		rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
		if !ok || !rec.Done || !slices.Equal(rec.Removed, []string{"cashpilot-iproyal", "cashpilot-repocket"}) {
			t.Fatalf("record %+v, %v", rec, ok)
		}
	})
}

// failingSweepStore fails the next fail records; with when set, only the
// next fail of those when matches.
type failingSweepStore struct {
	*store.Store
	fail int
	when func(store.SecureVMSweep) bool
}

func (f *failingSweepStore) RecordSecureVMSweep(rec store.SecureVMSweep) error {
	if f.fail > 0 && (f.when == nil || f.when(rec)) {
		f.fail--
		return errors.New("database is locked")
	}
	return f.Store.RecordSecureVMSweep(rec)
}

// waitSweepIdle waits until no sweep of sweepID runs.
func waitSweepIdle(t *testing.T, l *sweepLab) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		l.s.mu.Lock()
		running := l.s.running[sweepID]
		l.s.mu.Unlock()
		if !running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the sweep never ended")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// sweepAfterSeen sweeps once a seen() may have started a sweep in the
// background, which can claim the turn before or after this one does. It
// waits for whichever run took the turn to end, so the record is final.
func sweepAfterSeen(t *testing.T, l *sweepLab) error {
	t.Helper()
	waitSweepIdle(t, l)
	_, err := l.sweep()
	waitSweepIdle(t, l)
	return err
}

// A manager removal that failed is tried again once the copy went by ID,
// so the deployment row goes too and Changes names the copy.
func TestSweepRemovesByIDThenClearsTheRow(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.deploy("repocket")
	l.slugErrOnce = errors.New("still starting")
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("sweep = %v, %v", ran, err)
	}
	if !slices.Equal(l.slugs, []string{"repocket", "repocket"}) || !slices.Equal(l.ids, []string{" a1"}) {
		t.Fatalf("manager %q, by ID %q", l.slugs, l.ids)
	}
	if l.row("repocket") {
		t.Fatal("the deployment row stayed")
	}
	rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
	if !ok || !rec.Done || !slices.Equal(rec.Removed, []string{"cashpilot-repocket"}) {
		t.Fatalf("record %+v, %v", rec, ok)
	}
}

// The manager resolves the engine again, and a "no such container" there
// clears the deployment row. When the resolved engine changed since the
// list, Desktop's copy stays on the first engine. It never counts as
// removed: the sweep fails, and runs again once that engine is the resolved
// one again.
func TestSweepManagerRemovalPinnedToTheListedEngine(t *testing.T) {
	// Another engine, reached over tcp, so no list reads the first one.
	const elsewhere = "tcp://198.51.100.7:2376"
	check := func(t *testing.T, l *sweepLab) {
		t.Helper()
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		if !slices.Equal(l.copies, []allow.HostCopy{oursHere}) {
			t.Fatalf("left %+v", l.copies)
		}
		if rec, ok, _ := l.st.GetSecureVMSweep(sweepID); ok && (rec.Done || slices.Contains(rec.Removed, oursHere.Name)) {
			t.Fatalf("a copy still on its engine was recorded as removed: %+v", rec)
		}
		if lines := l.s.seen(sweepID); lines != nil {
			t.Fatalf("seen answers %q", lines)
		}
		l.mu.Lock()
		l.at, l.onList, l.onSlug = "", nil, nil
		l.now = l.now.Add(sweepRetry + time.Second)
		l.mu.Unlock()
		if err := sweepAfterSeen(t, l); err != nil {
			t.Fatalf("retry: %v", err)
		}
		rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
		if !ok || !rec.Done || !slices.Equal(rec.Removed, []string{oursHere.Name}) || len(l.copies) != 0 || l.row("repocket") {
			t.Fatalf("record %+v, %v; left %+v, rows %v", rec, ok, l.copies, l.row("repocket"))
		}
	}
	t.Run("while the manager resolves", func(t *testing.T) {
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.deploy("repocket")
		l.onSlug = func(string) { l.at = elsewhere }
		check(t, l)
	})
	t.Run("before the manager is asked", func(t *testing.T) {
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.deploy("repocket")
		l.onList = func(n int) {
			if n == 1 {
				l.at = elsewhere
			}
		}
		check(t, l)
		// The manager was never sent to the other engine: its first call
		// came once the listed engine was back.
		if !slices.Equal(l.slugs, []string{"repocket"}) {
			t.Fatalf("manager %q", l.slugs)
		}
	})
}

// The slug a run still owes the services is in the record, so another
// Desktop process, or this one after a restart, removes it, even once a
// record that owes nothing says the sweep finished. The deployment row
// then goes, and the dashboard drops the card of a container that is gone.
func TestSweepOwedSlugOutlivesTheProcess(t *testing.T) {
	failHelper := func(t *testing.T) *sweepLab {
		t.Helper()
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.deploy("repocket")
		l.slugErr = errors.New("still starting")
		// The helper's run: the copy goes by ID, the manager fails twice.
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
		if !ok || rec.Done || !slices.Equal(owedOf(rec), []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr}}) || !l.row("repocket") || len(l.copies) != 0 {
			t.Fatalf("record %+v, %v; rows %v, left %+v", rec, ok, l.row("repocket"), l.copies)
		}
		l.slugErr = nil
		return l
	}
	settled := func(t *testing.T, l *sweepLab) {
		t.Helper()
		rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
		if l.row("repocket") || !ok || !rec.Done || len(rec.Owed) != 0 || !slices.Equal(rec.Removed, []string{oursHere.Name}) {
			t.Fatalf("rows %v; record %+v, %v", l.row("repocket"), rec, ok)
		}
	}
	t.Run("the window's run", func(t *testing.T) {
		l := failHelper(t)
		if ran, err := l.process().sweep(context.Background(), sweepID); !ran || err != nil {
			t.Fatalf("the window's sweep = %v, %v", ran, err)
		}
		settled(t, l)
	})
	t.Run("a restart after a finished record of another process", func(t *testing.T) {
		l := failHelper(t)
		// The window had nothing left to remove and owed nothing.
		if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true}); err != nil {
			t.Fatal(err)
		}
		w := l.process()
		want := []string{i18n.T("go.linuxvm.sweptOurs", "names", oursHere.Name)}
		if lines := w.seen(sweepID); !slices.Equal(lines, want) {
			t.Fatalf("lines %q", lines)
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			l.mu.Lock()
			row := l.row("repocket")
			l.mu.Unlock()
			if !row {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("no process removed the owed slug")
			}
			time.Sleep(5 * time.Millisecond)
		}
		l.s = w
		waitSweepIdle(t, l)
		settled(t, l)
	})
}

// A slug the sweep owes keeps the address of the engine its copies were
// read on, and goes to the manager only pinned to it. A later run on
// another engine, where no list sees the copy, never sends it there: that
// engine's "no such container" would clear the row while the copy stays on
// the first engine, which no list reads (a custom DOCKER_HOST). Neither does
// an engine that moves while the manager resolves. The slug stays owed with
// its address, the row stays, and the run that finds the first engine again
// settles it.
func TestSweepOwedSlugPinnedToItsEngine(t *testing.T) {
	// Another engine, reached over tcp, so no list reads the first one.
	const elsewhere = "tcp://198.51.100.7:2376"
	owesA := []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr}}
	// firstRun ends with the engine moved to elsewhere after the first list:
	// the check before the manager refuses, and the record owes repocket on
	// the first engine.
	firstRun := func(t *testing.T) *sweepLab {
		t.Helper()
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.deploy("repocket")
		l.onList = func(n int) {
			if n == 1 {
				l.at = elsewhere
			}
		}
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
		if !ok || rec.Done || !slices.Equal(owedOf(rec), owesA) || len(l.slugs) != 0 {
			t.Fatalf("record %+v, %v; manager %q", rec, ok, l.slugs)
		}
		l.mu.Lock()
		l.onList = nil
		l.now = l.now.Add(sweepRetry + time.Second)
		l.mu.Unlock()
		return l
	}
	stillOwed := func(t *testing.T, l *sweepLab, left []allow.HostCopy) {
		t.Helper()
		if !l.row("repocket") || !slices.Equal(l.copies, left) {
			t.Fatalf("rows %v, left %+v", l.row("repocket"), l.copies)
		}
		rec, _, _ := l.st.GetSecureVMSweep(sweepID)
		if rec.Done || !slices.Equal(owedOf(rec), owesA) || slices.Contains(rec.Removed, oursHere.Name) {
			t.Fatalf("record %+v", rec)
		}
		for i, pin := range l.pins {
			if pin != oursHere.Addr {
				t.Fatalf("manager call %d pinned to %q", i, pin)
			}
		}
	}
	settles := func(t *testing.T, l *sweepLab, removed []string) {
		t.Helper()
		l.mu.Lock()
		l.at, l.onSlug = "", nil
		l.now = l.now.Add(sweepRetry + time.Second)
		l.mu.Unlock()
		if ran, err := l.sweep(); !ran || err != nil {
			t.Fatalf("sweep on the first engine = %v, %v", ran, err)
		}
		rec, _, _ := l.st.GetSecureVMSweep(sweepID)
		if !rec.Done || len(rec.Owed) != 0 || l.row("repocket") || len(l.copies) != 0 || !slices.Equal(rec.Removed, removed) {
			t.Fatalf("record %+v; rows %v, left %+v", rec, l.row("repocket"), l.copies)
		}
	}
	t.Run("the engine stays on the other one", func(t *testing.T) {
		l := firstRun(t)
		// Another Desktop process, or a restart, reads only the record.
		for _, s := range []*hostCopySweeper{l.s, l.process()} {
			if _, err := s.sweep(context.Background(), sweepID); err == nil {
				t.Fatal("no error")
			}
			stillOwed(t, l, []allow.HostCopy{oursHere})
		}
		if len(l.slugs) != 0 {
			t.Fatalf("the manager was sent %q to the other engine", l.slugs)
		}
		settles(t, l, []string{oursHere.Name})
	})
	t.Run("the engine moves while the manager resolves", func(t *testing.T) {
		l := firstRun(t)
		// The first engine is back, its copy went with the docker CLI, so no
		// list sees it, and the engine moves again inside the manager.
		l.mu.Lock()
		l.at = ""
		l.copies = nil
		l.onSlug = func(string) { l.at = elsewhere }
		l.mu.Unlock()
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		if len(l.slugs) == 0 {
			t.Fatal("the manager was never asked")
		}
		stillOwed(t, l, nil)
		// On the first engine, its "no such container" is the answer.
		settles(t, l, nil)
	})
}

// A slug owed on an engine that the second list reads, and that holds no
// copy of Desktop's of it any more, goes to the engine Desktop resolves now.
// The list read the first engine, so that engine's copy is proven gone, and
// the manager's "no such container" on the resolved engine clears the row.
// Without this the slug stays owed while the engine stays moved, and every
// later run fails before the manager.
func TestSweepOwedSlugMovesOnceItsEngineIsReadEmpty(t *testing.T) {
	const colima = "unix:///home/u/.colima/default/docker.sock"
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.deploy("repocket")
	// Every list reads the default socket and colima's, as ListHostCopies does.
	l.others = []string{oursHere.Addr, colima}
	// `docker context use colima` while the manager resolves: the copy on the
	// default socket is now another engine's to the list.
	l.onSlug = func(string) {
		l.at = colima
		for i, c := range l.copies {
			if c.Engine == "" && c.Addr == oursHere.Addr {
				l.copies[i].Engine = oursHere.Addr
			}
		}
	}
	for i, s := range []*hostCopySweeper{l.s, l.process()} {
		if ran, err := s.sweep(context.Background(), sweepID); !ran && i == 0 || err != nil {
			t.Fatalf("run %d = %v, %v", i, ran, err)
		}
		l.mu.Lock()
		l.now = l.now.Add(sweepRetry + time.Second)
		l.mu.Unlock()
	}
	rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
	if !ok || !rec.Done || len(rec.Owed) != 0 || l.row("repocket") || len(l.copies) != 0 || !slices.Equal(rec.Removed, []string{oursHere.Name}) {
		t.Fatalf("record %+v, %v; rows %v, left %+v", rec, ok, l.row("repocket"), l.copies)
	}
	// The manager went to colima only once the default socket read empty.
	if !slices.Equal(l.pins, []string{oursHere.Addr, colima}) {
		t.Fatalf("manager pinned to %q", l.pins)
	}
}

// The second list reads the first engine but a copy of Desktop's stays
// there, or the list never reads that engine: the slug stays owed on it.
func TestSweepOwedSlugStaysWhileItsEngineHoldsACopy(t *testing.T) {
	const colima = "unix:///home/u/.colima/default/docker.sock"
	for _, c := range []struct {
		name   string
		others []string
		idErr  error
	}{
		{"its copy stays there", []string{oursHere.Addr, colima}, errors.New("device busy")},
		// A tcp DOCKER_HOST: once the engine moves, no list reads it.
		{"no list reads it", []string{colima}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newSweepLab(t)
			l.copies = []allow.HostCopy{oursHere}
			l.deploy("repocket")
			l.others = c.others
			l.idErr = c.idErr
			l.onSlug = func(string) {
				l.at = colima
				for i, h := range l.copies {
					if h.Engine == "" && h.Addr == oursHere.Addr && slices.Contains(c.others, oursHere.Addr) {
						l.copies[i].Engine = oursHere.Addr
					}
				}
			}
			if _, err := l.sweep(); err == nil {
				t.Fatal("no error")
			}
			rec, _, _ := l.st.GetSecureVMSweep(sweepID)
			if rec.Done || !slices.Equal(owedOf(rec), []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr}}) || !l.row("repocket") {
				t.Fatalf("record %+v; rows %v", rec, l.row("repocket"))
			}
			for i, pin := range l.pins {
				if pin != oursHere.Addr {
					t.Fatalf("manager call %d pinned to %q", i, pin)
				}
			}
		})
	}
}

// socketNames makes a socket file and two other names of it in a temp
// folder: a link to the file, and the file's path through a linked folder,
// as /var/run/docker.sock is /run/docker.sock on systemd distros. Each is a
// unix address. It skips where this account cannot make links.
func socketNames(t *testing.T) (real, link, folder string) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "colima", "docker.sock")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(dir, "docker.sock")
	if err := os.Symlink(file, linked); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if err := os.Symlink(filepath.Dir(file), filepath.Join(dir, "run")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	return "unix://" + file, "unix://" + linked, "unix://" + filepath.Join(dir, "run", "docker.sock")
}

// One engine reached under two names of its socket is one engine. A slug
// owed on an engine a list read under one name settles once Desktop
// resolves the other, and a list that read the engine under the other name
// read the slug's engine: the list names a socket by its path after
// symlinks, and the socket file there. Without this a symlinked default
// socket, or DOCKER_HOST on /run where the record says /var/run, keeps the
// slug owed and every run fails before the manager, though the engine is
// readable and empty.
func TestSweepOwedSlugSettlesUnderAnotherNameOfItsEngine(t *testing.T) {
	const elsewhere = "tcp://198.51.100.7:2376"
	real, link, folder := socketNames(t)
	setup := func(t *testing.T, owedAt string) *sweepLab {
		t.Helper()
		l := newSweepLab(t)
		l.canon = runtime.CanonicalEngine
		l.s = l.process()
		g := l.deploy("repocket")
		if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true,
			Owed: []store.SweepOwed{l.entryOn("repocket", owedAt, g)}}); err != nil {
			t.Fatal(err)
		}
		return l
	}
	for _, c := range []struct{ name, owed, resolved string }{
		{"a link to the socket", link, real},
		{"the socket a link names", real, link},
		{"a linked folder", folder, real},
		{"the other name of a linked folder", real, folder},
	} {
		t.Run("Desktop resolves "+c.name, func(t *testing.T) {
			l := setup(t, c.owed)
			l.at = c.resolved
			if ran, err := l.sweep(); !ran || err != nil {
				t.Fatalf("sweep = %v, %v", ran, err)
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); len(rec.Owed) != 0 || l.row("repocket") {
				t.Fatalf("record %+v, rows %v", rec, l.row("repocket"))
			}
		})
		t.Run("a list reads "+c.name+" empty", func(t *testing.T) {
			l := setup(t, c.owed)
			l.at, l.others = elsewhere, []string{c.resolved}
			if ran, err := l.sweep(); !ran || err != nil {
				t.Fatalf("sweep = %v, %v", ran, err)
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); len(rec.Owed) != 0 || l.row("repocket") {
				t.Fatalf("record %+v, rows %v", rec, l.row("repocket"))
			}
			if !slices.Equal(l.pins, []string{elsewhere}) {
				t.Fatalf("manager pinned to %q", l.pins)
			}
		})
		t.Run("a list reads a copy under "+c.name, func(t *testing.T) {
			l := setup(t, c.owed)
			l.at, l.others = elsewhere, []string{c.resolved}
			l.copies = []allow.HostCopy{{Engine: c.resolved, Addr: c.resolved, ID: "a1", Name: oursHere.Name, Slug: "repocket", Ours: true}}
			l.idErr = errors.New("device busy")
			if _, err := l.sweep(); err == nil {
				t.Fatal("no error")
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(rec.Owed, []store.SweepOwed{l.entryOn("repocket", c.owed, l.gen("repocket"))}) || !l.row("repocket") {
				t.Fatalf("record %+v, rows %v", rec, l.row("repocket"))
			}
			if len(l.slugs) != 0 {
				t.Fatalf("the manager was sent %q while the engine holds a copy", l.slugs)
			}
		})
	}
}

// A slug whose copies a list read under a link is owed on the socket the
// link named then. When the link later names another engine, Desktop
// resolving the link is that other engine, and the slug stays owed on the
// first one: its "no such container" there would clear the row while the
// copy may still run on the first.
func TestSweepOwedSlugKeepsTheSocketItsLinkNamed(t *testing.T) {
	real, link, _ := socketNames(t)
	file := strings.TrimPrefix(real, "unix://")
	l := newSweepLab(t)
	l.canon = runtime.CanonicalEngine
	l.s = l.process()
	l.at = link
	l.copies = []allow.HostCopy{{Addr: link, ID: "a1", Name: oursHere.Name, Slug: "repocket", Ours: true}}
	l.deploy("repocket")
	l.slugErr = errors.New("still starting")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	owesReal := []store.SweepOwed{{Slug: "repocket", Addr: runtime.CanonicalEngine(real)}}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(owedOf(rec), owesReal) {
		t.Fatalf("record %+v", rec)
	}
	// The link now names another engine's socket.
	other := filepath.Join(filepath.Dir(file), "other.sock")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	path := strings.TrimPrefix(link, "unix://")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, path); err != nil {
		t.Fatal(err)
	}
	l.slugErr = nil
	calls := len(l.slugs)
	l.now = l.now.Add(sweepRetry + time.Second)
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(owedOf(rec), owesReal) || !l.row("repocket") || len(l.slugs) != calls {
		t.Fatalf("record %+v, rows %v, manager %q", rec, l.row("repocket"), l.slugs[calls:])
	}
}

// A slug owed on engine A never settles on a list's read of engine B, even
// when B's path links to A's socket by the time the run compares them: the
// list read B's socket file, not A's. Without this, B's empty read stands
// for A, the retry goes to the engine Desktop resolves, and its "no such
// container" clears the row while A's copy may still run.
func TestSweepOwedSlugNeverMovesOnALinkMadeAfterTheList(t *testing.T) {
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	for _, name := range []string{"a.sock", "b.sock", "c.sock"} {
		if err := os.WriteFile(at(name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(at("c.sock"), at("probe.sock")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	l := newSweepLab(t)
	l.canon = runtime.CanonicalEngine
	l.s = l.process()
	g := l.deploy("repocket")
	owed := l.entryOn("repocket", "unix://"+at("a.sock"), g)
	if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true, Owed: []store.SweepOwed{owed}}); err != nil {
		t.Fatal(err)
	}
	// Desktop resolves c, and every list reads b, which is empty. Once the
	// second list read b, b becomes a link to a.
	l.at, l.others = "unix://"+at("c.sock"), []string{"unix://" + at("b.sock")}
	l.afterList = func(n int) {
		if n != 2 {
			return
		}
		if err := os.Remove(at("b.sock")); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(at("a.sock"), at("b.sock")); err != nil {
			t.Error(err)
		}
	}
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if len(l.pins) != 0 {
		t.Fatalf("the manager was sent to %q", l.pins)
	}
	l.stays("repocket", g)
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(rec.Owed, []store.SweepOwed{owed}) {
		t.Fatalf("record %+v, want %+v still owed", rec, owed)
	}
}

// owesOnSocket is a lab whose record owes repocket, of the row's generation,
// on the default socket as a list read it: socket file 7 of the engine that
// gives the ID daemon ("" gives none). It returns the entry.
func owesOnSocket(t *testing.T, daemon string) (*sweepLab, store.SweepOwed) {
	t.Helper()
	l := newSweepLab(t)
	l.sockets = map[string]allow.SocketID{oursHere.Addr: {Dev: 1, Ino: 7}}
	l.daemons = map[string]string{oursHere.Addr: daemon}
	owed := l.entryOn("repocket", oursHere.Addr, l.deploy("repocket"))
	if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true, Owed: []store.SweepOwed{owed}}); err != nil {
		t.Fatal(err)
	}
	return l, owed
}

// startAgain is the engine at the default socket starting again, as after a
// reboot or a restart of the engine: a new socket file at the path, from the
// engine that gives the ID daemon. The caller holds l.mu, or no sweep runs.
func (l *sweepLab) startAgain(daemon string) {
	l.sockets[oursHere.Addr] = allow.SocketID{Dev: 1, Ino: l.sockets[oursHere.Addr].Ino + 1}
	l.daemons[oursHere.Addr] = daemon
}

// An engine that starts again makes a new socket file at its path. With the
// ID it gave before, it is the engine a slug was owed on: the entry takes
// the new socket file, the manager's "no such container" there clears the
// row, and an entry whose row is gone or replaced settles once a list read
// the engine with no copy of Desktop's of it there. Without this, an entry
// owed from before a reboot never settles: each run fails while the row is
// there, and the record owes the entry for good once it is gone.
func TestSweepOwedSlugFollowsItsEngineToANewSocketFile(t *testing.T) {
	settled := func(t *testing.T, l *sweepLab) {
		t.Helper()
		if ran, err := l.sweep(); !ran || err != nil {
			t.Fatalf("sweep = %v, %v", ran, err)
		}
		settledAll(t, l)
		if len(l.copies) != 0 {
			t.Fatalf("left %+v", l.copies)
		}
	}
	t.Run("the row is still there", func(t *testing.T) {
		l, _ := owesOnSocket(t, "engine-a")
		l.startAgain("engine-a")
		settled(t, l)
		if l.row("repocket") || !l.marked("repocket") {
			t.Fatalf("row %v, marked removed %v", l.row("repocket"), l.marked("repocket"))
		}
	})
	t.Run("a run owed it, then the engine started again", func(t *testing.T) {
		l := newSweepLab(t)
		l.sockets = map[string]allow.SocketID{oursHere.Addr: {Dev: 1, Ino: 7}}
		l.daemons = map[string]string{oursHere.Addr: "engine-a"}
		l.copies = []allow.HostCopy{oursHere}
		g := l.deploy("repocket")
		l.slugErr = errors.New("still starting")
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		want := []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr, Socket: allow.SocketID{Dev: 1, Ino: 7}, Daemon: "engine-a", Gen: g}}
		if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(rec.Owed, want) || len(l.copies) != 0 {
			t.Fatalf("record %+v, left %+v", rec, l.copies)
		}
		l.slugErr = nil
		l.startAgain("engine-a")
		l.now = l.now.Add(sweepRetry + time.Second)
		settled(t, l)
		if l.row("repocket") {
			t.Fatal("the row stays")
		}
	})
	t.Run("the user removed the row", func(t *testing.T) {
		l, _ := owesOnSocket(t, "engine-a")
		if err := l.st.DeleteDeployment("repocket"); err != nil {
			t.Fatal(err)
		}
		l.startAgain("engine-a")
		settled(t, l)
	})
	t.Run("the user deployed again", func(t *testing.T) {
		l, _ := owesOnSocket(t, "engine-a")
		g := l.deploy("repocket")
		l.startAgain("engine-a")
		settled(t, l)
		l.stays("repocket", g)
	})
	// The carried entry names the engine by its ID, so the manager's session
	// passes for it on the new socket file and takes the row and its copy.
	// The first list read that copy on the same engine, so the record names
	// it as removed.
	t.Run("Docker started the copy again", func(t *testing.T) {
		l, _ := owesOnSocket(t, "engine-a")
		l.startAgain("engine-a")
		l.copies = []allow.HostCopy{oursHere}
		settled(t, l)
		if l.row("repocket") || len(l.slugs) != 2 {
			t.Fatalf("row %v, manager asked %d times", l.row("repocket"), len(l.slugs))
		}
		if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(rec.Removed, []string{oursHere.Name}) {
			t.Fatalf("record %+v, want %s removed", rec, oursHere.Name)
		}
	})
	// The manager's session after the first list reaches the engine on its
	// new socket file, and the ID it gives there is the entry's: one removal
	// takes the row.
	t.Run("the engine starts again between the lists", func(t *testing.T) {
		l, _ := owesOnSocket(t, "engine-a")
		l.afterList = func(n int) {
			if n == 1 {
				l.startAgain("engine-a")
			}
		}
		settled(t, l)
		if l.row("repocket") || len(l.slugs) != 1 {
			t.Fatalf("row %v, manager asked %d times", l.row("repocket"), len(l.slugs))
		}
	})
}

// noOweStore fails every write of owed entries, and counts them.
type noOweStore struct {
	*store.Store
	writes int
}

func (n *noOweStore) OweSecureVMSweep(string, []store.SweepOwed) error {
	n.writes++
	return errors.New("database is locked")
}

// An engine that starts again with the same ID is the engine an entry was
// owed on, for the copies the second list keeps there too. Here the entry is
// owed on colima's socket, which Desktop no longer resolves. colima starts
// again with a new socket file, and Desktop's copy there stays, because its
// removal by ID fails. The entry's engine then does not read clean, so it is
// not sent to the resolved engine, whose "no such container" would clear
// the row while the copy still runs on colima. The manager is never asked.
func TestSweepOwedSlugStaysWhileItsEngineThatStartedAgainKeepsACopy(t *testing.T) {
	colima := oursThere.Engine
	l := newSweepLab(t)
	l.sockets = map[string]allow.SocketID{colima: {Dev: 1, Ino: 7}}
	l.daemons = map[string]string{colima: "engine-x"}
	g := l.deploy("repocket")
	owed := l.entryOn("repocket", colima, g)
	if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true, Owed: []store.SweepOwed{owed}}); err != nil {
		t.Fatal(err)
	}
	// colima starts again with the same ID on socket file 8, and starts
	// Desktop's copy again; its removal by ID fails.
	l.sockets[colima] = allow.SocketID{Dev: 1, Ino: 8}
	l.copies = []allow.HostCopy{{Engine: colima, Addr: colima, ID: "x1", Name: "cashpilot-repocket", Slug: "repocket", Ours: true}}
	l.idErr = errors.New("device or resource busy")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if len(l.slugs) != 0 {
		t.Fatalf("the manager was sent %q, pinned to %q", l.slugs, l.pins)
	}
	l.stays("repocket", g)
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(rec.Owed, []store.SweepOwed{owed}) {
		t.Fatalf("record %+v, want %+v still owed", rec, owed)
	}
	if len(l.copies) != 1 {
		t.Fatalf("left %+v", l.copies)
	}
}

// A copy of Desktop's on the resolved engine that only the second list
// reads, after the engine started again with the same ID, is the entry
// already owed there: no second entry is written before the copy goes. Here
// every write of owed entries fails, which would keep the copy; it goes, and
// the entry settles.
func TestSweepLateCopyOnAnEngineThatStartedAgainIsTheEntryOwed(t *testing.T) {
	l, _ := owesOnSocket(t, "engine-a")
	st := &noOweStore{Store: l.st}
	l.s.store = st
	// After the first list read socket file 7, the engine starts again on
	// socket file 8 and starts Desktop's copy again.
	l.afterList = func(n int) {
		if n == 1 {
			l.startAgain("engine-a")
			l.copies = []allow.HostCopy{oursHere}
		}
	}
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("sweep = %v, %v", ran, err)
	}
	if st.writes != 0 {
		t.Fatalf("%d writes of owed entries, want none", st.writes)
	}
	if len(l.copies) != 0 || l.row("repocket") {
		t.Fatalf("left %+v, row %v", l.copies, l.row("repocket"))
	}
	settledAll(t, l)
}

// A slug owed on an engine stays owed, and its row stays, once another
// engine is at its path: one that gives another ID, whatever socket file it
// made, or, when either gives no ID, another socket file. The manager is not
// asked: that engine's "no such container" would clear the row while the
// copy may still run on the first engine. Once the row is gone, the entry is
// no failure, and it stays owed until a list reads its engine again.
func TestSweepOwedSlugStaysOnItsEngineWhenAnotherTakesItsPath(t *testing.T) {
	for _, c := range []struct {
		name         string
		owedOn, then string
		sameFile     bool
	}{
		{"another engine makes a new socket file", "engine-a", "engine-b", false},
		{"another engine's socket file has the same inode", "engine-a", "engine-b", true},
		{"no ID was read, and another socket file is there", "", "engine-b", false},
		{"no engine gives an ID, and another socket file is there", "", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			l, owed := owesOnSocket(t, c.owedOn)
			l.startAgain(c.then)
			if c.sameFile {
				l.sockets[oursHere.Addr] = owed.Socket
			}
			if _, err := l.sweep(); !errors.Is(err, errSweepEngineMoved) {
				t.Fatalf("sweep = %v, want the engine-moved refusal", err)
			}
			l.stays("repocket", owed.Gen)
			if len(l.slugs) != 0 {
				t.Fatalf("the manager was sent %q", l.slugs)
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(rec.Owed, []store.SweepOwed{owed}) {
				t.Fatalf("record %+v, want %+v still owed", rec, owed)
			}
			// The user removes the card: the entry is no failure, and the
			// record still owes it.
			if err := l.st.DeleteDeployment("repocket"); err != nil {
				t.Fatal(err)
			}
			l.now = l.now.Add(sweepRetry + time.Second)
			if ran, err := l.sweep(); !ran || err != nil {
				t.Fatalf("sweep = %v, %v", ran, err)
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !rec.Done || !slices.Equal(rec.Owed, []store.SweepOwed{owed}) {
				t.Fatalf("record %+v, want %+v still owed", rec, owed)
			}
		})
	}
}

// A retry on the resolved engine that fails leaves the slug owed on the
// engine its copies were last read on. Only a removal there that succeeds
// moves it. Otherwise a tcp DOCKER_HOST that no list reads would keep the
// slug once the user is back on the first engine, and every run there
// would fail before the manager.
func TestSweepOwedSlugKeepsItsEngineWhenTheRetryElsewhereFails(t *testing.T) {
	// Another engine, reached over tcp, so no list reads it once unset.
	const elsewhere = "tcp://198.51.100.7:2376"
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.deploy("repocket")
	// 1. The first list reads the copy on the default socket. DOCKER_HOST
	// then points at the tcp engine, so the manager is not asked there; the
	// copy then goes with the docker CLI, and the second list, which still
	// reads the default socket, finds it empty. The retry on the tcp engine
	// fails once.
	l.onList = func(n int) {
		switch n {
		case 1:
			l.at, l.others = elsewhere, []string{oursHere.Addr}
		case 2:
			l.copies = nil
		}
	}
	l.slugErrOnce = errors.New("still starting")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(owedOf(rec), []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr}}) || !l.row("repocket") {
		t.Fatalf("record %+v, rows %v; want repocket owed on the engine its copies were read on", rec, l.row("repocket"))
	}
	if !slices.Equal(l.pins, []string{elsewhere}) {
		t.Fatalf("manager pinned to %q", l.pins)
	}
	// 2. DOCKER_HOST is unset: back on the default socket, and no list reads
	// the tcp engine. Its "no such container" there clears the row.
	l.onList = nil
	l.at, l.others = "", nil
	l.now = l.now.Add(sweepRetry + time.Second)
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("sweep on the first engine = %v, %v", ran, err)
	}
	rec, _, _ := l.st.GetSecureVMSweep(sweepID)
	if !rec.Done || len(rec.Owed) != 0 || l.row("repocket") {
		t.Fatalf("record %+v, rows %v", rec, l.row("repocket"))
	}
}

// The retry of an owed entry never goes to an engine where a copy of
// Desktop's of its slug stayed. Repocket is owed on the default socket. The
// second list reads that socket empty, its copy gone with the docker CLI,
// and reads Desktop's copy on colima, whose remove by ID fails. Desktop
// then resolves colima. The manager's "no such container" there would
// clear the row while that copy still runs, so the entry stays owed on its
// engine and the manager is not asked on colima. Once that copy goes, the
// next run settles the entry.
func TestSweepOwedSlugStaysWhileTheRetryEngineKeepsACopy(t *testing.T) {
	const colima = "unix:///home/u/.colima/default/docker.sock"
	l := newSweepLab(t)
	there := allow.HostCopy{Engine: colima, Addr: colima, ID: "b9", Name: "cashpilot-repocket", Slug: "repocket", Ours: true}
	l.copies = []allow.HostCopy{oursHere, there}
	l.deploy("repocket")
	l.others = []string{oursHere.Addr, colima}
	l.slugErrOnce = errors.New("still starting")
	l.onList = func(n int) {
		if n == 2 {
			l.copies = slices.DeleteFunc(l.copies, func(c allow.HostCopy) bool { return c.ID == oursHere.ID })
		}
	}
	l.afterList = func(n int) {
		if n == 2 {
			l.at = colima
		}
	}
	l.idErr = errors.New("device busy")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	rec, _, _ := l.st.GetSecureVMSweep(sweepID)
	if rec.Done || !slices.Equal(owedOf(rec), []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr}}) || !l.row("repocket") {
		t.Fatalf("record %+v, row %v; want repocket owed on the default socket and its row kept while b9 stays on colima", rec, l.row("repocket"))
	}
	if !slices.Equal(l.pins, []string{oursHere.Addr}) {
		t.Fatalf("manager pinned to %q; want no call on colima, where b9 stays", l.pins)
	}
	// b9 can go now: the next run removes it and settles the entry.
	l.mu.Lock()
	l.idErr, l.onList, l.afterList = nil, nil, nil
	l.now = l.now.Add(sweepRetry + time.Second)
	l.mu.Unlock()
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("the next run = %v, %v", ran, err)
	}
	rec, _, _ = l.st.GetSecureVMSweep(sweepID)
	if !rec.Done || len(rec.Owed) != 0 || l.row("repocket") || len(l.copies) != 0 {
		t.Fatalf("record %+v, row %v, left %+v", rec, l.row("repocket"), l.copies)
	}
}

// A missing ID never names the engine an entry was owed on. Repocket is
// owed on a tcp engine that gave engine-a, and the engine at that address
// now refuses /info, so the list reads it with no ID. Or the entry names no
// ID, and the list reads an engine there that gives one. Either way the
// manager is never asked there, whether or not the row is still the
// entry's, and the entry stays owed rather than settle on that engine's "no
// such container".
func TestSweepOwedSlugStaysWhileItsEngineIsReadWithNoID(t *testing.T) {
	const tcp = "tcp://198.51.100.7:2376"
	for _, c := range []struct {
		name         string
		owed, listed string
		replaced     bool
	}{
		{"the list reads no ID", "engine-a", "", false},
		{"the list reads no ID, the row replaced", "engine-a", "", true},
		{"the entry names no ID", "", "engine-a", false},
		{"the entry names no ID, the row replaced", "", "engine-a", true},
	} {
		replaced := c.replaced
		t.Run(c.name, func(t *testing.T) {
			l := newSweepLab(t)
			g := l.deploy("repocket")
			l.at = tcp
			l.daemons = map[string]string{tcp: c.listed}
			owed := store.SweepOwed{Slug: "repocket", Addr: tcp, Daemon: c.owed, Gen: g}
			if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true, Owed: []store.SweepOwed{owed}}); err != nil {
				t.Fatal(err)
			}
			if replaced {
				l.deploy("repocket")
			}
			_, err := l.sweep()
			if !replaced && err == nil {
				t.Fatal("no error while the row is the entry's")
			}
			rec, _, _ := l.st.GetSecureVMSweep(sweepID)
			if !slices.Equal(rec.Owed, []store.SweepOwed{owed}) || len(rec.Settled) != 0 {
				t.Fatalf("record %+v, want %+v still owed", rec, owed)
			}
			if len(l.slugs) != 0 {
				t.Fatalf("the manager was asked for %q on an engine with no ID", l.slugs)
			}
			if !replaced && l.gen("repocket") != g {
				t.Fatal("the row went")
			}
		})
	}
}

// An entry whose engine was read with nothing to check it by never goes to
// the manager, even once the engine Desktop resolves moved to its address
// after a list that did not read that address: no read there can be
// compared with the entry's engine. Repocket is owed on a tcp engine with
// no ID, and the resolved engine moves there right after the first list.
func TestSweepNeverSendsAnEntryWithNothingToCheck(t *testing.T) {
	const tcp = "tcp://198.51.100.7:2376"
	l := newSweepLab(t)
	g := l.deploy("repocket")
	l.daemons = map[string]string{tcp: ""}
	owed := store.SweepOwed{Slug: "repocket", Addr: tcp, Gen: g}
	if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true, Owed: []store.SweepOwed{owed}}); err != nil {
		t.Fatal(err)
	}
	l.afterList = func(n int) {
		if n == 1 {
			l.at = tcp
		}
	}
	if _, err := l.sweep(); !errors.Is(err, errSweepEngineMoved) {
		t.Fatalf("sweep: %v, want the engine moved", err)
	}
	rec, _, _ := l.st.GetSecureVMSweep(sweepID)
	if !slices.Equal(rec.Owed, []store.SweepOwed{owed}) || len(rec.Settled) != 0 {
		t.Fatalf("record %+v, want %+v still owed", rec, owed)
	}
	if len(l.slugs) != 0 {
		t.Fatalf("the manager was asked for %q on an engine with nothing to check", l.slugs)
	}
	l.stays("repocket", g)
}

// A run that stops because install.json no longer names its install closed,
// after a copy went by ID while the manager's removal of its slug failed,
// leaves that slug owed in the record. Once install.json reads closed again
// for the same install, a later run settles it, so the deployment row does
// not outlive its copy.
func TestSweepStoppedByTheGateLeavesTheSlugOwed(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere, oursThere}
	l.deploy("repocket")
	l.slugErr = errors.New("still starting")
	l.onID = func(id string) {
		if id == oursHere.ID {
			l.gateClosed = false
		}
	}
	if _, err := l.sweep(); !errors.Is(err, errSweepInstallGone) {
		t.Fatalf("sweep: %v, want the install gone", err)
	}
	if !slices.Equal(l.copies, []allow.HostCopy{oursThere}) || !l.row("repocket") {
		t.Fatalf("rows %v, left %+v", l.row("repocket"), l.copies)
	}
	l.gateClosed, l.onID, l.slugErr = true, nil, nil
	for range 3 {
		l.now = l.now.Add(sweepRetry + time.Second)
		for _, s := range []*hostCopySweeper{l.s, l.process()} {
			if _, err := s.sweep(context.Background(), sweepID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !rec.Done || len(rec.Owed) != 0 || l.row("repocket") || len(l.copies) != 0 {
		t.Fatalf("record %+v, rows %v, left %+v", rec, l.row("repocket"), l.copies)
	}
}

// A sweep still running when Undo finishes and a host deploy follows never
// removes that deploy: before each write and each removal it reads that
// install.json still names this install closed, and stops once it does not.
// Its record then says only what it removed and settled, never done, so
// Changes shows nothing of it.
func TestSweepStopsWhenUndoReopensTheGate(t *testing.T) {
	afterUndo := allow.HostCopy{Addr: "unix:///var/run/docker.sock", ID: "d1", Name: "cashpilot-repocket", Slug: "repocket", Ours: true}
	t.Run("between the lists", func(t *testing.T) {
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.deploy("repocket")
		l.onList = func(n int) {
			if n == 2 {
				l.gateClosed = false
				l.copies = []allow.HostCopy{afterUndo}
			}
		}
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		if len(l.ids) != 0 || !slices.Equal(l.copies, []allow.HostCopy{afterUndo}) {
			t.Fatalf("removed by ID %q after Undo; left %+v", l.ids, l.copies)
		}
		if rec, ok, _ := l.st.GetSecureVMSweep(sweepID); !ok || rec.Done || len(rec.Owed) != 0 || !slices.Equal(rec.Removed, []string{oursHere.Name}) {
			t.Fatalf("record %+v, %v; want what it removed before Undo, not done", rec, ok)
		}
	})
	t.Run("during the first list", func(t *testing.T) {
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.deploy("repocket")
		l.onList = func(n int) {
			if n == 1 {
				l.gateClosed = false
			}
		}
		if _, err := l.sweep(); err == nil {
			t.Fatal("no error")
		}
		if len(l.slugs) != 0 || len(l.ids) != 0 {
			t.Fatalf("removed %q, by ID %q after Undo", l.slugs, l.ids)
		}
		if _, ok, _ := l.st.GetSecureVMSweep(sweepID); ok {
			t.Fatal("a sweep across Undo was recorded")
		}
	})
}

// The manager failing for good does not stop the removal by ID: the copy
// goes now, and the sweep runs again for the rest.
func TestSweepRemovesByIDWhenTheManagerFails(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.deploy("repocket")
	l.slugErr = errors.New("still starting")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if len(l.copies) != 0 || !slices.Equal(l.ids, []string{" a1"}) {
		t.Fatalf("left %+v after %q", l.copies, l.ids)
	}
}

// seen answers the record's lines once there is one, and starts the sweep
// until then.
func TestSweepSeenStartsTheSweep(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	if lines := l.s.seen(sweepID); lines != nil {
		t.Fatalf("lines before any sweep: %q", lines)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if rec, ok, _ := l.st.GetSecureVMSweep(sweepID); ok && rec.Done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("seen never started the sweep")
		}
		time.Sleep(10 * time.Millisecond)
	}
	want := []string{i18n.T("go.linuxvm.sweptOurs", "names", "cashpilot-repocket")}
	if lines := l.s.seen(sweepID); !slices.Equal(lines, want) {
		t.Fatalf("lines %q, want %q", lines, want)
	}
}

// Two reads at once run one sweep.
func TestSweepOneAtATime(t *testing.T) {
	l := newSweepLab(t)
	if !l.s.claim(sweepID) {
		t.Fatal("the first claim failed")
	}
	l.now = l.now.Add(time.Hour)
	if l.s.claim(sweepID) {
		t.Fatal("a second sweep ran beside the first")
	}
	l.s.release(sweepID)
	if !l.s.claim(sweepID) {
		t.Fatal("no sweep after the first ended")
	}
}

// installEngine counts Install.
type installEngine struct {
	securevm.Engine
	installs int
}

func (e *installEngine) Install(context.Context, securevm.Progress) error {
	e.installs++
	return nil
}

// The binding removes Desktop's own copies and leaves the others. It then
// runs Install again, so the command shows once nothing is left. It records
// no sweep, because no install has run. Without a sweeper it refuses, and a
// removal that fails runs no Install.
func TestSecureVMRemoveHostCopiesBinding(t *testing.T) {
	if _, err := (&App{}).SecureVMRemoveHostCopies(); err == nil {
		t.Fatal("no error without a sweeper")
	}
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere, otherHere}
	e := &installEngine{}
	useSecureVMEngine(t, e)
	a := &App{secureVMSweeper: l.s, ctx: context.Background()}
	removed, err := a.SecureVMRemoveHostCopies()
	if err != nil || !slices.Equal(removed, []string{"cashpilot-repocket"}) {
		t.Fatalf("removed %q, %v", removed, err)
	}
	if len(l.copies) != 1 || l.copies[0] != otherHere {
		t.Fatalf("left %+v", l.copies)
	}
	if e.installs != 1 {
		t.Fatalf("Install ran %d times, want once", e.installs)
	}
	if _, ok, _ := l.st.GetSecureVMSweep(sweepID); ok {
		t.Fatal("the binding's removal recorded a sweep")
	}
	l.copies = []allow.HostCopy{oursHere}
	l.slugErr, l.idErr = errors.New("the engine refused"), errors.New("the engine refused")
	if _, err := a.SecureVMRemoveHostCopies(); err == nil || e.installs != 1 {
		t.Fatalf("a failed removal: %v, %d installs", err, e.installs)
	}
}

// hookStore runs afterGet once, after the next record read, and afterRow
// once, after the next deployment row read.
type hookStore struct {
	*store.Store
	afterGet, afterRow func()
}

func (h *hookStore) GetSecureVMSweep(installID string) (store.SecureVMSweep, bool, error) {
	rec, ok, err := h.Store.GetSecureVMSweep(installID)
	if f := h.afterGet; f != nil {
		h.afterGet = nil
		f()
	}
	return rec, ok, err
}

func (h *hookStore) GetDeployment(slug string) (store.Deployment, bool, error) {
	dep, ok, err := h.Store.GetDeployment(slug)
	if f := h.afterRow; f != nil {
		h.afterRow = nil
		f()
	}
	return dep, ok, err
}

// owing is a lab whose first run took repocket's copy by ID and could not
// remove it through the manager: the record owes repocket on the copy's
// engine, with the generation of its row.
func owing(t *testing.T) *sweepLab {
	t.Helper()
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	g := l.deploy("repocket")
	l.slugErr = errors.New("still starting")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(rec.Owed, []store.SweepOwed{l.entryOn("repocket", oursHere.Addr, g)}) {
		t.Fatalf("record %+v", rec)
	}
	l.slugErr = nil
	l.now = l.now.Add(sweepRetry + time.Second)
	return l
}

// sweepAll runs a sweep in each of ss a minute after the last, and fails on
// an error.
func sweepAll(t *testing.T, l *sweepLab, ss ...*hostCopySweeper) {
	t.Helper()
	for _, s := range ss {
		l.mu.Lock()
		l.now = l.now.Add(sweepRetry + time.Second)
		l.mu.Unlock()
		if _, err := s.sweep(context.Background(), sweepID); err != nil {
			t.Fatal(err)
		}
	}
}

// settledAll fails unless the record is done and owes nothing.
func settledAll(t *testing.T, l *sweepLab) {
	t.Helper()
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !rec.Done || len(rec.Owed) != 0 {
		t.Fatalf("record %+v", rec)
	}
}

// The manager's removal takes the row's container, so the record names it
// at once. Another copy of Desktop's of the slug the first list read there
// counts only once its removal went: here it stays through the manager and
// its removal by ID fails, so the record does not name it.
func TestSweepNamesACopyOnlyOnceItWent(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere, oursHere2}
	l.deploy("repocket")
	l.onList = func(n int) {
		if n == 2 && !slices.Contains(l.copies, oursHere2) {
			l.copies = append(l.copies, oursHere2)
		}
	}
	l.idErr = errors.New("permission denied")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if !slices.Equal(l.slugs, []string{"repocket"}) || !slices.Equal(l.copies, []allow.HostCopy{oursHere2}) {
		t.Fatalf("manager %q, left %+v", l.slugs, l.copies)
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Equal(rec.Removed, []string{oursHere.Name}) {
		t.Fatalf("record %+v, want only %s removed", rec, oursHere.Name)
	}
}

// A process whose record write failed keeps the entry it still owes in its
// memory. Another process then reads the copy and removes it through the
// services, at once or on its next run, and the user deploys the earner
// again. The entry this process replays from its memory names the first
// row, which is gone: the manager answers that, and the user's deploy stays.
func TestSweepStaleEntryInMemoryNeverRemovesARedeploy(t *testing.T) {
	for _, later := range []bool{false, true} {
		name := "the other process settles at once"
		if later {
			name = "the other process settles on its next run"
		}
		t.Run(name, func(t *testing.T) {
			l := newSweepLab(t)
			l.copies = []allow.HostCopy{oursHere}
			l.deploy("repocket")
			// 1. The manager and the removal by ID fail, and so does the record
			// write: this process keeps the entry in its memory. The record
			// holds only the entry written before the removal.
			l.slugErr, l.idErr = errors.New("still starting"), errors.New("device busy")
			fs := &failingSweepStore{Store: l.st, fail: 1}
			l.s.store = fs
			if _, err := l.sweep(); err == nil || fs.fail != 0 {
				t.Fatalf("sweep: %v, %d record writes still to fail", err, fs.fail)
			}
			if len(l.s.pending[sweepID].owed) != 1 {
				t.Fatalf("this process keeps %+v", l.s.pending[sweepID])
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); rec.Done || len(rec.Removed) != 0 {
				t.Fatalf("the failed write left %+v", rec)
			}
			// 2. Another process reads the copy and settles repocket.
			l.idErr = nil
			other := l.process()
			if later {
				if _, err := other.sweep(context.Background(), sweepID); err == nil {
					t.Fatal("no error")
				}
				l.now = l.now.Add(sweepRetry + time.Second)
			}
			l.slugErr = nil
			if ran, err := other.sweep(context.Background(), sweepID); !ran || err != nil {
				t.Fatalf("the other process's sweep = %v, %v", ran, err)
			}
			if l.row("repocket") || len(l.copies) != 0 {
				t.Fatalf("the other process did not settle it: row %v, left %+v", l.row("repocket"), l.copies)
			}
			settledAll(t, l)
			// 3. The user deploys repocket again; this process sweeps from its
			// memory.
			g := l.deploy("repocket")
			calls := len(l.slugs)
			sweepAll(t, l, l.s)
			if len(l.slugs) == calls {
				t.Fatal("this process never replayed its entry")
			}
			l.stays("repocket", g)
			settledAll(t, l)
		})
	}
}

// A process reads a record that owes repocket. Before it sends the entry to
// the services, another process settles it and the user deploys the earner
// again. The entry names the first row: the manager answers that it is gone,
// and the user's deploy stays.
func TestSweepStaleEntryFromTheRecordNeverRemovesARedeploy(t *testing.T) {
	l := owing(t)
	var g string
	x := l.process()
	x.store = &hookStore{Store: l.st, afterGet: func() {
		if ran, err := l.process().sweep(context.Background(), sweepID); !ran || err != nil {
			t.Errorf("Y's sweep = %v, %v", ran, err)
		}
		g = l.deploy("repocket")
	}}
	if ran, err := x.sweep(context.Background(), sweepID); !ran || err != nil {
		t.Fatalf("X's sweep = %v, %v", ran, err)
	}
	if g == "" {
		t.Fatal("Y never ran")
	}
	l.stays("repocket", g)
	settledAll(t, l)
}

// A process reads a record that owes repocket. Another process settles it,
// and this process then fails on it, as the manager fails, and writes the
// entry back in its record. The user deploys the earner again; every
// process sweeps later. The entry names the first row: each manager answer
// says it is gone, the entry settles, and the user's deploy stays.
func TestSweepEntryWrittenBackAfterASettleNeverRemovesARedeploy(t *testing.T) {
	l := owing(t)
	x := l.process()
	x.store = &hookStore{Store: l.st, afterGet: func() {
		if ran, err := l.process().sweep(context.Background(), sweepID); !ran || err != nil {
			t.Errorf("Y's sweep = %v, %v", ran, err)
		}
		l.mu.Lock()
		l.slugErr = errors.New("still starting")
		l.copies = append(l.copies, oursThere)
		l.mu.Unlock()
	}}
	if _, err := x.sweep(context.Background(), sweepID); err == nil {
		t.Fatal("no error")
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !slices.Contains(rec.Removed, oursThere.Name) || len(rec.Owed) == 0 || l.row("repocket") {
		t.Fatalf("after X's write: record %+v, row %v", rec, l.row("repocket"))
	}
	l.mu.Lock()
	l.slugErr = nil
	l.mu.Unlock()
	g := l.deploy("repocket")
	sweepAll(t, l, x, l.s, l.process())
	l.stays("repocket", g)
	settledAll(t, l)
}

// A run settles an entry, and then its record write fails: the record still
// owes the entry. The user deploys the earner again; another process sweeps,
// and this one a minute later. The entry names the first row: the user's
// deploy stays, and the entry settles. The run may have carried the entry
// from the record, or read the slug's copy again, and may have failed after
// the settle.
func TestSweepEntrySettledBeforeAFailedWriteNeverRemovesARedeploy(t *testing.T) {
	for _, c := range []struct {
		name string
		// idErr keeps the copy through the first run, so the second reads it.
		idErr error
		// failAfter fails the second run's second list, after the settle.
		failAfter bool
	}{
		{"it carried the entry", nil, false},
		{"it read the slug's copy", errors.New("device busy"), false},
		{"it carried the entry and then failed", nil, true},
		{"it read the slug's copy and then failed", errors.New("device busy"), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newSweepLab(t)
			l.copies = []allow.HostCopy{oursHere}
			l.deploy("repocket")
			l.slugErr, l.idErr = errors.New("still starting"), c.idErr
			fs := &failingSweepStore{Store: l.st}
			l.s.store = fs
			// 1. The manager fails: the record owes repocket.
			if _, err := l.sweep(); err == nil {
				t.Fatal("no error")
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); rec.Done || !slices.Equal(owedOf(rec), []store.SweepOwed{{Slug: "repocket", Addr: oursHere.Addr}}) {
				t.Fatalf("record %+v", rec)
			}
			// 2. A minute later the manager settles it, and the record write
			// fails.
			l.slugErr, l.idErr = nil, nil
			l.now = l.now.Add(sweepRetry + time.Second)
			fs.fail = 1
			if c.failAfter {
				l.listErr, l.listErrAt = errors.New("the engine went away"), l.lists+2
			}
			if _, err := l.sweep(); err == nil || !strings.Contains(err.Error(), "database is locked") {
				t.Fatalf("the failed record write went unreported: %v", err)
			}
			l.listErr = nil
			if l.row("repocket") || len(l.copies) != 0 {
				t.Fatalf("the manager did not settle repocket: row %v, left %+v", l.row("repocket"), l.copies)
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); len(rec.Owed) != 1 {
				t.Fatalf("record %+v, want the entry still owed", rec)
			}
			// 3. The user deploys repocket again.
			g := l.deploy("repocket")
			// 4. Another process sweeps, and this one a minute later.
			sweepAll(t, l, l.process(), l.s)
			l.stays("repocket", g)
			settledAll(t, l)
		})
	}
}

// A run reads repocket's copy and its row. Before it sends the entry to the
// services, another process removes repocket through the services and the
// user deploys it again. The entry names the row the run read: the manager
// answers that it is gone, and the user's deploy stays. Without the
// generation, the run would remove the new deploy.
func TestSweepRowReadBeforeAnotherProcessRemovesItNeverRemovesARedeploy(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.deploy("repocket")
	var g string
	x := l.process()
	x.store = &hookStore{Store: l.st, afterRow: func() {
		if ran, err := l.process().sweep(context.Background(), sweepID); !ran || err != nil {
			t.Errorf("Y's sweep = %v, %v", ran, err)
		}
		g = l.deploy("repocket")
	}}
	if ran, err := x.sweep(context.Background(), sweepID); !ran || err != nil {
		t.Fatalf("X's sweep = %v, %v", ran, err)
	}
	if g == "" || !slices.Equal(l.slugs, []string{"repocket", "repocket"}) {
		t.Fatalf("manager %q; Y ran %v", l.slugs, g != "")
	}
	l.stays("repocket", g)
	settledAll(t, l)
}

// A run reads repocket's copy and its row, and the user deploys repocket
// again over that row before the run sends its entry, with no removal in
// between. The deploy gives the row a new generation, so the manager
// answers that the row the run read is gone, and the user's deploy stays.
// Undo starts right after that answer, so the run stops before its second
// list could take the new deploy's copy.
func TestSweepRedeployOverALiveRowNeverRemovesIt(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	g0 := l.deploy("repocket")
	var g string
	x := l.process()
	x.store = &hookStore{Store: l.st, afterRow: func() { g = l.deploy("repocket") }}
	l.onSlug = func(string) { l.phase = linuxvm.PhaseRemoving }
	_, err := x.sweep(context.Background(), sweepID)
	if g == "" || g == g0 || !slices.Equal(l.slugs, []string{"repocket"}) {
		t.Fatalf("the redeploy wrote generation %q over %q; manager %q", g, g0, l.slugs)
	}
	l.stays("repocket", g)
	if !errors.Is(err, errSweepInstallGone) {
		t.Fatalf("X's sweep: %v, want it stopped by Undo", err)
	}
}

// Two processes read repocket's copy and its row. One removes it through
// the services; the other then fails on it and writes the entry it read in
// its record after the first one's settle. The user deploys repocket again,
// and later sweeps take the entry on: it names the first row, so it settles,
// and the user's deploy stays.
func TestSweepEntryAnotherProcessWritesAfterTheSettleNeverRemovesARedeploy(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.deploy("repocket")
	x := l.process()
	x.store = &hookStore{Store: l.st, afterRow: func() {
		if ran, err := l.process().sweep(context.Background(), sweepID); !ran || err != nil {
			t.Errorf("Y's sweep = %v, %v", ran, err)
		}
		l.mu.Lock()
		l.slugErr = errors.New("still starting")
		l.mu.Unlock()
	}}
	if _, err := x.sweep(context.Background(), sweepID); err == nil {
		t.Fatal("no error")
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); len(rec.Owed) != 1 || l.row("repocket") {
		t.Fatalf("record %+v, row %v; want X's entry owed after Y's settle", rec, l.row("repocket"))
	}
	l.slugErr = nil
	g := l.deploy("repocket")
	sweepAll(t, l, l.process(), x)
	l.stays("repocket", g)
	settledAll(t, l)
}

// A run that stops because install.json no longer names its install closed
// records what it settled, never as done. When that record write fails, the
// record still owes the entry it settled. When install.json reads closed
// again for the same install, as after one read that failed, the user's
// later deploy stays, whichever process sweeps.
func TestSweepStoppedByTheGateNeverRemovesARedeploy(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.deploy("repocket")
	// 1. The manager and the removal by ID fail: the record owes repocket.
	l.slugErr, l.idErr = errors.New("still starting"), errors.New("device busy")
	fs := &failingSweepStore{Store: l.st}
	l.s.store = fs
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	// 2. A minute later the manager settles repocket, install.json reads not
	// closed before the removal by ID of Desktop's copy on another engine,
	// and the record write fails.
	l.slugErr, l.idErr = nil, nil
	l.copies = append(l.copies, oursThere)
	l.onSlug = func(string) { l.gateClosed = false }
	l.now = l.now.Add(sweepRetry + time.Second)
	fs.fail = 1
	if _, err := l.sweep(); !errors.Is(err, errSweepInstallGone) || fs.fail != 0 {
		t.Fatalf("sweep: %v, want the install gone; %d record writes still to fail", err, fs.fail)
	}
	if l.row("repocket") || !slices.Equal(l.copies, []allow.HostCopy{oursThere}) {
		t.Fatalf("row %v, left %+v", l.row("repocket"), l.copies)
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); len(rec.Owed) != 1 {
		t.Fatalf("record %+v, want the entry still owed", rec)
	}
	// 3. install.json reads closed again for the same install, and the user
	// deploys repocket again.
	l.gateClosed, l.onSlug = true, nil
	g := l.deploy("repocket")
	// 4. This process sweeps, and so does another one.
	calls := len(l.slugs)
	sweepAll(t, l, l.s, l.process())
	if len(l.slugs) == calls {
		t.Fatal("no process took the entry on")
	}
	l.stays("repocket", g)
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !rec.Done || len(rec.Owed) != 0 || len(l.copies) != 0 ||
		!slices.Equal(rec.Removed, []string{oursThere.Name, oursHere.Name}) {
		t.Fatalf("record %+v, left %+v", rec, l.copies)
	}
}

// An entry whose copy a run reads again stays owed when that run loses its
// record write, after this process settled and could not record an older
// entry of the slug. Later runs settle it, so the deployment row does not
// outlive its copy.
func TestSweepKeepsOwingAnEntryReadAgainAfterASettleItCouldNotRecord(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.deploy("repocket")
	fs := &failingSweepStore{Store: l.st}
	l.s.store = fs
	// 1. The manager and the removal by ID fail: the record owes repocket.
	l.slugErr, l.idErr = errors.New("still starting"), errors.New("device busy")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	// 2. A minute later the manager settles repocket, and the record write
	// fails.
	l.slugErr, l.idErr = nil, nil
	l.now = l.now.Add(sweepRetry + time.Second)
	fs.fail = 1
	if _, err := l.sweep(); err == nil || fs.fail != 0 {
		t.Fatalf("sweep: %v, %d record writes still to fail", err, fs.fail)
	}
	// 3. A copy of repocket is there again, and so is a row. The manager
	// fails, the copy goes by ID, and the record write fails.
	l.copies = []allow.HostCopy{oursHere}
	l.deploy("repocket")
	l.slugErr = errors.New("still starting")
	l.now = l.now.Add(sweepRetry + time.Second)
	fs.fail = 1
	if _, err := l.sweep(); err == nil || fs.fail != 0 {
		t.Fatalf("sweep: %v, %d record writes still to fail", err, fs.fail)
	}
	// 4. Three rounds with no failure, in this process and another one.
	l.slugErr = nil
	for range 3 {
		sweepAll(t, l, l.s, l.process())
	}
	if l.row("repocket") || len(l.copies) != 0 {
		t.Fatalf("row %v, left %+v", l.row("repocket"), l.copies)
	}
	settledAll(t, l)
}

// A copy of Desktop's that only the second list reads goes by ID in the
// same run. On the resolved engine, its slug's row then goes through the
// services, so the record is done and owes nothing: no later run is needed
// for it. A copy whose slug has no row goes by ID alone.
func TestSweepRemovesACopyOnlyTheSecondListRead(t *testing.T) {
	for _, withRow := range []bool{true, false} {
		t.Run(fmt.Sprintf("row %v", withRow), func(t *testing.T) {
			late := allow.HostCopy{Addr: oursHere.Addr, ID: "h1", Name: "cashpilot-honeygain", Slug: "honeygain", Ours: true}
			l := newSweepLab(t)
			l.copies = []allow.HostCopy{oursHere}
			l.deploy("repocket")
			if withRow {
				l.deploy("honeygain")
			}
			l.onList = func(n int) {
				if n == 2 {
					l.copies = append(l.copies, late)
				}
			}
			if ran, err := l.sweep(); !ran || err != nil {
				t.Fatalf("sweep = %v, %v", ran, err)
			}
			rec, _, _ := l.st.GetSecureVMSweep(sweepID)
			if !rec.Done || len(rec.Owed) != 0 || l.row("honeygain") || l.row("repocket") || len(l.copies) != 0 ||
				!slices.Equal(rec.Removed, []string{late.Name, oursHere.Name}) {
				t.Fatalf("record %+v, rows %v %v, left %+v", rec, l.row("honeygain"), l.row("repocket"), l.copies)
			}
			if withRow != l.marked("honeygain") {
				t.Fatalf("honeygain marked removed %v", l.marked("honeygain"))
			}
		})
	}
}

// waitUntil waits for cond, for up to 5 seconds.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// looping reports the sweep loop of sweepID running in s.
func looping(s *hostCopySweeper) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.looping[sweepID]
}

// The process the gate starts once per install, as the --daemon helper with
// no window, runs a sweep that failed again a minute later, and keeps on
// until the record is done and owes nothing. Its loop goes on, and ends once
// its install is no longer closed.
func TestSweepLoopRunsUntilTheRecordIsDone(t *testing.T) {
	t.Run("a failed sweep", func(t *testing.T) {
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.deploy("repocket")
		l.slugErr = errors.New("still starting")
		l.s.trigger(sweepID)
		l.s.trigger(sweepID)
		// ran waits until n runs, of two lists each, ended.
		ran := func(n int) {
			t.Helper()
			waitUntil(t, fmt.Sprintf("run %d", n), func() bool {
				l.mu.Lock()
				lists := l.lists
				l.mu.Unlock()
				l.s.mu.Lock()
				defer l.s.mu.Unlock()
				return lists == 2*n && !l.s.running[sweepID]
			})
		}
		ran(1)
		// A minute later the manager still fails; another minute later it
		// works.
		for _, err := range []error{errors.New("still starting"), nil} {
			l.mu.Lock()
			l.slugErr = err
			l.now = l.now.Add(sweepRetry + time.Second)
			l.mu.Unlock()
			select {
			case l.tick <- struct{}{}:
			case <-time.After(5 * time.Second):
				t.Fatal("the loop ended without another run")
			}
			if err != nil {
				ran(2)
			}
		}
		waitUntil(t, "the third run", func() bool {
			rec, _, _ := l.st.GetSecureVMSweep(sweepID)
			return rec.Done && idle(l.s)
		})
		settledAll(t, l)
		// One more minute reads the done record and lists nothing.
		l.next()
		l.mu.Lock()
		fourth := l.now
		l.mu.Unlock()
		waitUntil(t, "the fourth run", func() bool {
			l.s.mu.Lock()
			defer l.s.mu.Unlock()
			return l.s.lastTry[sweepID].Equal(fourth) && !l.s.running[sweepID]
		})
		if l.row("repocket") || l.lists != 6 || len(l.slugs) != 5 {
			t.Fatalf("row %v after %d lists and manager calls %q, want 3 runs", l.row("repocket"), l.lists, l.slugs)
		}
	})
	t.Run("a done record that owes an entry", func(t *testing.T) {
		l := newSweepLab(t)
		g := l.deploy("repocket")
		if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true,
			Owed: []store.SweepOwed{l.entryOn("repocket", oursHere.Addr, g)}}); err != nil {
			t.Fatal(err)
		}
		l.s.trigger(sweepID)
		waitUntil(t, "the entry settles", func() bool {
			rec, _, _ := l.st.GetSecureVMSweep(sweepID)
			return len(rec.Owed) == 0 && idle(l.s)
		})
		settledAll(t, l)
		if l.row("repocket") {
			t.Fatal("the row stayed")
		}
	})
	t.Run("the install is no longer closed", func(t *testing.T) {
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.deploy("repocket")
		l.slugErr = errors.New("still starting")
		l.onID = func(string) { l.gateClosed = false }
		l.s.trigger(sweepID)
		waitUntil(t, "the loop's end", func() bool { return !looping(l.s) })
		if l.lists != 2 {
			t.Fatalf("%d lists, want one run", l.lists)
		}
	})
}

// An entry from before the generation names no row. It goes to the services
// as the Remove button does: the row goes, whatever it is, and the entry
// settles once that removal succeeds.
func TestSweepEntryFromBeforeTheGenerationGoesAsTheButtonDoes(t *testing.T) {
	l := newSweepLab(t)
	l.deploy("repocket")
	if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true,
		Owed: []store.SweepOwed{l.entryOn("repocket", oursHere.Addr, "")}}); err != nil {
		t.Fatal(err)
	}
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("sweep = %v, %v", ran, err)
	}
	if l.row("repocket") || !l.marked("repocket") {
		t.Fatalf("row %v, marked %v", l.row("repocket"), l.marked("repocket"))
	}
	settledAll(t, l)
}

// idle reports no sweep of sweepID running in s.
func idle(s *hostCopySweeper) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.running[sweepID]
}

// next lets the loop run once more, a minute later, and fails when the loop
// ended.
func (l *sweepLab) next() {
	l.t.Helper()
	l.mu.Lock()
	l.now = l.now.Add(sweepRetry + time.Second)
	l.mu.Unlock()
	select {
	case l.tick <- struct{}{}:
	case <-time.After(5 * time.Second):
		l.t.Fatal("the loop ended without another run")
	}
}

// The loop of the process the gate starts once per install, the --daemon
// helper with no window, goes on for as long as install.json names this
// install closed. A record that is done when another process writes an
// entry into it and exits, or a read of install.json that fails, never ends
// it: its next run settles what is owed.
func TestSweepLoopStaysWhileTheInstallIsClosed(t *testing.T) {
	t.Run("an entry written after the record is done", func(t *testing.T) {
		l := newSweepLab(t)
		g := l.deploy("repocket")
		l.s.trigger(sweepID)
		waitUntil(t, "the first run", func() bool {
			rec, ok, _ := l.st.GetSecureVMSweep(sweepID)
			return ok && rec.Done && idle(l.s)
		})
		// The window's sweep read no record before this one. Its manager
		// call failed after its copy went by ID, it wrote the entry into
		// the done record, and the window closed.
		if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true,
			Owed: []store.SweepOwed{l.entryOn("repocket", oursHere.Addr, g)}}); err != nil {
			t.Fatal(err)
		}
		l.next()
		waitUntil(t, "the entry settles", func() bool {
			rec, _, _ := l.st.GetSecureVMSweep(sweepID)
			return len(rec.Owed) == 0 && idle(l.s)
		})
		settledAll(t, l)
		if l.row("repocket") {
			t.Fatal("the row of a copy that is gone stayed")
		}
		if !looping(l.s) {
			t.Fatal("the loop ended while the install is closed")
		}
	})
	t.Run("a read of install.json that fails", func(t *testing.T) {
		l := newSweepLab(t)
		l.copies = []allow.HostCopy{oursHere}
		l.deploy("repocket")
		l.onList = func(n int) {
			if n == 1 {
				l.gateUnread = true
			}
		}
		l.s.trigger(sweepID)
		waitUntil(t, "the first run", func() bool {
			l.mu.Lock()
			lists := l.lists
			l.mu.Unlock()
			return lists == 1 && idle(l.s)
		})
		if len(l.slugs) != 0 || len(l.ids) != 0 {
			t.Fatalf("removed %q and %q with install.json unread", l.slugs, l.ids)
		}
		l.mu.Lock()
		l.gateUnread, l.onList = false, nil
		l.mu.Unlock()
		l.next()
		waitUntil(t, "the next run", func() bool {
			rec, _, _ := l.st.GetSecureVMSweep(sweepID)
			return rec.Done && idle(l.s)
		})
		settledAll(t, l)
		if l.row("repocket") || len(l.copies) != 0 {
			t.Fatalf("row %v, left %+v", l.row("repocket"), l.copies)
		}
	})
}

// install.json read as over ends the loop: another install, no install.json,
// another user's, or this install in any phase but installing and ready, so
// once Undo starts. A read that failed, or a closed gate that names no
// install, stops the removals and keeps the loop. The watch starts the sweep
// of an install it reads as closed only.
func TestReadSweepGate(t *testing.T) {
	other := strings.Repeat("fedcba9876543210", 2)
	for _, c := range []struct {
		name string
		st   allow.GateState
		want sweepGate
		// watch is the install whose sweep the watch starts.
		watch string
	}{
		{"this install, installing", allow.GateState{Closed: true, Owned: true, InstallID: sweepID, Phase: "installing"}, sweepGateClosed, sweepID},
		{"this install, ready", allow.GateState{Closed: true, Owned: true, InstallID: sweepID, Phase: "ready"}, sweepGateClosed, sweepID},
		{"this install, removing", allow.GateState{Closed: true, Owned: true, InstallID: sweepID, Phase: "removing"}, sweepGateOver, ""},
		{"this install, an unknown phase", allow.GateState{Closed: true, Owned: true, InstallID: sweepID, Phase: "paused"}, sweepGateOver, ""},
		{"this install, no phase", allow.GateState{Closed: true, Owned: true, InstallID: sweepID}, sweepGateOver, ""},
		{"a read that failed", allow.GateState{Closed: true, Why: "install.json: permission denied"}, sweepGateUnread, ""},
		{"another install", allow.GateState{Closed: true, Owned: true, InstallID: other, Phase: "ready"}, sweepGateOver, other},
		{"not closed", allow.GateState{InstallID: sweepID, Phase: "removed", Why: "phase removed"}, sweepGateOver, ""},
		{"no install.json", allow.GateState{Why: "no install.json"}, sweepGateOver, ""},
		// A closed gate whose install.json names no owner_uid of this user
		// cannot be trusted: no removal runs, and the watch starts nothing.
		{"no owner_uid", allow.GateState{Closed: true, InstallID: sweepID, Phase: "ready", Why: "install.json names no owner_uid"}, sweepGateUnread, ""},
	} {
		if got := readSweepGate(c.st, sweepID); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
		if got := sweepInstall(c.st); got != c.watch {
			t.Errorf("%s: the watch starts install %q, want %q", c.name, got, c.watch)
		}
	}
}

// An entry owed on an engine no list reads any more, such as the default
// socket once DOCKER_HOST names a tcp engine, stays owed once its row is
// gone or replaced, since its copy may still run there. It is no failure,
// so the record is done, and nothing goes to the manager.
func TestSweepEntryOnAnUnreadEngineStaysOwedOnceItsRowIsGone(t *testing.T) {
	for _, c := range []struct {
		name  string
		after func(t *testing.T, l *sweepLab)
	}{
		{"removed", func(t *testing.T, l *sweepLab) {
			if err := l.m.Remove(context.Background(), "repocket", false, false); err != nil {
				t.Fatal(err)
			}
		}},
		{"deployed again", func(t *testing.T, l *sweepLab) {
			if err := l.st.DeleteDeployment("repocket"); err != nil {
				t.Fatal(err)
			}
			l.deploy("repocket")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newSweepLab(t)
			g := l.deploy("repocket")
			if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID,
				Owed: []store.SweepOwed{l.entryOn("repocket", oursHere.Addr, g)}}); err != nil {
				t.Fatal(err)
			}
			l.at = "tcp://198.51.100.7:2376"
			c.after(t, l)
			now := l.gen("repocket")
			if ran, err := l.sweep(); !ran || err != nil {
				t.Fatalf("sweep = %v, %v", ran, err)
			}
			if rec, _, _ := l.st.GetSecureVMSweep(sweepID); !rec.Done || !slices.Equal(rec.Owed, []store.SweepOwed{l.entryOn("repocket", oursHere.Addr, g)}) {
				t.Fatalf("record %+v", rec)
			}
			if len(l.slugs) != 0 {
				t.Fatalf("manager calls %q", l.slugs)
			}
			if l.gen("repocket") != now {
				t.Fatalf("row %q, want %q", l.gen("repocket"), now)
			}
		})
	}
}

// The copy of an entry owed on an engine no list reads goes once a list
// reads that engine, even when its row went while no list read it. The
// resolved engine is a tcp DOCKER_HOST; the user moves to the default
// socket during the first list and presses Remove on the card there. The
// entry stays owed, no removal goes to the manager, and the record can be
// done. Once the tcp engine is the resolved one again, the copy goes.
func TestSweepCopyOnAnUnreadEngineGoesOnceItIsReadAgain(t *testing.T) {
	tcp := "tcp://198.51.100.7:2376"
	there := allow.HostCopy{Addr: tcp, ID: "t1", Name: "cashpilot-repocket", Slug: "repocket", Ours: true}
	l := newSweepLab(t)
	l.at = tcp
	l.copies = []allow.HostCopy{there}
	g := l.deployID("repocket", there.ID)
	l.onList = func(n int) {
		if n == 1 {
			l.at = ""
		}
	}
	if _, err := l.sweep(); !errors.Is(err, errSweepEngineMoved) {
		t.Fatalf("run 1: %v, want the engine moved", err)
	}
	l.onList = nil
	if err := l.m.Remove(context.Background(), "repocket", false, false); err != nil {
		t.Fatal(err)
	}
	l.now = l.now.Add(sweepRetry + time.Second)
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("run 2 = %v, %v", ran, err)
	}
	rec, _, _ := l.st.GetSecureVMSweep(sweepID)
	if !rec.Done || !slices.Equal(rec.Owed, []store.SweepOwed{l.entryOn("repocket", tcp, g)}) || len(l.copies) != 1 {
		t.Fatalf("run 2: record %+v, left %+v", rec, l.copies)
	}
	if lines := sweepLines(rec); len(lines) != 0 {
		t.Fatalf("Changes %q with no removal", lines)
	}
	l.at = tcp
	l.now = l.now.Add(sweepRetry + time.Second)
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("run 3 = %v, %v", ran, err)
	}
	settledAll(t, l)
	rec, _, _ = l.st.GetSecureVMSweep(sweepID)
	if len(l.copies) != 0 || !slices.Equal(rec.Removed, []string{there.Name}) {
		t.Fatalf("run 3: record %+v, left %+v", rec, l.copies)
	}
}

// The same for an engine whose socket went away while it stopped, such as
// colima: no list reads it, and its row went as Refresh drops it. When that
// engine starts again, Docker starts Desktop's copy again, and the next run
// takes it by ID.
func TestSweepCopyOnAStoppedEngineGoesOnceItStartsAgain(t *testing.T) {
	colima := oursThere.Addr
	l := newSweepLab(t)
	g := l.deploy("repocket")
	if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID,
		Owed: []store.SweepOwed{l.entryOn("repocket", colima, g)}}); err != nil {
		t.Fatal(err)
	}
	if err := l.st.DeleteDeployment("repocket"); err != nil {
		t.Fatal(err)
	}
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("run 1 = %v, %v", ran, err)
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); len(rec.Owed) != 1 {
		t.Fatalf("run 1: record %+v", rec)
	}
	back := allow.HostCopy{Engine: colima, Addr: colima, ID: "k1", Name: "cashpilot-repocket", Slug: "repocket", Ours: true}
	l.copies, l.others = []allow.HostCopy{back}, []string{colima}
	l.now = l.now.Add(sweepRetry + time.Second)
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("run 2 = %v, %v", ran, err)
	}
	settledAll(t, l)
	if len(l.copies) != 0 || !slices.Equal(l.ids, []string{colima + " k1"}) || len(l.slugs) != 1 {
		t.Fatalf("run 2: ids %q, manager calls %q, left %+v", l.ids, l.slugs, l.copies)
	}
}

// A --daemon helper that sends no gated request, as after a reboot, after
// an update, or while nothing is down, still sweeps: its watch reads
// install.json at start and again after each wait, and starts the sweep of
// the install it names closed. A done record that owes an entry settles
// with no Docker request at all.
func TestSweepWatchStartsTheSweepWithNoGatedRequest(t *testing.T) {
	l := newSweepLab(t)
	g := l.deploy("repocket")
	if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true,
		Owed: []store.SweepOwed{l.entryOn("repocket", oursHere.Addr, g)}}); err != nil {
		t.Fatal(err)
	}
	l.gateClosed = false
	reads := make(chan struct{}, 8)
	l.s.install = func() string {
		l.mu.Lock()
		defer l.mu.Unlock()
		reads <- struct{}{}
		if l.gateClosed {
			return sweepID
		}
		return ""
	}
	wake := make(chan struct{})
	go l.s.watch(func() bool {
		select {
		case <-wake:
			return true
		case <-l.done:
			return false
		}
	})
	select {
	case <-reads:
	case <-time.After(5 * time.Second):
		t.Fatal("the watch never read install.json")
	}
	if looping(l.s) || l.lists != 0 {
		t.Fatalf("a sweep started with no closed gate: %d lists", l.lists)
	}
	l.mu.Lock()
	l.gateClosed = true
	l.mu.Unlock()
	select {
	case wake <- struct{}{}:
	case <-time.After(5 * time.Second):
		t.Fatal("the watch ended")
	}
	waitUntil(t, "the entry settles", func() bool {
		rec, _, _ := l.st.GetSecureVMSweep(sweepID)
		return len(rec.Owed) == 0 && idle(l.s)
	})
	settledAll(t, l)
	if l.row("repocket") {
		t.Fatal("the row stayed")
	}
}

// A process that stops after the manager took the copy, and before the row
// went and the record was written, leaves the row to the next process: the
// entry read with the first list is in the record before any removal. The
// next process finds no copy, replays the entry, and the manager's "no such
// container" clears the row.
func TestSweepRowOutlivesNoProcessThatStopsDuringTheRemoval(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.deploy("repocket")
	l.onSlug = func(string) {
		l.copies = nil
		goruntime.Goexit()
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_, _ = l.sweep()
	}()
	<-stopped
	l.onSlug = nil
	if !l.row("repocket") {
		t.Fatal("the row went with the process")
	}
	next := l.process()
	sweepAll(t, l, next, next)
	settledAll(t, l)
	if l.row("repocket") {
		t.Fatal("the row of a copy that is gone stayed")
	}
}

// owingFails is a store whose write of owed entries fails.
type owingFails struct{ *store.Store }

func (owingFails) OweSecureVMSweep(string, []store.SweepOwed) error {
	return errors.New("database is locked")
}

// A run that cannot write the entries it read into the record removes
// nothing: no copy goes before its row's entry is owed.
func TestSweepRemovesNothingBeforeItsEntriesAreOwed(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.deploy("repocket")
	l.s.store = owingFails{l.st}
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if len(l.slugs) != 0 || len(l.ids) != 0 || !l.row("repocket") || len(l.copies) != 1 {
		t.Fatalf("manager calls %q, ids %q, row %v, left %+v", l.slugs, l.ids, l.row("repocket"), l.copies)
	}
}

// Undo that ends with leftovers leaves the page's Undo to press again, and
// the second Undo writes phase removing under the same install_id: the gate
// reads closed again. A sweep whose record is not done, as one whose list
// failed before the first Undo, must not take the host copy the user
// deployed between the two Undo runs. The sweep acts only while the install
// is installing or ready, so nothing goes to the manager or by ID.
func TestSweepNeverActsOnceUndoStarted(t *testing.T) {
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.deploy("repocket")
	l.listErr = errors.New("Docker is not answering")
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	l.listErr = nil
	// The first Undo reaches removed and the user deploys on the host.
	l.gateClosed = false
	l.copies = nil
	g := l.deploy("repocket")
	l.copies = []allow.HostCopy{{Addr: oursHere.Addr, ID: "d1", Name: "cashpilot-repocket", Slug: "repocket", Ours: true}}
	// The second Undo runs.
	l.gateClosed, l.phase = true, linuxvm.PhaseRemoving
	l.now = l.now.Add(sweepRetry + time.Second)
	check := func() {
		t.Helper()
		l.stays("repocket", g)
		if len(l.slugs) != 0 || len(l.ids) != 0 || len(l.copies) != 1 {
			t.Fatalf("manager calls %q, ids %q, left %+v", l.slugs, l.ids, l.copies)
		}
	}
	_, _ = l.sweep()
	check()
	// The loop the watch or the status read starts ends at once too.
	l.now = l.now.Add(sweepRetry + time.Second)
	l.s.trigger(sweepID)
	waitUntil(t, "the loop ends", func() bool { return !looping(l.s) })
	check()
}

// An owed entry the manager answers superseded settles only once the
// second list of the same run read its engine and found no copy of
// Desktop's of its slug there. The record is done and owes repocket on a
// tcp engine, whose row the user removed while another engine was the
// resolved one; the copy still runs on tcp, and tcp is the resolved engine
// again. Right after the manager answers, the user moves to the default
// socket, before the second list. The entry stays owed, and once tcp is the
// resolved engine again the copy goes by ID and the entry settles.
func TestSweepSupersededEntrySettlesOnlyOnceAListReadItsEngineClean(t *testing.T) {
	tcp := "tcp://198.51.100.7:2376"
	there := allow.HostCopy{Addr: tcp, ID: "t1", Name: "cashpilot-repocket", Slug: "repocket", Ours: true}
	l := newSweepLab(t)
	l.at = tcp
	l.copies = []allow.HostCopy{there}
	g := l.deploy("repocket")
	if err := l.st.DeleteDeployment("repocket"); err != nil {
		t.Fatal(err)
	}
	if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true,
		Owed: []store.SweepOwed{l.entryOn("repocket", tcp, g)}}); err != nil {
		t.Fatal(err)
	}
	moved := false
	l.s.removeSlug = func(ctx context.Context, slug string, ref allow.EngineRef, gen string) error {
		err := l.removeSlug(ctx, slug, ref, gen)
		l.mu.Lock()
		if !moved {
			moved, l.at = true, ""
		}
		l.mu.Unlock()
		return err
	}
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("run 1 = %v, %v", ran, err)
	}
	rec, _, _ := l.st.GetSecureVMSweep(sweepID)
	if !slices.Equal(rec.Owed, []store.SweepOwed{l.entryOn("repocket", tcp, g)}) || len(l.copies) != 1 {
		t.Fatalf("run 1: record %+v, left %+v", rec, l.copies)
	}
	l.at = tcp
	l.now = l.now.Add(sweepRetry + time.Second)
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("run 2 = %v, %v", ran, err)
	}
	settledAll(t, l)
	rec, _, _ = l.st.GetSecureVMSweep(sweepID)
	if len(l.copies) != 0 || !slices.Equal(l.ids, []string{" t1"}) || !slices.Equal(rec.Removed, []string{there.Name}) {
		t.Fatalf("run 2: ids %q, record %+v, left %+v", l.ids, rec, l.copies)
	}
}

// A process that stops after a copy only the second list read went by ID,
// and before its row did, leaves the row to the next process: the copy's
// entry is in the record before the copy goes. The next process finds no
// copy, replays the entry, and the manager's "no such container" clears the
// row.
func TestSweepRowOutlivesNoProcessThatStopsAfterALateCopyWent(t *testing.T) {
	late := allow.HostCopy{Addr: oursHere.Addr, ID: "h1", Name: "cashpilot-honeygain", Slug: "honeygain", Ours: true}
	l := newSweepLab(t)
	l.deploy("honeygain")
	l.onList = func(n int) {
		if n == 2 {
			l.copies = append(l.copies, late)
		}
	}
	l.onID = func(string) { goruntime.Goexit() }
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_, _ = l.sweep()
	}()
	<-stopped
	l.onList, l.onID = nil, nil
	if !l.row("honeygain") || len(l.copies) != 0 {
		t.Fatalf("row %v, left %+v", l.row("honeygain"), l.copies)
	}
	next := l.process()
	sweepAll(t, l, next, next)
	settledAll(t, l)
	if l.row("honeygain") {
		t.Fatal("the row of a copy that is gone stayed")
	}
}

// owingFailsFor is a store whose write of owed entries fails when one of
// them is of slug.
type owingFailsFor struct {
	*store.Store
	slug string
}

func (o owingFailsFor) OweSecureVMSweep(installID string, owed []store.SweepOwed) error {
	if slices.ContainsFunc(owed, func(e store.SweepOwed) bool { return e.Slug == o.slug }) {
		return errors.New("database is locked")
	}
	return o.Store.OweSecureVMSweep(installID, owed)
}

// A copy only the second list read stays when its entry cannot be written
// into the record: no removal by ID and none through the services, its row
// stays, and the run fails, so the record is not done and the next run takes
// it on.
func TestSweepKeepsALateCopyWhoseEntryCannotBeOwed(t *testing.T) {
	late := allow.HostCopy{Addr: oursHere.Addr, ID: "h1", Name: "cashpilot-honeygain", Slug: "honeygain", Ours: true}
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	l.deploy("repocket")
	g := l.deploy("honeygain")
	l.onList = func(n int) {
		if n == 2 {
			l.copies = append(l.copies, late)
		}
	}
	l.s.store = owingFailsFor{l.st, "honeygain"}
	if _, err := l.sweep(); err == nil {
		t.Fatal("no error")
	}
	if !slices.Equal(l.copies, []allow.HostCopy{late}) || slices.Contains(l.slugs, "honeygain") || l.gen("honeygain") != g {
		t.Fatalf("left %+v, manager calls %q, row %q (was %q)", l.copies, l.slugs, l.gen("honeygain"), g)
	}
	if rec, _, _ := l.st.GetSecureVMSweep(sweepID); rec.Done {
		t.Fatalf("record %+v", rec)
	}
}

// The sweeper wireSecureVMSweep builds starts its watch: with no gated
// request and no status read, an install.json that names this install
// ready starts the sweep, which settles the entry the record owes. The
// watch reads the same file as the sweep's own checks.
func TestSecureVMSweepWiringStartsTheWatch(t *testing.T) {
	l := newSweepLab(t)
	g := l.deploy("repocket")
	if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true,
		Owed: []store.SweepOwed{l.entryOn("repocket", oursHere.Addr, g)}}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "install.json")
	body := fmt.Sprintf(`{"install_id":%q,"owner_uid":%d,"phase":"ready"}`, sweepID, os.Getuid())
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { runtime.SetSecureVMInstallSeen(nil) })
	a := &App{}
	a.startSecureVMSweep(l.s, path, func() bool { <-l.done; return false })
	if a.secureVMSweeper != l.s {
		t.Fatal("the sweeper is not the app's")
	}
	waitUntil(t, "the watch starts the sweep", func() bool {
		rec, _, _ := l.st.GetSecureVMSweep(sweepID)
		return len(rec.Owed) == 0 && idle(l.s)
	})
	settledAll(t, l)
	if l.row("repocket") {
		t.Fatal("the row stayed")
	}
}

// wireSecureVMSweep wires the sweep on Linux only: there the app's sweeper
// lists and removes through the runtime and the services, and reads the
// install.json it was given. On any other OS nothing is wired.
func TestWireSecureVMSweepOnLinuxOnly(t *testing.T) {
	l := newSweepLab(t)
	t.Cleanup(func() { runtime.SetSecureVMInstallSeen(nil) })
	// A file with no owner_uid reads closed and names no install, so the
	// gate reads unread and the watch starts no sweep.
	path := filepath.Join(t.TempDir(), "install.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, goOS := range []string{"darwin", "windows"} {
		a := &App{store: l.st, services: l.m}
		a.wireSecureVMSweepOn(ctx, goOS, path)
		if a.secureVMSweeper != nil {
			t.Fatalf("%s wired the sweep", goOS)
		}
	}
	a := &App{store: l.st, services: l.m}
	a.wireSecureVMSweepOn(ctx, "linux", path)
	s := a.secureVMSweeper
	if s == nil {
		t.Fatal("linux wired no sweep")
	}
	if s.store != l.st || s.list == nil || s.removeSlug == nil || s.removeID == nil || s.resolved == nil || s.canon == nil {
		t.Fatal("the sweeper is not wired to the store, the runtime and the services")
	}
	if got := s.gate(sweepID); got != sweepGateUnread {
		t.Fatalf("gate %d, want %d: the sweep does not read the install.json it was given", got, sweepGateUnread)
	}
	if got := s.install(); got != "" {
		t.Fatalf("install %q", got)
	}
}

// A record owes repocket's entry of an older row, on the default socket.
// The first list reads a tcp engine, and the second reads the socket, where
// a copy of the newer row runs. The older entry does not stand for the
// newer row: that copy gets an entry of its own before it goes, and the
// manager's "no such container" then clears the newer row, so no card is
// left for a container that is gone.
func TestSweepLateCopyOfANewerGenerationClearsItsRow(t *testing.T) {
	l := newSweepLab(t)
	g1 := l.deploy("repocket")
	if err := l.st.DeleteDeployment("repocket"); err != nil {
		t.Fatal(err)
	}
	g2 := l.deploy("repocket")
	if g1 == g2 {
		t.Fatalf("control: one generation %q", g1)
	}
	if err := l.st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: sweepID, Done: true,
		Owed: []store.SweepOwed{l.entryOn("repocket", oursHere.Addr, g1)}}); err != nil {
		t.Fatal(err)
	}
	l.copies = []allow.HostCopy{oursHere}
	l.at = "tcp://198.51.100.7:2376"
	l.onList = func(n int) {
		if n == 1 {
			l.at = ""
		}
	}
	if ran, err := l.sweep(); !ran || err != nil {
		t.Fatalf("sweep = %v, %v", ran, err)
	}
	if len(l.copies) != 0 {
		t.Fatalf("left %+v", l.copies)
	}
	if l.row("repocket") {
		t.Fatalf("the row of generation %s stayed with its copy gone", l.gen("repocket"))
	}
	settledAll(t, l)
}
