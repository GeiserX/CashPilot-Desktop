//go:build !windows

package filelock

import (
	"errors"
	"path/filepath"
	"syscall"
	"testing"
)

// An error flock gives other than EWOULDBLOCK is a failure: TryAcquire
// answers it, not ErrBusy, and Wait answers it after one try.
func TestAFlockErrorIsNoWait(t *testing.T) {
	calls := 0
	t.Cleanup(SetFlockForTest(func(int, int) error {
		calls++
		return syscall.EIO
	}))
	path := filepath.Join(t.TempDir(), "x.lock")
	if release, err := TryAcquire(path); release != nil || !errors.Is(err, syscall.EIO) {
		t.Fatalf("TryAcquire: taken %v, %v", release != nil, err)
	}
	calls = 0
	if release, err := Wait(t.Context(), path); release != nil || !errors.Is(err, syscall.EIO) || calls != 1 {
		t.Fatalf("Wait: taken %v, %v, after %d tries", release != nil, err, calls)
	}
}
