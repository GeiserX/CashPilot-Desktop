//go:build !windows

package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/dockerhost"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// sweepSocketEnv is a folder in /tmp, after symlinks, whose docker.sock is
// the resolved engine (DOCKER_HOST), with no other engine the list reads. It
// returns that socket's path.
func sweepSocketEnv(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	// The list names a socket by its path after symlinks, and /tmp is one on
	// macOS.
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "docker.sock")
	for key, value := range map[string]string{"HOME": dir, "DOCKER_HOST": "unix://" + sock, "DOCKER_CONTEXT": "", "DOCKER_CONFIG": "",
		"XDG_RUNTIME_DIR": "", "COLIMA_HOME": "", "DOCKER_TLS_VERIFY": "", "DOCKER_CERT_PATH": "", "DOCKER_API_VERSION": ""} {
		t.Setenv(key, value)
	}
	savedDefault, savedPodman := dockerhost.DefaultSocket, dockerhost.PodmanSocket
	dockerhost.DefaultSocket, dockerhost.PodmanSocket = filepath.Join(dir, "no-default.sock"), filepath.Join(dir, "no-podman.sock")
	t.Cleanup(func() { dockerhost.DefaultSocket, dockerhost.PodmanSocket = savedDefault, savedPodman })
	return sock
}

// sweepSocketEngine binds a new fake engine at sock that gives id on /info.
func sweepSocketEngine(t *testing.T, sock, id string) *harness.Docker {
	t.Helper()
	d, err := harness.NewDockerUnix(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.SetListAll(true)
	d.SetEngineID(id, false)
	return d
}

// sweepSocketStore is a real store and the real services manager over the
// engine Desktop resolves.
func sweepSocketStore(t *testing.T) (*store.Store, *services.Manager) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cat, err := catalog.LoadEmbedded(serviceFiles)
	if err != nil {
		t.Fatal(err)
	}
	return st, services.NewManager(runtime.NewDockerProvider(), cat, st)
}

// The sweep follows an owed entry to a new socket file of its engine on a
// real unix socket, through the production list, removals and sessions: the
// ref ListHostCopies names is the one the manager's session is pinned to
// (runtime.OpenEngine, with the socket file and the ID on /info). Repocket
// is owed on engine-a's socket file. The engine starts again with a new
// socket file at its path. With the same ID, the retry goes to the new
// socket file, the engine's "no such container" there clears the row, and
// the entry settles. With another ID there, nothing but the list reaches
// that engine, and the entry and the row stay.
func TestSweepOwedSlugFollowsItsEngineToANewSocketFileOnASocket(t *testing.T) {
	for _, c := range []struct {
		name    string
		restart string
		settles bool
	}{
		{"the same engine", "engine-a", true},
		{"another engine", "engine-b", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			sock := sweepSocketEnv(t)
			start := func(id string) *harness.Docker {
				t.Helper()
				return sweepSocketEngine(t, sock, id)
			}
			a := start("engine-a")
			st, m := sweepSocketStore(t)
			if err := st.RecordDeployment(store.Deployment{Slug: "repocket", Name: "cashpilot-repocket", ContainerID: "gone1", Status: "running", Runtime: "existing-docker"}); err != nil {
				t.Fatal(err)
			}
			dep, ok, err := st.GetDeployment("repocket")
			if err != nil || !ok {
				t.Fatalf("row %v, %v", ok, err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			scan, err := runtime.ListHostCopies(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(scan.Read) != 1 || scan.Read[0].Daemon != "engine-a" || scan.Read[0].Socket == (allow.SocketID{}) {
				t.Fatalf("read %+v", scan.Read)
			}
			ref := scan.Read[0]
			owed := store.SweepOwed{Slug: "repocket", Addr: ref.Addr, Socket: ref.Socket, Daemon: ref.Daemon, Gen: dep.Generation}
			// A second name holds engine-a's socket file, so the new one at the
			// path is another socket file whatever the file system does.
			if err := os.Link(sock, sock+".first"); err != nil {
				t.Fatal(err)
			}
			a.Close()
			if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			b := start(c.restart)
			s := newHostCopySweeper(runtime.ListHostCopies, m.RemoveOnEngine, runtime.RemoveHostCopy, st)
			s.resolved = runtime.ResolvedEngine
			s.canon = runtime.CanonicalEngine
			run, err := s.removeOurs(ctx, nil, nil, []store.SweepOwed{owed}, nil)
			marks, merr := st.RemovedSlugs()
			if merr != nil {
				t.Fatal(merr)
			}
			_, row, gerr := st.GetDeployment("repocket")
			if gerr != nil {
				t.Fatal(gerr)
			}
			if c.settles {
				if err != nil || !slices.Equal(run.settled, []store.SweepOwed{owed}) || len(run.owed) != 0 || row || !marks["repocket"] {
					t.Fatalf("err %v, settled %+v, owed %+v, row %v, marked %v", err, run.settled, run.owed, row, marks["repocket"])
				}
				if !slices.Contains(b.Calls(), "GET /containers/gone1/json") {
					t.Fatalf("the engine that started again was asked %q, want the inspect of the row's container", b.Calls())
				}
				return
			}
			if !errors.Is(err, errSweepEngineMoved) || len(run.settled) != 0 || !slices.Equal(run.owed, []store.SweepOwed{owed}) || !row || marks["repocket"] {
				t.Fatalf("err %v, settled %+v, owed %+v, row %v, marked %v", err, run.settled, run.owed, row, marks["repocket"])
			}
			for _, call := range b.Calls() {
				if call != "HEAD /_ping" && call != "GET /containers/json" && call != "GET /info" && !strings.HasPrefix(call, "GET /version") {
					t.Fatalf("another engine at the path was asked %q", b.Calls())
				}
			}
		})
	}
}

// An entry is never owed on an engine whose /info read failed: Docker gives
// its ID on the next read, and an entry with no ID would never be the same
// engine again (allow.EngineRef.Same). Repocket's copy of Desktop's runs on
// the resolved engine, which gives engine-a. In the first run /info answers
// an error and the services' removal fails: the list fails, the container
// stays, and nothing is owed or removed. In the second /info works and the
// removal fails again: the copy goes by its ID on engine-a, the row stays,
// and the run owes exactly the row's entry on engine-a, with the engine's
// ID. The third run settles it: the engine's "no such container" clears the
// row.
func TestSweepOwesNoEntryFromAListWhoseInfoFailed(t *testing.T) {
	sock := sweepSocketEnv(t)
	d := sweepSocketEngine(t, sock, "engine-a")
	id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", State: "running",
		Labels: map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: "repocket"}})
	st, m := sweepSocketStore(t)
	if err := st.RecordDeployment(store.Deployment{Slug: "repocket", Name: "cashpilot-repocket", ContainerID: id, Status: "running", Runtime: "existing-docker"}); err != nil {
		t.Fatal(err)
	}
	dep, ok, err := st.GetDeployment("repocket")
	if err != nil || !ok {
		t.Fatalf("row %v, %v", ok, err)
	}
	var failRemove bool
	removeSlug := func(ctx context.Context, slug string, ref allow.EngineRef, gen string) error {
		if failRemove {
			return errors.New("still starting")
		}
		return m.RemoveOnEngine(ctx, slug, ref, gen)
	}
	s := newHostCopySweeper(runtime.ListHostCopies, removeSlug, runtime.RemoveHostCopy, st)
	s.resolved = runtime.ResolvedEngine
	s.canon = runtime.CanonicalEngine
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	row := func() bool {
		t.Helper()
		_, ok, err := st.GetDeployment("repocket")
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	var carried []store.SweepOwed
	for n, info := range []int{http.StatusInternalServerError, 0, 0} {
		d.FailInfoWith(info)
		d.ResetCalls()
		failRemove = n < 2
		run, err := s.removeOurs(ctx, nil, nil, carried, nil)
		carried = run.owed
		for _, o := range run.owed {
			if o.Daemon != "engine-a" {
				t.Fatalf("run %d owes %+v, with no ID of the engine", n+1, o)
			}
		}
		switch n {
		case 0:
			if err == nil {
				t.Fatal("run 1: no error")
			}
			if _, ok := d.Container(id); !ok || len(run.owed) != 0 || len(run.removed) != 0 {
				t.Fatalf("run 1: container there %v, owed %+v, removed %q", ok, run.owed, run.removed)
			}
		case 1:
			if err == nil {
				t.Fatal("run 2: no error")
			}
			if _, ok := d.Container(id); ok {
				t.Fatal("run 2: the copy is still on engine-a")
			}
			if !slices.Contains(d.Calls(), "DELETE /containers/"+id) {
				t.Fatalf("run 2: engine-a was not asked to remove the copy by its ID: %q", d.Calls())
			}
			if !row() {
				t.Fatal("run 2: the row went")
			}
			want := store.SweepOwed{Slug: "repocket", Addr: "unix://" + sock, Daemon: "engine-a", Gen: dep.Generation}
			if len(carried) != 1 || carried[0].Socket == (allow.SocketID{}) {
				t.Fatalf("run 2 owes %+v, want the row's entry on engine-a", carried)
			}
			want.Socket = carried[0].Socket
			if carried[0] != want {
				t.Fatalf("run 2 owes %+v, want %+v", carried[0], want)
			}
		case 2:
			if err != nil {
				t.Fatalf("run 3: %v", err)
			}
		}
	}
	if len(carried) != 0 || row() {
		t.Fatalf("owed %+v, row %v; want the entry settled and the row gone", carried, row())
	}
}

// The row's container is on another engine: Desktop deployed repocket on
// engine B, and engine A, the one this process resolves, holds an older
// copy of Desktop's under another ID. The manager removes by the row's ID,
// and its "no such container" on A would clear the row of the copy that
// still runs on B. So the sweep owes no entry on A: A's copy goes by its
// ID, the row and its generation stay, nothing settles, and the record
// names the copy only once its removal went.
func TestSweepRowContainerOnAnotherEngine(t *testing.T) {
	sock := sweepSocketEnv(t)
	a := sweepSocketEngine(t, sock, "engine-a")
	id := a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", State: "running",
		Labels: map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: "repocket"}})
	st, m := sweepSocketStore(t)
	onB := strings.Repeat("b0", 32)
	if err := st.RecordDeployment(store.Deployment{Slug: "repocket", Name: "cashpilot-repocket", ContainerID: onB, Status: "running", Runtime: "existing-docker"}); err != nil {
		t.Fatal(err)
	}
	dep, _, err := st.GetDeployment("repocket")
	if err != nil {
		t.Fatal(err)
	}
	s := newHostCopySweeper(runtime.ListHostCopies, m.RemoveOnEngine, runtime.RemoveHostCopy, st)
	s.resolved = runtime.ResolvedEngine
	s.canon = runtime.CanonicalEngine
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run, err := s.removeOurs(ctx, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Container(id); ok {
		t.Fatal("A's copy is still there")
	}
	if !slices.Contains(a.Calls(), "DELETE /containers/"+id) || slices.Contains(a.Calls(), "GET /containers/"+onB+"/json") {
		t.Fatalf("A was asked %q, want A's copy removed by its ID and no inspect of the row's", a.Calls())
	}
	after, ok, err := st.GetDeployment("repocket")
	if err != nil || !ok || after.Generation != dep.Generation {
		t.Fatalf("row %+v, %v, %v; want it kept", after, ok, err)
	}
	marks, err := st.RemovedSlugs()
	if err != nil || marks["repocket"] {
		t.Fatalf("marked removed %v, %v", marks["repocket"], err)
	}
	if len(run.settled) != 0 || len(run.owed) != 0 || !slices.Equal(run.removed, []string{"cashpilot-repocket"}) {
		t.Fatalf("settled %+v, owed %+v, removed %q", run.settled, run.owed, run.removed)
	}
}

// An owed entry the first try could not settle goes, after the second list,
// to the manager with the ref that list read: the engine's new socket file,
// not the one the entry names. Repocket is owed on engine-a's socket file.
// After the run's first list the engine stops, so the first try fails. It
// starts again, with the same ID and a new socket file at its path, before
// the second list. The retry hands the production manager that list's ref,
// and the original generation settles.
func TestSweepOwedSlugRetriesWithTheSocketFileTheSecondListRead(t *testing.T) {
	sock := sweepSocketEnv(t)
	a := sweepSocketEngine(t, sock, "engine-a")
	st, m := sweepSocketStore(t)
	if err := st.RecordDeployment(store.Deployment{Slug: "repocket", Name: "cashpilot-repocket", ContainerID: "gone1", Status: "running", Runtime: "existing-docker"}); err != nil {
		t.Fatal(err)
	}
	dep, ok, err := st.GetDeployment("repocket")
	if err != nil || !ok {
		t.Fatalf("row %v, %v", ok, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	scan, err := runtime.ListHostCopies(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Read) != 1 || scan.Read[0].Daemon != "engine-a" || scan.Read[0].Socket == (allow.SocketID{}) {
		t.Fatalf("read %+v", scan.Read)
	}
	ref := scan.Read[0]
	owed := store.SweepOwed{Slug: "repocket", Addr: ref.Addr, Socket: ref.Socket, Daemon: ref.Daemon, Gen: dep.Generation}
	// A second name holds engine-a's socket file, so the new one at the path
	// is another socket file whatever the file system does.
	if err := os.Link(sock, sock+".first"); err != nil {
		t.Fatal(err)
	}
	var b *harness.Docker
	var second allow.Scan
	lists := 0
	list := func(ctx context.Context) (allow.Scan, error) {
		lists++
		if lists == 2 {
			b = sweepSocketEngine(t, sock, "engine-a")
		}
		got, err := runtime.ListHostCopies(ctx)
		switch lists {
		case 1:
			a.Close()
			if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Error(err)
			}
		case 2:
			second = got
		}
		return got, err
	}
	// refs are the refs the sweep handed the production manager, in order.
	var refs []allow.EngineRef
	remove := func(ctx context.Context, slug string, ref allow.EngineRef, gen string) error {
		refs = append(refs, ref)
		return m.RemoveOnEngine(ctx, slug, ref, gen)
	}
	s := newHostCopySweeper(list, remove, runtime.RemoveHostCopy, st)
	s.resolved = runtime.ResolvedEngine
	s.canon = runtime.CanonicalEngine
	run, err := s.removeOurs(ctx, nil, nil, []store.SweepOwed{owed}, nil)
	if lists != 2 || len(second.Read) != 1 {
		t.Fatalf("control: %d lists, the second read %+v", lists, second.Read)
	}
	fresh := second.Read[0]
	if fresh.Daemon != "engine-a" || fresh.Socket == owed.Socket || fresh.Socket == (allow.SocketID{}) {
		t.Fatalf("control: the second list read %+v, want engine-a on a new socket file", fresh)
	}
	// Only the ref the second list read: the owed one names a socket file
	// that is gone by then, so the manager is never asked with it.
	if !slices.Equal(refs, []allow.EngineRef{fresh}) {
		t.Fatalf("the manager was handed %+v, want only %+v", refs, fresh)
	}
	marks, merr := st.RemovedSlugs()
	if merr != nil {
		t.Fatal(merr)
	}
	_, row, gerr := st.GetDeployment("repocket")
	if gerr != nil {
		t.Fatal(gerr)
	}
	if err != nil || !slices.Equal(run.settled, []store.SweepOwed{owed}) || len(run.owed) != 0 || row || !marks["repocket"] {
		t.Fatalf("err %v, settled %+v, owed %+v, row %v, marked %v", err, run.settled, run.owed, row, marks["repocket"])
	}
	if !slices.Contains(b.Calls(), "GET /containers/gone1/json") {
		t.Fatalf("the engine that started again was asked %q, want the inspect of the row's container", b.Calls())
	}
}
