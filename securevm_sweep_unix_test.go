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

// The sweep follows an owed entry to a new socket file of its engine on a
// real unix socket, through the production list, removals and pin: the ref
// ListHostCopies names is the one the manager's pin checks (runtime.OnEngine
// with the socket file and the ID on /info). Repocket is owed on engine-a's
// socket file. The engine starts again with a new socket file at its path.
// With the same ID, the retry goes to the new socket file, the engine's "no
// such container" there clears the row, and the entry settles. With another
// ID there, nothing but the list reaches that engine, and the entry and the
// row stay.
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
			run, err := s.removeOurs(ctx, nil, nil, []store.SweepOwed{owed})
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
// an error and the services' removal fails: the list fails, and nothing is
// owed or removed. In the second /info works and the removal fails again:
// the copy goes by ID, and the entry stays owed with the engine's ID. The
// third run settles it: the engine's "no such container" clears the row.
func TestSweepOwesNoEntryFromAListWhoseInfoFailed(t *testing.T) {
	sock := sweepSocketEnv(t)
	d := sweepSocketEngine(t, sock, "engine-a")
	id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", State: "running",
		Labels: map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: "repocket"}})
	st, m := sweepSocketStore(t)
	if err := st.RecordDeployment(store.Deployment{Slug: "repocket", Name: "cashpilot-repocket", ContainerID: id, Status: "running", Runtime: "existing-docker"}); err != nil {
		t.Fatal(err)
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
	var carried []store.SweepOwed
	for n, info := range []int{http.StatusInternalServerError, 0, 0} {
		d.FailInfoWith(info)
		failRemove = n < 2
		run, err := s.removeOurs(ctx, nil, nil, carried)
		carried = run.owed
		for _, o := range run.owed {
			if o.Daemon != "engine-a" {
				t.Fatalf("run %d owes %+v, with no ID of the engine", n+1, o)
			}
		}
		if n < 2 && err == nil {
			t.Fatalf("run %d: no error", n+1)
		}
		if n == 2 && err != nil {
			t.Fatalf("run %d: %v", n+1, err)
		}
	}
	_, row, err := st.GetDeployment("repocket")
	if err != nil {
		t.Fatal(err)
	}
	if len(carried) != 0 || row {
		t.Fatalf("owed %+v, row %v; want the entry settled and the row gone", carried, row)
	}
	if _, ok := d.Container("cashpilot-repocket"); ok {
		t.Fatal("the copy stayed")
	}
}
