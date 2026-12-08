//go:build !windows

package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// The names of one socket are one engine: a link to the socket, and the
// socket's path through a linked folder, as /var/run/docker.sock is
// /run/docker.sock on systemd distros. Any other address, and a path that
// does not resolve, stay as they are.
func TestCanonicalEngine(t *testing.T) {
	home := dockerHostEnv(t)
	real := filepath.Join(home, ".colima", "default", "docker.sock")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, ".docker", "run", "docker.sock")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(home, "var-run")
	if err := os.Symlink(filepath.Dir(real), folder); err != nil {
		t.Fatal(err)
	}
	want := CanonicalEngine("unix://" + real)
	for _, addr := range []string{"unix://" + real, "unix://" + link, "unix://" + filepath.Join(folder, "docker.sock")} {
		if got := CanonicalEngine(addr); got != want {
			t.Errorf("%s names %s, want %s", addr, got, want)
		}
	}
	for _, addr := range []string{"tcp://198.51.100.7:2376", "unix://" + filepath.Join(home, "missing.sock"), "", "unix://"} {
		if got := CanonicalEngine(addr); got != addr {
			t.Errorf("%q became %q", addr, got)
		}
	}
}

// A removal pinned to one name of a socket reaches the engine when Desktop
// resolves another name of the same socket. Pinned to another socket, it
// still fails before the request leaves this process.
func TestEnginePinTakesAnotherNameOfItsSocket(t *testing.T) {
	home := dockerHostEnv(t)
	real := filepath.Join(home, ".colima", "default", "docker.sock")
	colima := unixDocker(t, real)
	link := filepath.Join(home, ".docker", "run", "docker.sock")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	other := unixDocker(t, filepath.Join(home, ".rd", "docker.sock"))
	colima.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running",
		Labels: map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "repocket"}})
	t.Setenv("DOCKER_HOST", "unix://"+link)
	p := NewDockerProvider()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	colima.ResetCalls()
	err := p.Remove(OnEngine(ctx, refAt(t, filepath.Join(home, ".rd", "docker.sock"))), "repocket", RemoveOptions{Critical: map[string]string{}})
	if !errors.Is(err, ErrEngineChanged) || len(colima.Calls()) != 0 || len(other.Calls()) != 0 {
		t.Fatalf("pinned to another socket: %v; colima asked %q", err, colima.Calls())
	}
	if err := p.Remove(OnEngine(ctx, refAt(t, link)), "repocket", RemoveOptions{Critical: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := colima.Container("cashpilot-repocket"); ok {
		t.Fatal("the container is still there")
	}
}

// refAt is the engine on the unix socket at path as a list reads it: its
// path after symlinks, and the socket file there.
func refAt(t *testing.T, path string) allow.EngineRef {
	t.Helper()
	addr := CanonicalEngine("unix://" + path)
	s, err := openSocket(strings.TrimPrefix(addr, "unix://"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	return allow.EngineRef{Addr: addr, Socket: s.id}
}

// A removal pinned to the engine a list read on a socket never reaches
// another engine whose socket file is at the same path now: engine A's
// socket moved away and engine B bound the path. The address still matches,
// so only the socket file tells them apart. The removal fails with
// ErrEngineChanged before B is asked anything, and A's container stays; a
// pin with no socket fails the same way. With A's socket back at the path,
// the same pinned removal goes.
func TestEnginePinRefusesAnotherSocketAtItsPath(t *testing.T) {
	home := hostCopyEnv(t)
	path := filepath.Join(home, "run", "docker.sock")
	a := unixDocker(t, path)
	id := a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running", Labels: desktopLabels})
	t.Setenv("DOCKER_HOST", "unix://"+path)
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Copies) != 1 || !scan.Copies[0].Ours {
		t.Fatalf("copies %+v", scan.Copies)
	}
	ref := scan.Copies[0].Ref()
	if err := os.Rename(path, path+".a"); err != nil {
		t.Fatal(err)
	}
	b := unixDocker(t, path)
	p := NewDockerProvider()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	opts := RemoveOptions{ContainerID: id, Critical: map[string]string{}}
	for name, pin := range map[string]allow.EngineRef{"the listed socket": ref, "no socket": {Addr: ref.Addr}} {
		b.ResetCalls()
		err := p.Remove(OnEngine(ctx, pin), "repocket", opts)
		if !errors.Is(err, ErrEngineChanged) {
			t.Fatalf("pinned to %s: %v, want the engine-changed refusal", name, err)
		}
		if calls := b.Calls(); len(calls) != 0 {
			t.Fatalf("pinned to %s: the engine now at the path was asked %q", name, calls)
		}
		if _, ok := a.Container(id); !ok {
			t.Fatalf("pinned to %s: the listed engine's container went", name)
		}
	}
	// A's socket back at the path: the pinned removal reaches A.
	if err := os.Rename(path, path+".b"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".a", path); err != nil {
		t.Fatal(err)
	}
	if err := p.Remove(OnEngine(ctx, ref), "repocket", opts); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Container(id); ok {
		t.Fatal("the container is still there")
	}
}
