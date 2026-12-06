//go:build !windows

package runtime

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/dockerhost"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// hostCopyEnv is dockerHostEnv with Podman's system socket in the temp home
// too, so no test reads an engine on this computer.
func hostCopyEnv(t *testing.T) string {
	t.Helper()
	home := dockerHostEnv(t)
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

	resolved.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
	resolved.Seed(harness.Container{Name: "cashpilot-honeygain", Image: "honeygain/honeygain:0.8", Labels: map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "honeygain"}})
	def.Seed(harness.Container{Name: "repocket-from-compose", Image: "busybox:1", Labels: map[string]string{LabelManaged: "true", LabelService: "repocket", "cashpilot.deployed-by": "compose"}, State: "exited"})
	def.Seed(harness.Container{Name: "web", Image: "nginx:1"})
	colima.Seed(harness.Container{Name: "cashpilot-iproyal-2", Image: "busybox:1", State: "exited"})
	colima.Seed(harness.Container{Name: "mine", Image: "traffmonetizer/cli_v2:arm64v8", State: "running"})
	podmanUser.Seed(harness.Container{Name: "pop", Image: "docker.io/proxyrack/pop:latest"})
	podmanSystem.Seed(harness.Container{Name: "earn", Image: "docker.io/earnfm/earnfm-client@sha256:" + strings.Repeat("ab", 32), State: "paused"})

	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		" cashpilot-repocket repocket running ours",
		"unix://" + colimaSock + " cashpilot-iproyal-2 iproyal exited other",
		"unix://" + colimaSock + " mine traffmonetizer running other",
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
	t.Setenv("DOCKER_HOST", resolved.Host())
	colima := unixDocker(t, filepath.Join(home, ".colima", "default", "docker.sock"))
	here := resolved.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
	there := colima.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := RemoveHostCopy(ctx, colima.Host(), there); err != nil {
		t.Fatal(err)
	}
	if _, ok := colima.Container(there); ok {
		t.Fatal("the copy on colima is still there")
	}
	if _, ok := resolved.Container(here); !ok {
		t.Fatal("the resolved engine's copy went too")
	}
	if err := RemoveHostCopy(ctx, "", here); err != nil {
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
	if err := RemoveHostCopy(ctx, "", here); err != nil {
		t.Fatalf("a copy already gone: %v", err)
	}
}
