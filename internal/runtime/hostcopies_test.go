//go:build !windows

package runtime

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/dockerhost"
	"github.com/GeiserX/CashPilot-Desktop/internal/enginesession"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// hostCopyEnv is dockerHostEnv with Podman's system socket in the temp home
// too, so no test reads an engine on this computer. HOME is the temp home
// after symlinks.
func hostCopyEnv(t *testing.T) string {
	t.Helper()
	home := dockerHostEnv(t)
	// The list names a socket by its path after symlinks, and /tmp is one
	// on macOS.
	if real, err := filepath.EvalSymlinks(home); err == nil && real != home {
		home = real
		t.Setenv("HOME", home)
	}
	saved := dockerhost.PodmanSocket
	dockerhost.PodmanSocket = filepath.Join(home, "podman-system.sock")
	t.Cleanup(func() { dockerhost.PodmanSocket = saved })
	return home
}

// unixDocker serves a fake daemon on path, listing every container as real
// Docker does.
func unixDocker(t *testing.T, path string) *harness.Docker {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := harness.NewDockerUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.SetListAll(true)
	return d
}

func listHostCopies(t *testing.T) (allow.Scan, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return ListHostCopies(ctx)
}

// copyKeys are the copies as "engine name slug state ours".
func copyKeys(scan allow.Scan) []string {
	var out []string
	for _, c := range scan.Copies {
		ours := "other"
		if c.Ours {
			ours = "ours"
		}
		out = append(out, strings.Join([]string{c.Engine, c.Name, c.Slug, c.State, ours}, " "))
	}
	slices.Sort(out)
	return out
}

// readAddrs are the addresses of the engines scan read.
func readAddrs(scan allow.Scan) []string {
	var out []string
	for _, r := range scan.Read {
		out = append(out, r.Addr)
	}
	return out
}

func listCalls(d *harness.Docker) int {
	n := 0
	for _, c := range d.Calls() {
		if c == "GET /containers/json" {
			n++
		}
	}
	return n
}

var desktopLabels = map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "repocket"}

// Every engine Desktop can open is read, in every state: the resolved one
// (here DOCKER_HOST over tcp), the default socket, colima's, and both of
// Podman's. A copy counts by its label, its name or its image, and only
// Desktop's own copies are Ours.
func TestHostCopiesListEveryEngine(t *testing.T) {
	home := hostCopyEnv(t)
	resolved := harness.NewDocker()
	t.Cleanup(resolved.Close)
	resolved.SetListAll(true)
	t.Setenv("DOCKER_HOST", resolved.Host())
	dockerhost.DefaultSocket = filepath.Join(home, "default.sock")
	def := unixDocker(t, dockerhost.DefaultSocket)
	colimaSock := filepath.Join(home, ".colima", "default", "docker.sock")
	colima := unixDocker(t, colimaSock)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "xdg"))
	podmanUserSock := filepath.Join(home, "xdg", "podman", "podman.sock")
	podmanUser := unixDocker(t, podmanUserSock)
	podmanSystem := unixDocker(t, dockerhost.PodmanSocket)
	// Docker Desktop's socket on Linux: an engine with no containers.
	emptySock := filepath.Join(home, ".docker", "desktop", "docker.sock")
	unixDocker(t, emptySock)

	resolved.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
	resolved.Seed(harness.Container{Name: "cashpilot-honeygain", Image: "honeygain/honeygain:0.8", Labels: map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "honeygain"}})
	def.Seed(harness.Container{Name: "repocket-from-compose", Image: "busybox:1", Labels: map[string]string{LabelManaged: "true", LabelService: "repocket", "cashpilot.deployed-by": "compose"}, State: "exited"})
	def.Seed(harness.Container{Name: "web", Image: "nginx:1"})
	colima.Seed(harness.Container{Name: "cashpilot-proxylite-2", Image: "busybox:1", State: "exited"})
	colima.Seed(harness.Container{Name: "mine", Image: "packetstream/psclient:latest", State: "running"})
	// Traffmonetizer's terms keep it out of the VM, so its copy is no host copy.
	colima.Seed(harness.Container{Name: "tm", Image: "traffmonetizer/cli_v2:arm64v8", State: "running"})
	podmanUser.Seed(harness.Container{Name: "pop", Image: "docker.io/proxyrack/pop:latest"})
	podmanSystem.Seed(harness.Container{Name: "earn", Image: "docker.io/earnfm/earnfm-client@sha256:" + strings.Repeat("ab", 32), State: "paused"})

	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		" cashpilot-repocket repocket running ours",
		"unix://" + colimaSock + " cashpilot-proxylite-2 proxylite exited other",
		"unix://" + colimaSock + " mine packetstream running other",
		"unix://" + dockerhost.DefaultSocket + " repocket-from-compose repocket exited other",
		"unix://" + dockerhost.PodmanSocket + " earn earnfm paused other",
		"unix://" + podmanUserSock + " pop proxyrack created other",
	}
	slices.Sort(want)
	if got := copyKeys(scan); !slices.Equal(got, want) {
		t.Fatalf("copies\n got %q\nwant %q", got, want)
	}
	if len(scan.Skipped) != 0 {
		t.Fatalf("skipped %q", scan.Skipped)
	}
	// Read names every engine the list read, the empty ones too.
	wantRead := []string{resolved.Host(), "unix://" + dockerhost.DefaultSocket, "unix://" + colimaSock, "unix://" + podmanUserSock,
		"unix://" + dockerhost.PodmanSocket, "unix://" + emptySock}
	slices.Sort(wantRead)
	if got := slices.Sorted(slices.Values(readAddrs(scan))); !slices.Equal(got, wantRead) {
		t.Fatalf("read\n got %q\nwant %q", got, wantRead)
	}
	// Each socket the list read is named by its file, and tcp by none.
	for _, r := range scan.Read {
		if strings.HasPrefix(r.Addr, "unix://") == (r.Socket == allow.SocketID{}) {
			t.Fatalf("read %+v", r)
		}
	}
	for _, d := range []*harness.Docker{resolved, def, colima, podmanUser, podmanSystem} {
		if n := listCalls(d); n != 1 {
			t.Fatalf("%s was listed %d times", d.Host(), n)
		}
		for _, c := range d.CallsWithQuery() {
			if strings.HasPrefix(c, "GET /containers/json") && (!strings.Contains(c, "all=1") || strings.Contains(c, "filters")) {
				t.Fatalf("%s: the list was %s, want every container", d.Host(), c)
			}
		}
	}
}

// With no DOCKER_HOST and no default socket, Desktop resolves colima's
// socket. It is read once, and its copies belong to the resolved engine.
func TestHostCopiesResolvedSocketListedOnce(t *testing.T) {
	home := hostCopyEnv(t)
	colima := unixDocker(t, filepath.Join(home, ".colima", "default", "docker.sock"))
	colima.Seed(harness.Container{Name: "cashpilot-proxylite", Image: "proxylite/proxyservice:1", Labels: map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime}})
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	if got := copyKeys(scan); !slices.Equal(got, []string{" cashpilot-proxylite proxylite created ours"}) {
		t.Fatalf("copies %q", got)
	}
	if n := listCalls(colima); n != 1 {
		t.Fatalf("listed %d times", n)
	}
}

// A socket reached through a symlink is the same engine and is read once.
func TestHostCopiesDedupesSymlink(t *testing.T) {
	home := hostCopyEnv(t)
	real := filepath.Join(home, ".colima", "default", "docker.sock")
	colima := unixDocker(t, real)
	link := filepath.Join(home, ".docker", "run", "docker.sock")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	colima.Seed(harness.Container{Name: "cashpilot-packetstream", Image: "packetstream/psclient:latest"})
	// Desktop resolves the link, and colima's own path is a candidate too.
	t.Setenv("DOCKER_HOST", "unix://"+link)
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Copies) != 1 || listCalls(colima) != 1 {
		t.Fatalf("copies %q after %d lists", copyKeys(scan), listCalls(colima))
	}
}

// A socket this account may not open is named and skipped, and so is a
// socket in a folder it may not enter. An ssh context is skipped the same
// way. The list still succeeds.
func TestHostCopiesSkipDeniedSocket(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens every socket")
	}
	home := hostCopyEnv(t)
	writeContext(t, home, "far", "ssh://someone@far.example", true)
	sock := filepath.Join(home, ".docker", "run", "docker.sock")
	unixDocker(t, sock)
	if err := os.Chmod(sock, 0); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "xdg"))
	inner := filepath.Join(home, "xdg", "podman", "podman.sock")
	unixDocker(t, inner)
	if err := os.Chmod(filepath.Dir(inner), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(inner), 0o755) })
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ssh://someone@far.example", sock, inner}
	if !slices.Equal(scan.Skipped, want) {
		t.Fatalf("skipped %q, want %q", scan.Skipped, want)
	}
	if len(scan.Read) != 0 {
		t.Fatalf("read %+v", scan.Read)
	}
}

// A list that fails, and a socket nobody listens on, fail the call and name
// the engine: a copy there cannot be ruled out, and so does a path that
// cannot be read. A file that is not a socket is no engine and is passed
// over, and so is a file where a folder of the path should be.
func TestHostCopiesUnreadableFailsClosed(t *testing.T) {
	t.Run("list fails", func(t *testing.T) {
		home := hostCopyEnv(t)
		sock := filepath.Join(home, ".colima", "default", "docker.sock")
		unixDocker(t, sock).FailList(true)
		t.Setenv("DOCKER_HOST", "unix://"+sock)
		if _, err := listHostCopies(t); err == nil || !strings.Contains(err.Error(), sock) {
			t.Fatalf("error %v, want one that names %s", err, sock)
		}
	})
	t.Run("nobody listens", func(t *testing.T) {
		home := hostCopyEnv(t)
		sock := filepath.Join(home, ".docker", "desktop", "docker.sock")
		if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
			t.Fatal(err)
		}
		l, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		l.(*net.UnixListener).SetUnlinkOnClose(false)
		l.Close()
		resolved := harness.NewDocker()
		t.Cleanup(resolved.Close)
		t.Setenv("DOCKER_HOST", resolved.Host())
		if _, err := listHostCopies(t); err == nil || !strings.Contains(err.Error(), sock) {
			t.Fatalf("error %v, want one that names %s", err, sock)
		}
	})
	t.Run("a symlink loop", func(t *testing.T) {
		home := hostCopyEnv(t)
		sock := filepath.Join(home, ".docker", "run", "docker.sock")
		if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(sock, sock); err != nil {
			t.Fatal(err)
		}
		resolved := harness.NewDocker()
		t.Cleanup(resolved.Close)
		t.Setenv("DOCKER_HOST", resolved.Host())
		if _, err := listHostCopies(t); err == nil || !strings.Contains(err.Error(), sock) {
			t.Fatalf("error %v, want one that names %s", err, sock)
		}
	})
	t.Run("not a socket", func(t *testing.T) {
		home := hostCopyEnv(t)
		file := filepath.Join(home, ".docker", "run", "docker.sock")
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		// A file where colima's folder should be.
		if err := os.WriteFile(filepath.Join(home, ".colima"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		resolved := harness.NewDocker()
		t.Cleanup(resolved.Close)
		t.Setenv("DOCKER_HOST", resolved.Host())
		if _, err := listHostCopies(t); err != nil {
			t.Fatal(err)
		}
	})
}

// RemoveHostCopy removes by ID on the engine named, forced and without
// volumes, and a copy already gone counts as removed.
func TestRemoveHostCopy(t *testing.T) {
	home := hostCopyEnv(t)
	resolved := harness.NewDocker()
	t.Cleanup(resolved.Close)
	resolved.SetListAll(true)
	resolved.SetEngineID("engine-tcp", false)
	t.Setenv("DOCKER_HOST", resolved.Host())
	colima := unixDocker(t, filepath.Join(home, ".colima", "default", "docker.sock"))
	here := resolved.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
	there := colima.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	// Both engines number their containers the same way.
	copyOf := func(engine, id string) allow.HostCopy {
		t.Helper()
		for _, c := range scan.Copies {
			if c.Engine == engine && c.ID == id {
				return c
			}
		}
		t.Fatalf("the list missed %s: %+v", id, scan.Copies)
		return allow.HostCopy{}
	}
	if c := copyOf(colima.Host(), there); c.Socket == (allow.SocketID{}) {
		t.Fatalf("the copy on colima reads %+v", c)
	}
	if err := RemoveHostCopy(ctx, copyOf(colima.Host(), there)); err != nil {
		t.Fatal(err)
	}
	if _, ok := colima.Container(there); ok {
		t.Fatal("the copy on colima is still there")
	}
	if _, ok := resolved.Container(here); !ok {
		t.Fatal("the resolved engine's copy went too")
	}
	if c := copyOf("", here); c.Addr != resolved.Host() {
		t.Fatalf("the copy on the resolved engine reads %+v", c)
	}
	if err := RemoveHostCopy(ctx, copyOf("", here)); err != nil {
		t.Fatal(err)
	}
	if _, ok := resolved.Container(here); ok {
		t.Fatal("the resolved engine's copy is still there")
	}
	for _, c := range append(resolved.CallsWithQuery(), colima.CallsWithQuery()...) {
		if strings.HasPrefix(c, "DELETE ") && (!strings.Contains(c, "force=1") || strings.Contains(c, "v=1")) {
			t.Fatalf("removed with %s", c)
		}
	}
	if err := RemoveHostCopy(ctx, copyOf("", here)); err != nil {
		t.Fatalf("a copy already gone: %v", err)
	}
}

// A copy on a tcp engine goes only to the engine the list read there,
// plain or behind TLS: over tcp only the ID it gave tells it from another
// engine at the same address. Another engine there now, whose "no such
// container" would count as removed, fails the remove with
// ErrEngineChanged, sent nothing but _ping and /info. A copy whose list read no ID,
// as through a proxy that refuses /info, names nothing to check and is
// refused, sent nothing. On the engine the list read, the copy goes, and a
// copy already gone counts as removed.
func TestRemoveHostCopyTCPAnotherDaemon(t *testing.T) {
	for _, withTLS := range []bool{false, true} {
		name := "plain"
		if withTLS {
			name = "TLS"
		}
		t.Run(name, func(t *testing.T) {
			home := hostCopyEnv(t)
			d := harness.NewDocker()
			if withTLS {
				d.Close()
				d = harness.NewDockerTLS()
				certs := filepath.Join(home, "certs")
				if err := os.MkdirAll(certs, 0o700); err != nil {
					t.Fatal(err)
				}
				writeDockerCerts(t, certs)
				t.Setenv("DOCKER_CERT_PATH", certs)
			}
			t.Cleanup(d.Close)
			d.SetListAll(true)
			d.SetEngineID("engine-a", false)
			t.Setenv("DOCKER_HOST", d.Host())
			id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", Labels: desktopLabels, State: "running"})
			scan, err := listHostCopies(t)
			if err != nil {
				t.Fatal(err)
			}
			if len(scan.Copies) != 1 || scan.Copies[0].Daemon != "engine-a" {
				t.Fatalf("copies %+v", scan.Copies)
			}
			c := scan.Copies[0]
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			onlyInfo := func(what string) {
				t.Helper()
				onlyOpenCalls(t, d, what)
				if _, ok := d.Container(id); !ok {
					t.Fatalf("%s: the copy went", what)
				}
			}
			d.SetEngineID("engine-b", false)
			d.ResetCalls()
			if err := RemoveHostCopy(ctx, c); !errors.Is(err, ErrEngineChanged) {
				t.Fatalf("another engine at the address: %v, want the engine-changed refusal", err)
			}
			onlyInfo("another engine at the address")
			noID := c
			noID.Daemon = ""
			d.SetEngineID("engine-a", false)
			d.ResetCalls()
			if err := RemoveHostCopy(ctx, noID); !errors.Is(err, ErrEngineChanged) {
				t.Fatalf("a copy with no ID: %v, want the engine-changed refusal", err)
			}
			if calls := d.Calls(); len(calls) != 0 {
				t.Fatalf("a copy with no ID: the engine was asked %q", calls)
			}
			if err := RemoveHostCopy(ctx, c); err != nil {
				t.Fatal(err)
			}
			if _, ok := d.Container(id); ok {
				t.Fatal("the copy is still there")
			}
			if err := RemoveHostCopy(ctx, c); err != nil {
				t.Fatalf("a copy already gone: %v", err)
			}
		})
	}
}

// An engine can restart on the listener it was handed, as systemd socket
// activation does, between the session's check of the engine and the
// remove. The restart closes the session's one connection, so the remove
// fails with enginesession.ErrLost and the restarted engine is asked
// nothing: the remove never goes on a new connection whose engine was not
// checked. A new remove then checks the engine there again, and another
// engine gets nothing but _ping and /info and an ErrEngineChanged.
func TestRemoveHostCopyEngineRestartedOnItsSocket(t *testing.T) {
	home := hostCopyEnv(t)
	sock := filepath.Join(home, "run", "docker.sock")
	d := unixDocker(t, sock)
	d.SetEngineID("engine-a", false)
	t.Setenv("DOCKER_HOST", "unix://"+sock)
	id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", Labels: desktopLabels, State: "running"})
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Copies) != 1 || scan.Copies[0].Daemon != "engine-a" {
		t.Fatalf("copies %+v", scan.Copies)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, engine := range []string{"", scan.Copies[0].Addr} {
		c := scan.Copies[0]
		c.Engine = engine
		d.SetEngineID("engine-a", false)
		beforeHostCopyRemove = func() {
			beforeHostCopyRemove = nil
			d.Restart("engine-b")
			d.ResetCalls()
		}
		t.Cleanup(func() { beforeHostCopyRemove = nil })
		if err := RemoveHostCopy(ctx, c); !errors.Is(err, enginesession.ErrLost) {
			t.Fatalf("engine %q: %v, want the session lost", engine, err)
		}
		if calls := d.Calls(); len(calls) != 0 {
			t.Fatalf("engine %q: the restarted engine was asked %q", engine, calls)
		}
		if err := RemoveHostCopy(ctx, c); !errors.Is(err, ErrEngineChanged) {
			t.Fatalf("engine %q, again: %v, want the engine-changed refusal", engine, err)
		}
		onlyOpenCalls(t, d, "engine "+engine)
		if _, ok := d.Container(id); !ok {
			t.Fatalf("engine %q: the copy went", engine)
		}
	}
}

// A copy of the resolved engine carries the address the list dialled. When
// DOCKER_HOST or the context moved to another engine since, the remove
// fails rather than take that engine's NotFound for a removal, and the copy
// stays. On the same engine, a copy already gone counts as removed.
func TestRemoveHostCopyEngineChanged(t *testing.T) {
	home := hostCopyEnv(t)
	sockA, sockB := filepath.Join(home, "a", "docker.sock"), filepath.Join(home, "b", "docker.sock")
	a, b := unixDocker(t, sockA), unixDocker(t, sockB)
	id := a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
	_ = b
	t.Setenv("DOCKER_HOST", "unix://"+sockA)
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Copies) != 1 || scan.Copies[0].Engine != "" || scan.Copies[0].Addr != "unix://"+sockA {
		t.Fatalf("copies %+v", scan.Copies)
	}
	c := scan.Copies[0]
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	t.Setenv("DOCKER_HOST", "unix://"+sockB)
	if err := RemoveHostCopy(ctx, c); err == nil {
		t.Fatal("a remove on another engine counted as removed")
	}
	if _, ok := a.Container(id); !ok {
		t.Fatal("the copy went")
	}
	t.Setenv("DOCKER_HOST", "unix://"+sockA)
	if err := RemoveHostCopy(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Container(id); ok {
		t.Fatal("the copy is still there")
	}
	if err := RemoveHostCopy(ctx, c); err != nil {
		t.Fatalf("a copy already gone on the same engine: %v", err)
	}
}

// The list of an engine reads the engine its session dialled. When
// DOCKER_HOST moves to another engine after the session opened, the list
// still reads the first engine, and its copies carry its address, so they
// are never named by another engine's. ResolvedEngine names the engine the
// same way a copy's Addr does, so the sweep can tell when the manager's
// removal would reach another engine.
func TestHostCopyListEngineChanged(t *testing.T) {
	home := hostCopyEnv(t)
	sockA, sockB := filepath.Join(home, "a", "docker.sock"), filepath.Join(home, "b", "docker.sock")
	a, b := unixDocker(t, sockA), unixDocker(t, sockB)
	a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	t.Setenv("DOCKER_HOST", "unix://"+sockA)
	if got, err := ResolvedEngine(); err != nil || got != "unix://"+sockA {
		t.Fatalf("ResolvedEngine = %q, %v", got, err)
	}
	tg, err := enginesession.ResolveTarget()
	if err != nil {
		t.Fatal(err)
	}
	defer tg.Close()
	s, err := openSession(ctx, tg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t.Setenv("DOCKER_HOST", "unix://"+sockB)
	if got, err := ResolvedEngine(); err != nil || got == "unix://"+sockA {
		t.Fatalf("ResolvedEngine = %q, %v after the move", got, err)
	}
	l := &hostCopyLister{seen: map[string]bool{}}
	if err := l.list(ctx, "", s, allow.HostCopy{}); err != nil || len(l.scan.Copies) != 1 || l.scan.Copies[0].Addr != "unix://"+sockA {
		t.Fatalf("copies %+v, %v", l.scan.Copies, err)
	}
	if calls := b.Calls(); len(calls) != 0 {
		t.Fatalf("the engine DOCKER_HOST names now was asked %q", calls)
	}
}

// Docker lists the image ID as Image once a pull moved the tag the
// container came from. A copy that matches only by its image is still found:
// the list inspects it, as the gate does. An inspect that fails fails the
// list.
func TestHostCopiesImageIDAfterTagMoved(t *testing.T) {
	setup := func(t *testing.T) *harness.Docker {
		home := hostCopyEnv(t)
		sock := filepath.Join(home, ".colima", "default", "docker.sock")
		d := unixDocker(t, sock)
		d.Seed(harness.Container{Name: "rp", Image: "repocket/repocket", State: "running"})
		d.Seed(harness.Container{Name: "web", Image: "nginx:1", State: "running"})
		d.SetImage("repocket/repocket", "sha256:"+strings.Repeat("9", 64), "")
		d.SetImage("nginx:1", "sha256:"+strings.Repeat("8", 64), "")
		return d
	}
	d := setup(t)
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	if got := copyKeys(scan); !slices.Equal(got, []string{" rp repocket running other"}) {
		t.Fatalf("copies %q", got)
	}
	inspected := 0
	for _, c := range d.Calls() {
		if strings.HasPrefix(c, "GET /containers/") && strings.HasSuffix(c, "/json") && c != "GET /containers/json" {
			inspected++
		}
	}
	if inspected != 2 {
		t.Fatalf("%d inspects, want one for each container listed by its image ID: %q", inspected, d.Calls())
	}
	d = setup(t)
	d.FailInspect("rp")
	if _, err := listHostCopies(t); err == nil {
		t.Fatal("a list whose inspect failed read as clean")
	}
	// A container removed between the list and its inspect is no copy, and
	// the rest of the list still counts.
	d = setup(t)
	sock := filepath.Join(os.Getenv("HOME"), ".colima", "default", "docker.sock")
	d.BeforeCall("GET /containers/rp/json", func() {
		cli, err := client.New(client.WithHost("unix://" + sock))
		if err != nil {
			t.Error(err)
			return
		}
		defer cli.Close()
		if _, err := cli.ContainerRemove(context.Background(), "rp", client.ContainerRemoveOptions{Force: true}); err != nil {
			t.Error(err)
		}
	})
	scan, err = listHostCopies(t)
	if err != nil || len(scan.Copies) != 0 {
		t.Fatalf("a container gone after the list: %v, %q", err, copyKeys(scan))
	}
	if _, ok := d.Container("rp"); ok {
		t.Fatal("control: rp was never removed")
	}
}

// hostCopyInfoTimeout is the bound of each read of /info when a session
// opens (enginesession.Open).
const hostCopyInfoTimeout = 5 * time.Second

// A slow /info does not use up the list's own bound: an engine whose list
// takes most of hostCopyListTimeout and whose /info takes most of
// hostCopyInfoTimeout still has the time to inspect a container listed by
// its image ID. The copy is listed, and the engine is named by its ID.
func TestHostCopiesSlowInfoKeepsTheInspectBudget(t *testing.T) {
	home := hostCopyEnv(t)
	d := unixDocker(t, filepath.Join(home, ".colima", "default", "docker.sock"))
	d.Seed(harness.Container{Name: "rp", Image: "repocket/repocket", State: "running"})
	d.SetImage("repocket/repocket", "sha256:"+strings.Repeat("9", 64), "")
	d.SetEngineID("engine-a", false)
	d.BeforeCall("GET /containers/json", func() { time.Sleep(hostCopyListTimeout * 3 / 4) })
	d.BeforeCall("GET /info", func() { time.Sleep(hostCopyInfoTimeout * 4 / 5) })
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatalf("a slow /info failed the list: %v", err)
	}
	if got := copyKeys(scan); !slices.Equal(got, []string{" rp repocket running other"}) {
		t.Fatalf("copies %q", got)
	}
	if len(scan.Read) != 1 || scan.Read[0].Daemon != "engine-a" {
		t.Fatalf("read %+v, want the engine named by its ID", scan.Read)
	}
}

// Each of the two reads of /info that name an engine has its own bound, as
// a socket-activated engine that starts on the first read and is slow on the
// second needs: two reads that each take most of hostCopyInfoTimeout, more
// than it together, still name the engine by its ID.
func TestHostCopiesBoundEachInfoRead(t *testing.T) {
	home := hostCopyEnv(t)
	d := unixDocker(t, filepath.Join(home, ".colima", "default", "docker.sock"))
	d.SetEngineID("engine-a", false)
	slow := func() { time.Sleep(hostCopyInfoTimeout * 3 / 5) }
	d.BeforeCall("GET /info", func() {
		d.BeforeCall("GET /info", slow)
		slow()
	})
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatalf("two slow reads of /info failed the list: %v", err)
	}
	if len(scan.Read) != 1 || scan.Read[0].Daemon != "engine-a" {
		t.Fatalf("read %+v, want the engine named by its ID", scan.Read)
	}
}

// A read of /info that fails, by an error answer of the engine or by taking
// longer than hostCopyInfoTimeout, fails the list and names the engine, on
// the resolved engine over tcp as on a socket. Its copies would otherwise
// carry no ID, and a later list that reads the engine's ID there names
// another engine than theirs (allow.EngineRef.Same). An engine that refuses
// /info (401, 403 or 404), as a docker-socket-proxy does, is read with no
// ID: each read there gives none.
func TestHostCopiesFailWhenAnEngineCannotGiveItsID(t *testing.T) {
	for _, c := range []struct {
		name   string
		unix   bool
		status int
		slow   bool
		fails  bool
	}{
		{"tcp, an engine error", false, http.StatusInternalServerError, false, true},
		{"tcp, unavailable", false, http.StatusServiceUnavailable, false, true},
		{"tcp, too slow", false, 0, true, true},
		{"socket, an engine error", true, http.StatusInternalServerError, false, true},
		{"socket, too slow", true, 0, true, true},
		{"tcp, refused 401", false, http.StatusUnauthorized, false, false},
		{"tcp, refused 403", false, http.StatusForbidden, false, false},
		{"tcp, refused 404", false, http.StatusNotFound, false, false},
		{"socket, refused 403", true, http.StatusForbidden, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := hostCopyEnv(t)
			var d *harness.Docker
			addr := ""
			if c.unix {
				sock := filepath.Join(home, ".colima", "default", "docker.sock")
				d, addr = unixDocker(t, sock), "unix://"+sock
			} else {
				d = harness.NewDocker()
				t.Cleanup(d.Close)
				d.SetListAll(true)
				t.Setenv("DOCKER_HOST", d.Host())
				addr = d.Host()
			}
			d.SetEngineID("engine-a", false)
			d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
			d.FailInfoWith(c.status)
			if c.slow {
				d.BeforeCall("GET /info", func() { time.Sleep(hostCopyInfoTimeout + 200*time.Millisecond) })
			}
			scan, err := listHostCopies(t)
			if c.fails {
				if err == nil || !strings.Contains(err.Error(), addr) {
					t.Fatalf("list = %+v, %v; want it to fail naming %s", scan, err, addr)
				}
				return
			}
			if err != nil {
				t.Fatalf("an engine that refuses /info failed the list: %v", err)
			}
			if len(scan.Read) != 1 || scan.Read[0].Daemon != "" || len(scan.Copies) != 1 || scan.Copies[0].Daemon != "" {
				t.Fatalf("read %+v, copies %+v; want the engine and its copy with no ID", scan.Read, scan.Copies)
			}
		})
	}
}

// listedByID tells an image ID from a name, in every form Docker lists.
func TestListedByID(t *testing.T) {
	hex64 := strings.Repeat("0123456789abcdef", 4)
	for _, tc := range []struct {
		image, imageID string
		want           bool
	}{
		{"", "sha256:" + hex64, true},
		{"sha256:" + hex64, "sha256:" + hex64, true},
		{"sha256:" + strings.Repeat("9", 64), "sha256:" + hex64, true},
		{hex64[:12], "sha256:" + strings.Repeat("9", 64), true},
		{hex64, "sha256:" + strings.Repeat("9", 64), true},
		{hex64[:11], "sha256:" + hex64, false},
		{hex64 + "0", "sha256:" + hex64, false},
		{"repocket/repocket", "sha256:" + hex64, false},
		{"nginx:1", "sha256:" + hex64, false},
		{strings.ToUpper(hex64[:12]), "sha256:" + hex64, false},
		{"0123456789ag", "sha256:" + hex64, false},
	} {
		if got := listedByID(tc.image, tc.imageID); got != tc.want {
			t.Errorf("listedByID(%q, %q) = %v, want %v", tc.image, tc.imageID, got, tc.want)
		}
	}
}

// DOCKER_HOST or a context that names a socket with nothing there is an
// engine that stopped, not an engine with no copies: the list fails and
// names it. With nothing named, a missing default socket is no engine.
func TestHostCopiesNamedSocketMissingFailsClosed(t *testing.T) {
	t.Run("DOCKER_HOST", func(t *testing.T) {
		home := hostCopyEnv(t)
		sock := filepath.Join(home, "xdg", "docker.sock")
		t.Setenv("DOCKER_HOST", "unix://"+sock)
		if _, err := listHostCopies(t); err == nil || !strings.Contains(err.Error(), sock) {
			t.Fatalf("error %v, want one that names %s", err, sock)
		}
	})
	t.Run("context", func(t *testing.T) {
		home := hostCopyEnv(t)
		sock := filepath.Join(home, "rootless", "docker.sock")
		writeContext(t, home, "rootless", "unix://"+sock, true)
		if _, err := listHostCopies(t); err == nil || !strings.Contains(err.Error(), sock) {
			t.Fatalf("error %v, want one that names %s", err, sock)
		}
	})
	t.Run("nothing named", func(t *testing.T) {
		hostCopyEnv(t)
		scan, err := listHostCopies(t)
		if err != nil || len(scan.Copies) != 0 {
			t.Fatalf("no engine at all: %v, %q", err, copyKeys(scan))
		}
	})
	// With nothing named, the resolved engine is dockerhost.DefaultSocket,
	// never the SDK's own default: no test reads this computer's engine.
	t.Run("default socket is the resolved engine", func(t *testing.T) {
		hostCopyEnv(t)
		d := unixDocker(t, dockerhost.DefaultSocket)
		want := CanonicalEngine("unix://" + dockerhost.DefaultSocket)
		if host, err := ResolvedEngine(); err != nil || host != want {
			t.Fatalf("the resolved engine is %s (%v), want %s", host, err, want)
		}
		d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
		scan, err := listHostCopies(t)
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{" cashpilot-repocket repocket running ours"}; !slices.Equal(copyKeys(scan), want) {
			t.Fatalf("copies %q, want %q", copyKeys(scan), want)
		}
	})
	// A socket file a crashed runtime left in the home folder is only a
	// guess, so it is not named. Nobody listens on it, but the engine that
	// made it starts its copies again when it starts, so the list fails
	// and names it, as for a named one.
	t.Run("stale guessed socket", func(t *testing.T) {
		home := hostCopyEnv(t)
		sock := filepath.Join(home, ".colima", "default", "docker.sock")
		staleSocket(t, sock)
		if ep := dockerhost.Resolve(); ep.Host != "unix://"+sock || ep.Named {
			t.Fatalf("control: Resolve = %+v, want the guessed %s", ep, sock)
		}
		if _, err := listHostCopies(t); err == nil || !strings.Contains(err.Error(), sock) {
			t.Fatalf("error %v, want one that names %s", err, sock)
		}
	})
	// The same stale socket named by a context is an engine that stopped.
	t.Run("stale named socket", func(t *testing.T) {
		home := hostCopyEnv(t)
		sock := filepath.Join(home, "rootless", "docker.sock")
		staleSocket(t, sock)
		writeContext(t, home, "rootless", "unix://"+sock, true)
		if _, err := listHostCopies(t); err == nil || !strings.Contains(err.Error(), sock) {
			t.Fatalf("error %v, want one that names %s", err, sock)
		}
	})
}

// staleSocket leaves a socket file at path that nobody listens on, as a
// runtime that crashed does.
func staleSocket(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
}

// writeDockerCerts writes a self-signed CA, a client certificate and its
// key as DOCKER_CERT_PATH holds them. The key is made at run time.
func writeDockerCerts(t *testing.T, dir string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "docker"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	der2, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	for name, data := range map[string][]byte{
		"ca.pem":   cert,
		"cert.pem": cert,
		"key.pem":  pem.EncodeToMemory(&pem.Block{Type: "EC " + "PRIVATE KEY", Bytes: der2}),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// DOCKER_CERT_PATH is for DOCKER_HOST's engine. A local socket speaks plain
// HTTP, so its list and its removal never use that TLS.
func TestHostCopiesSocketIgnoresEnvTLS(t *testing.T) {
	home := hostCopyEnv(t)
	certs := filepath.Join(home, "certs")
	if err := os.MkdirAll(certs, 0o700); err != nil {
		t.Fatal(err)
	}
	writeDockerCerts(t, certs)
	t.Setenv("DOCKER_CERT_PATH", certs)
	t.Setenv("DOCKER_TLS_VERIFY", "1")
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:1")
	sock := filepath.Join(home, ".colima", "default", "docker.sock")
	d := unixDocker(t, sock)
	id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l := &hostCopyLister{seen: map[string]bool{}}
	if err := l.socket(ctx, sock, "unix://"+sock); err != nil {
		t.Fatal(err)
	}
	if got := copyKeys(l.scan); !slices.Equal(got, []string{"unix://" + sock + " cashpilot-repocket repocket running other"}) {
		t.Fatalf("copies %q", got)
	}
	if err := RemoveHostCopy(ctx, l.scan.Copies[0]); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Container(id); ok {
		t.Fatal("the copy is still there")
	}
}

// A copy of the resolved engine over tcp carries how Desktop reached that
// engine, so the command the page shows names it: the context that named
// it with the config folder that holds it, or DOCKER_HOST's address with
// DOCKER_CERT_PATH's TLS. DOCKER_HOST wins over a context, as it does for
// Desktop. A copy on a socket carries neither.
func TestHostCopiesCarryHowTheResolvedEngineWasReached(t *testing.T) {
	type how struct {
		Context, Config, CertPath string
		TLSVerify                 bool
	}
	pop := harness.Container{Name: "pop", Image: "docker.io/proxyrack/pop:latest"}
	check := func(t *testing.T, sock string, want how) {
		t.Helper()
		scan, err := listHostCopies(t)
		if err != nil {
			t.Fatal(err)
		}
		if len(scan.Copies) != 2 {
			t.Fatalf("copies %+v", scan.Copies)
		}
		for _, c := range scan.Copies {
			got := how{c.Context, c.Config, c.CertPath, c.TLSVerify}
			switch {
			case c.Addr == "unix://"+sock && got != how{}:
				t.Fatalf("the copy on the socket carries %+v", got)
			case c.Addr != "unix://"+sock && got != want:
				t.Fatalf("the copy on %s carries %+v, want %+v", c.Addr, got, want)
			}
		}
	}
	t.Run("context", func(t *testing.T) {
		home := hostCopyEnv(t)
		d := harness.NewDocker()
		t.Cleanup(d.Close)
		d.SetListAll(true)
		d.Seed(pop)
		writeContext(t, home, "remote", d.Host(), true)
		sock := filepath.Join(home, ".colima", "default", "docker.sock")
		unixDocker(t, sock).Seed(pop)
		check(t, sock, how{Context: "remote", Config: filepath.Join(home, ".docker")})
	})
	t.Run("context in DOCKER_CONFIG", func(t *testing.T) {
		home := hostCopyEnv(t)
		d := harness.NewDocker()
		t.Cleanup(d.Close)
		d.SetListAll(true)
		d.Seed(pop)
		other := filepath.Join(home, "other")
		writeContext(t, other, "remote", d.Host(), true)
		t.Setenv("DOCKER_CONFIG", filepath.Join(other, ".docker"))
		sock := filepath.Join(home, ".colima", "default", "docker.sock")
		unixDocker(t, sock).Seed(pop)
		check(t, sock, how{Context: "remote", Config: filepath.Join(other, ".docker")})
	})
	t.Run("DOCKER_HOST over a context", func(t *testing.T) {
		home := hostCopyEnv(t)
		d := harness.NewDocker()
		t.Cleanup(d.Close)
		d.SetListAll(true)
		d.Seed(pop)
		writeContext(t, home, "remote", "tcp://192.0.2.5:2376", true)
		t.Setenv("DOCKER_HOST", d.Host())
		sock := filepath.Join(home, ".colima", "default", "docker.sock")
		unixDocker(t, sock).Seed(pop)
		check(t, sock, how{})
	})
	t.Run("DOCKER_HOST with TLS", func(t *testing.T) {
		home := hostCopyEnv(t)
		d := harness.NewDockerTLS()
		t.Cleanup(d.Close)
		d.SetListAll(true)
		d.Seed(pop)
		certs := filepath.Join(home, "certs")
		if err := os.MkdirAll(certs, 0o700); err != nil {
			t.Fatal(err)
		}
		writeDockerCerts(t, certs)
		t.Setenv("DOCKER_HOST", d.Host())
		t.Setenv("DOCKER_CERT_PATH", certs)
		sock := filepath.Join(home, ".colima", "default", "docker.sock")
		unixDocker(t, sock).Seed(pop)
		check(t, sock, how{CertPath: certs})
	})
	// The client reads a relative DOCKER_CERT_PATH from Desktop's working
	// directory. The copy names the folder absolutely, so the command
	// finds the same files from a terminal anywhere else.
	t.Run("DOCKER_HOST with a relative DOCKER_CERT_PATH", func(t *testing.T) {
		home := hostCopyEnv(t)
		d := harness.NewDockerTLS()
		t.Cleanup(d.Close)
		d.SetListAll(true)
		d.Seed(pop)
		certs := filepath.Join(home, "certs")
		if err := os.MkdirAll(certs, 0o700); err != nil {
			t.Fatal(err)
		}
		writeDockerCerts(t, certs)
		t.Chdir(home)
		t.Setenv("DOCKER_HOST", d.Host())
		t.Setenv("DOCKER_CERT_PATH", "certs")
		sock := filepath.Join(home, ".colima", "default", "docker.sock")
		unixDocker(t, sock).Seed(pop)
		scan, err := listHostCopies(t)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, c := range scan.Copies {
			if c.Addr == "unix://"+sock {
				continue
			}
			n++
			got, err1 := filepath.EvalSymlinks(c.CertPath)
			want, err2 := filepath.EvalSymlinks(certs)
			if !filepath.IsAbs(c.CertPath) || err1 != nil || err2 != nil || got != want {
				t.Fatalf("the copy on %s carries CertPath %q, want %s", c.Addr, c.CertPath, certs)
			}
		}
		if n != 1 {
			t.Fatalf("copies %+v", scan.Copies)
		}
	})
}

// A socket reached through a link is read, named and removed by its path
// after symlinks, followed once. Here the link moves to another engine
// while its list runs: the scan still names the engine it read, never the
// one the link names now, and the remove goes to the engine the list read,
// so a copy with the same ID on the other engine stays.
func TestHostCopiesNameASocketByItsRealPath(t *testing.T) {
	home := hostCopyEnv(t)
	resolved := harness.NewDocker()
	t.Cleanup(resolved.Close)
	resolved.SetListAll(true)
	t.Setenv("DOCKER_HOST", resolved.Host())
	sockA, sockB := filepath.Join(home, "a", "docker.sock"), filepath.Join(home, "b", "docker.sock")
	a, b := unixDocker(t, sockA), unixDocker(t, sockB)
	copyA := a.Seed(harness.Container{Name: "pop", Image: "docker.io/proxyrack/pop:latest", State: "running"})
	copyB := b.Seed(harness.Container{Name: "pop", Image: "docker.io/proxyrack/pop:latest", State: "running"})
	if copyA != copyB {
		t.Fatalf("control: the two copies have IDs %s and %s, want one", copyA, copyB)
	}
	// A candidate the list visits once.
	link := filepath.Join(home, ".docker", "run", "docker.sock")
	if !slices.Contains(dockerhost.FallbackCandidates(home), link) {
		t.Fatalf("control: %s is no candidate", link)
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sockB, link); err != nil {
		t.Fatal(err)
	}
	b.BeforeCall("GET /containers/json", func() {
		if err := os.Remove(link); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(sockA, link); err != nil {
			t.Error(err)
		}
	})
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range readAddrs(scan) {
		if CanonicalEngine(r) == "unix://"+sockA {
			t.Fatalf("read names %s, which is %s now, an engine the list never read", r, sockA)
		}
	}
	if !slices.Contains(readAddrs(scan), "unix://"+sockB) {
		t.Fatalf("read %+v, want %s", scan.Read, "unix://"+sockB)
	}
	if len(scan.Copies) != 1 || scan.Copies[0].Engine != "unix://"+sockB || scan.Copies[0].Addr != "unix://"+sockB {
		t.Fatalf("copies %+v, want the one on %s", scan.Copies, sockB)
	}
	c := scan.Copies[0]
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := RemoveHostCopy(ctx, c); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Container(copyB); ok {
		t.Fatal("the copy the list found is still there")
	}
	if _, ok := a.Container(copyA); !ok {
		t.Fatal("the copy on the engine the link names now went")
	}
}

// DOCKER_HOST can name a socket by a path relative to Desktop's working
// directory. The list reads that socket once, and its copies carry the
// socket's absolute path after symlinks, the name every other path of it
// gets. A ".." after a link to a folder is the folder the link names. The
// remove then removes the copy, and the engine Desktop resolves names the
// same engine.
func TestHostCopiesRelativeDockerHost(t *testing.T) {
	for _, tc := range []struct{ name, host, cwd string }{
		{"the socket's folder", "unix://docker.sock", "."},
		{"a link to a folder below it", "unix://../docker.sock", "here"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := hostCopyEnv(t)
			// A candidate the list visits by its absolute path too.
			sock := filepath.Join(home, ".docker", "run", "docker.sock")
			if !slices.Contains(dockerhost.FallbackCandidates(home), sock) {
				t.Fatalf("control: %s is no candidate", sock)
			}
			d := unixDocker(t, sock)
			id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
			cwd := filepath.Dir(sock)
			if tc.cwd != "." {
				below := filepath.Join(cwd, "below")
				if err := os.Mkdir(below, 0o755); err != nil {
					t.Fatal(err)
				}
				cwd = filepath.Join(home, tc.cwd)
				if err := os.Symlink(below, cwd); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(cwd)
			t.Setenv("DOCKER_HOST", tc.host)
			scan, err := listHostCopies(t)
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"unix://" + sock}; !slices.Equal(readAddrs(scan), want) {
				t.Fatalf("read %+v, want %q", scan.Read, want)
			}
			if len(scan.Copies) != 1 || scan.Copies[0].Engine != "" || scan.Copies[0].Addr != "unix://"+sock {
				t.Fatalf("copies %+v, want one on %s", scan.Copies, sock)
			}
			c := scan.Copies[0]
			if got, err := ResolvedEngine(); err != nil || CanonicalEngine(got) != c.Addr {
				t.Fatalf("the resolved engine is %s (%v), want %s", CanonicalEngine(got), err, c.Addr)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := RemoveHostCopy(ctx, c); err != nil {
				t.Fatal(err)
			}
			if _, ok := d.Container(id); ok {
				t.Fatal("the copy is still there")
			}
		})
	}
}

// A socket reached through one of Podman's paths is Podman's, whatever its
// own name after symlinks: its copies carry Podman, so the command that
// removes one uses podman. The same socket read first through a docker path
// keeps docker.
func TestHostCopiesPodmanLinkStaysPodman(t *testing.T) {
	pop := harness.Container{Name: "pop", Image: "docker.io/proxyrack/pop:latest", State: "running"}
	setup := func(t *testing.T) (home, sock, link string) {
		home = hostCopyEnv(t)
		t.Setenv("XDG_RUNTIME_DIR", home)
		sock, link = filepath.Join(home, "api.sock"), filepath.Join(home, "podman", "podman.sock")
		unixDocker(t, sock).Seed(pop)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(sock, link); err != nil {
			t.Fatal(err)
		}
		return home, sock, link
	}
	check := func(t *testing.T, sock string, podman bool) {
		t.Helper()
		scan, err := listHostCopies(t)
		if err != nil {
			t.Fatal(err)
		}
		if len(scan.Copies) != 1 || scan.Copies[0].Addr != "unix://"+sock || scan.Copies[0].Podman != podman {
			t.Fatalf("copies %+v, want one on %s with Podman %v", scan.Copies, sock, podman)
		}
	}
	t.Run("Podman's path", func(t *testing.T) {
		_, sock, _ := setup(t)
		check(t, sock, true)
	})
	t.Run("Podman's path as DOCKER_HOST", func(t *testing.T) {
		_, sock, link := setup(t)
		t.Setenv("DOCKER_HOST", "unix://"+link)
		check(t, sock, true)
	})
	// However DOCKER_HOST spells Podman's path, it is Podman's path.
	for _, spelled := range []string{"podman.sock", "./podman.sock"} {
		t.Run("Podman's path as a relative DOCKER_HOST "+spelled, func(t *testing.T) {
			_, sock, link := setup(t)
			t.Chdir(filepath.Dir(link))
			t.Setenv("DOCKER_HOST", "unix://"+spelled)
			check(t, sock, true)
		})
	}
	t.Run("a docker path read first", func(t *testing.T) {
		home, sock, _ := setup(t)
		other := filepath.Join(home, ".docker", "run", "docker.sock")
		if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(sock, other); err != nil {
			t.Fatal(err)
		}
		check(t, sock, false)
	})
}

// A copy carries its socket's real path. When a link to another engine
// takes that path's place before the remove, the remove fails rather than
// take the other engine's NotFound for a removal, for the resolved engine
// and for an engine named by address alike, and the copy stays.
func TestRemoveHostCopyRelinkedSocket(t *testing.T) {
	home := hostCopyEnv(t)
	sockA, sockB := filepath.Join(home, "a", "docker.sock"), filepath.Join(home, "b", "docker.sock")
	a, _ := unixDocker(t, sockA), unixDocker(t, sockB)
	id := a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
	t.Setenv("DOCKER_HOST", "unix://"+sockA)
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Copies) != 1 || scan.Copies[0].Addr != "unix://"+sockA {
		t.Fatalf("copies %+v", scan.Copies)
	}
	c := scan.Copies[0]
	// Engine A keeps listening on its moved socket.
	if err := os.Rename(sockA, sockA+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sockB, sockA); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_HOST", "unix://"+sockB)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, engine := range []string{"", c.Addr} {
		c.Engine = engine
		if err := RemoveHostCopy(ctx, c); !errors.Is(err, ErrEngineChanged) {
			t.Fatalf("engine %q: a remove through the link read %v", engine, err)
		}
		if _, ok := a.Container(id); !ok {
			t.Fatalf("engine %q: the copy went", engine)
		}
	}
}

// deletes are the removals engine d received.
func deletes(d *harness.Docker) []string {
	var out []string
	for _, c := range d.Calls() {
		if strings.HasPrefix(c, "DELETE ") {
			out = append(out, c)
		}
	}
	return out
}

// A copy carries the socket file the list read. When another engine's
// socket file takes that path, with no link, before the remove, the remove
// fails rather than take that engine's NotFound for a removal, and sends it
// nothing. The copy stays.
func TestRemoveHostCopyAnotherSocketFile(t *testing.T) {
	for _, engine := range []string{"", "address"} {
		t.Run("engine "+engine, func(t *testing.T) {
			home := hostCopyEnv(t)
			sockA := filepath.Join(home, "a", "docker.sock")
			a := unixDocker(t, sockA)
			id := a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
			t.Setenv("DOCKER_HOST", "unix://"+sockA)
			scan, err := listHostCopies(t)
			if err != nil {
				t.Fatal(err)
			}
			if len(scan.Copies) != 1 || scan.Copies[0].Addr != "unix://"+sockA || scan.Copies[0].Socket == (allow.SocketID{}) {
				t.Fatalf("copies %+v", scan.Copies)
			}
			c := scan.Copies[0]
			if engine != "" {
				c.Engine = c.Addr
			}
			// Engine A keeps listening on its moved socket; engine C binds
			// a new socket file at the path.
			if err := os.Rename(sockA, sockA+".old"); err != nil {
				t.Fatal(err)
			}
			other := unixDocker(t, sockA)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := RemoveHostCopy(ctx, c); !errors.Is(err, ErrEngineChanged) {
				t.Fatalf("a remove through another socket file read %v", err)
			}
			if _, ok := a.Container(id); !ok {
				t.Fatal("the copy went")
			}
			if got := deletes(other); len(got) != 0 {
				t.Fatalf("the other engine got %q", got)
			}
		})
	}
}

// The list names each engine by the ID it gives on /info, as the same on two
// reads, and the copies there carry it. An engine that starts again makes a
// new socket file at its path, and with the same ID it is the same engine.
// Another engine bound at the path is not. An engine that gives a new ID on
// each read, as Podman's compat API does, or none, names none, and only its
// socket file names it.
func TestHostCopiesNameTheEngineByItsID(t *testing.T) {
	home := hostCopyEnv(t)
	sock := filepath.Join(home, "a", "docker.sock")
	t.Setenv("DOCKER_HOST", "unix://"+sock)
	// start binds a new socket file at sock, as an engine does each time it
	// starts, with one copy of Desktop's.
	start := func(id string, perRead bool) (*harness.Docker, allow.Scan) {
		t.Helper()
		d := unixDocker(t, sock)
		d.SetEngineID(id, perRead)
		d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
		scan, err := listHostCopies(t)
		if err != nil {
			t.Fatal(err)
		}
		if len(scan.Read) != 1 || len(scan.Copies) != 1 || scan.Copies[0].Ref() != scan.Read[0] {
			t.Fatalf("read %+v, copies %+v", scan.Read, scan.Copies)
		}
		return d, scan
	}
	// stop is the engine going away, and its socket file with it.
	stop := func(d *harness.Docker) {
		t.Helper()
		d.Close()
		if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	a, first := start("engine-a", false)
	if first.Read[0].Daemon != "engine-a" {
		t.Fatalf("read %+v, want the engine's ID", first.Read[0])
	}
	// A second name holds the first socket file's inode for the rest of the
	// test, so no later socket file at the path can get it, whatever the
	// file system's allocator does: each one below is another socket file.
	if err := os.Link(sock, sock+".first"); err != nil {
		t.Fatal(err)
	}
	stop(a)
	a, again := start("engine-a", false)
	if again.Read[0].Socket == first.Read[0].Socket {
		t.Fatalf("the new socket file has the inode the first one still holds: %+v", again.Read[0])
	}
	if !again.Read[0].Same(first.Read[0]) {
		t.Fatalf("the engine that started again is another one: %+v, then %+v", first.Read[0], again.Read[0])
	}
	stop(a)
	b, other := start("engine-b", false)
	if other.Read[0].Same(first.Read[0]) {
		t.Fatalf("another engine at the path passes for the first: %+v, then %+v", first.Read[0], other.Read[0])
	}
	stop(b)
	for _, perRead := range []bool{true, false} {
		id := ""
		if perRead {
			id = "podman"
		}
		p, scan := start(id, perRead)
		if scan.Read[0].Daemon != "" {
			t.Fatalf("an engine with no ID of its own is named %q", scan.Read[0].Daemon)
		}
		if scan.Read[0].Same(first.Read[0]) {
			t.Fatalf("a socket file named by no ID passes for the first: %+v", scan.Read[0])
		}
		stop(p)
	}
}

// An engine that lists its containers but refuses /info, as a
// docker-socket-proxy with CONTAINERS=1 and its default INFO=0 does, is
// still read: its copies are listed, and it is named by its address and
// socket file only, with no ID. So a tcp DOCKER_HOST through such a proxy
// does not fail the list, and a unix socket there falls back to the
// socket-file compare (allow.EngineRef.Same).
func TestHostCopiesReadAnEngineThatRefusesInfo(t *testing.T) {
	home := hostCopyEnv(t)
	resolved := harness.NewDocker()
	t.Cleanup(resolved.Close)
	resolved.SetListAll(true)
	resolved.SetEngineID("engine-tcp", false)
	resolved.FailInfo(true)
	resolved.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
	t.Setenv("DOCKER_HOST", resolved.Host())
	colimaSock := filepath.Join(home, ".colima", "default", "docker.sock")
	colima := unixDocker(t, colimaSock)
	colima.SetEngineID("engine-colima", false)
	colima.FailInfo(true)
	colima.Seed(harness.Container{Name: "cashpilot-proxylite", Image: "busybox:1", State: "running"})
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatalf("an engine that refuses /info failed the list: %v", err)
	}
	want := []string{
		" cashpilot-repocket repocket running ours",
		"unix://" + colimaSock + " cashpilot-proxylite proxylite running other",
	}
	if got := copyKeys(scan); !slices.Equal(got, want) {
		t.Fatalf("copies\n got %q\nwant %q", got, want)
	}
	for _, r := range scan.Read {
		if r.Daemon != "" {
			t.Fatalf("read %+v, want no ID from an engine that refuses /info", r)
		}
	}
	for _, c := range scan.Copies {
		if c.Daemon != "" {
			t.Fatalf("copy %+v, want no ID from an engine that refuses /info", c)
		}
	}
}

// The list passes over a socket it read before by the file ResolveTarget
// held, never by another look at the path. A link that DOCKER_HOST names,
// pointed at colima's socket after ResolveTarget opened the one it named
// then, does not hide colima's engine: the resolved engine read is the held
// file, and colima's socket is read as a candidate of its own. A default
// socket missing when ResolveTarget ran, and there when the candidates are
// read, is read too.
func TestHostCopiesPassOverOnlyTheFileHeld(t *testing.T) {
	t.Cleanup(func() { afterResolve = nil })
	t.Run("link moved after ResolveTarget", func(t *testing.T) {
		home := hostCopyEnv(t)
		sockA := filepath.Join(home, "a.sock")
		unixDocker(t, sockA)
		colimaSock := filepath.Join(home, ".colima", "default", "docker.sock")
		colima := unixDocker(t, colimaSock)
		colima.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
		link := filepath.Join(home, "link.sock")
		if err := os.Symlink(sockA, link); err != nil {
			t.Fatal(err)
		}
		t.Setenv("DOCKER_HOST", "unix://"+link)
		afterResolve = func() {
			afterResolve = nil
			if err := os.Symlink(colimaSock, link+".new"); err != nil {
				t.Error(err)
			}
			if err := os.Rename(link+".new", link); err != nil {
				t.Error(err)
			}
		}
		scan, err := listHostCopies(t)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"unix://" + colimaSock + " cashpilot-repocket repocket running ours"}
		if got := copyKeys(scan); !slices.Equal(got, want) {
			t.Fatalf("copies %q, want %q; read %q", got, want, readAddrs(scan))
		}
		wantRead := []string{"unix://" + sockA, "unix://" + colimaSock}
		if got := readAddrs(scan); !slices.Equal(got, wantRead) {
			t.Fatalf("read %q, want %q", got, wantRead)
		}
		if n := listCalls(colima); n != 1 {
			t.Fatalf("colima was listed %d times", n)
		}
	})
	t.Run("default socket up after ResolveTarget", func(t *testing.T) {
		home := hostCopyEnv(t)
		dockerhost.DefaultSocket = filepath.Join(home, "default.sock")
		var def *harness.Docker
		afterResolve = func() {
			afterResolve = nil
			def = unixDocker(t, dockerhost.DefaultSocket)
			def.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
		}
		scan, err := listHostCopies(t)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"unix://" + dockerhost.DefaultSocket + " cashpilot-repocket repocket running ours"}
		if got := copyKeys(scan); !slices.Equal(got, want) {
			t.Fatalf("copies %q, want %q; read %q", got, want, readAddrs(scan))
		}
		if n := listCalls(def); n != 1 {
			t.Fatalf("the default socket was listed %d times", n)
		}
	})
}
