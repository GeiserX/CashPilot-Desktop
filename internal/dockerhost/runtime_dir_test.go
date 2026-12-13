package dockerhost

import (
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"testing"
)

// On Linux an unset XDG_RUNTIME_DIR still finds the rootless Docker and Podman
// sockets in /run/user/<uid>, where a login session puts them.
func TestAnUnsetRuntimeDirFallsBackToRunUser(t *testing.T) {
	if goruntime.GOOS != "linux" {
		t.Skip("the /run/user fallback is Linux only")
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	dir := filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
	if got, want := FallbackCandidates(t.TempDir()), filepath.Join(dir, "docker.sock"); !slices.Contains(got, want) {
		t.Fatalf("FallbackCandidates = %v, want it to hold %s", got, want)
	}
	if got, want := PodmanCandidates(), filepath.Join(dir, "podman", "podman.sock"); !slices.Contains(got, want) {
		t.Fatalf("PodmanCandidates = %v, want it to hold %s", got, want)
	}
}
