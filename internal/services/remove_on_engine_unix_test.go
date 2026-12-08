//go:build !windows

package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/dockerhost"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// A removal pinned to the engine a list read on a socket never takes the
// answer of another engine whose socket file is at the same path now:
// engine a's socket moved away and engine b bound the path. The address
// still matches. The removal fails with runtime.ErrEngineChanged, b is never
// asked, a's container stays, and the deployment row stays with no removal
// mark and no "removed" event. Without the socket check b's "no such
// container" would clear the row as already gone.
func TestRemoveOnEngineRefusesAnotherSocketAtItsPath(t *testing.T) {
	// macOS caps a socket path at 104 bytes and its TempDir is long.
	home, err := os.MkdirTemp("/tmp", "cpro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	path := filepath.Join(home, "docker.sock")
	for key, value := range map[string]string{"HOME": home, "DOCKER_HOST": "unix://" + path, "DOCKER_CONTEXT": "", "DOCKER_CONFIG": "",
		"XDG_RUNTIME_DIR": "", "COLIMA_HOME": "", "DOCKER_TLS_VERIFY": "", "DOCKER_CERT_PATH": "", "DOCKER_API_VERSION": ""} {
		t.Setenv(key, value)
	}
	savedDefault, savedPodman := dockerhost.DefaultSocket, dockerhost.PodmanSocket
	dockerhost.DefaultSocket, dockerhost.PodmanSocket = filepath.Join(home, "no-default.sock"), filepath.Join(home, "no-podman.sock")
	t.Cleanup(func() { dockerhost.DefaultSocket, dockerhost.PodmanSocket = savedDefault, savedPodman })
	a, err := harness.NewDockerUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	id := a.Seed(exampleContainer())
	dir, st := newTestStoreInDir(t)
	if err := st.UpsertDeployment(store.Deployment{Slug: "example", ContainerID: id, Name: "cashpilot-example"}); err != nil {
		t.Fatal(err)
	}
	dep, _, err := st.GetDeployment("example")
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(runtime.NewDockerProvider(), newRemovalCatalog(t), st)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	scan, err := runtime.ListHostCopies(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ref allow.EngineRef
	for _, r := range scan.Read {
		if r.Addr == "unix://"+path {
			ref = r
		}
	}
	if ref.Socket == (allow.SocketID{}) {
		t.Fatalf("the list read %+v, not the socket at %s", scan.Read, path)
	}
	if err := os.Rename(path, path+".a"); err != nil {
		t.Fatal(err)
	}
	b, err := harness.NewDockerUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	err = m.RemoveOnEngine(ctx, "example", ref, dep.Generation)
	if !errors.Is(err, runtime.ErrEngineChanged) {
		t.Fatalf("RemoveOnEngine = %v, want the engine-changed refusal", err)
	}
	if calls := b.Calls(); len(calls) != 0 {
		t.Fatalf("the engine now at the path was asked %q", calls)
	}
	if _, ok := a.Container(id); !ok {
		t.Fatal("the listed engine's container went")
	}
	if now, ok, _ := st.GetDeployment("example"); !ok || now.Generation != dep.Generation {
		t.Fatalf("the row went: %+v, %v", now, ok)
	}
	if marks, _ := st.RemovedSlugs(); marks["example"] {
		t.Fatal("the service was marked removed")
	}
	if h := historyOf(t, dir, "example"); slices.ContainsFunc(h, func(e string) bool { return strings.HasPrefix(e, "removed:") }) {
		t.Fatalf("events %q", h)
	}
}
