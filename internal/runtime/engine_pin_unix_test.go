//go:build !windows

package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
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
	err := p.Remove(OnEngine(ctx, "unix://"+filepath.Join(home, ".rd", "docker.sock")), "repocket", RemoveOptions{Critical: map[string]string{}})
	if !errors.Is(err, ErrEngineChanged) || len(colima.Calls()) != 0 || len(other.Calls()) != 0 {
		t.Fatalf("pinned to another socket: %v; colima asked %q", err, colima.Calls())
	}
	if err := p.Remove(OnEngine(ctx, "unix://"+real), "repocket", RemoveOptions{Critical: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := colima.Container("cashpilot-repocket"); ok {
		t.Fatal("the container is still there")
	}
}
