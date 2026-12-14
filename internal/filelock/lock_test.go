package filelock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Two holders of the same lock file take turns: the second waits while the first
// holds it, gives up after its wait, and gets it once the first lets go. The two
// opens stand for the window and the helper.
func TestAcquireMakesTheOtherProcessWait(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "heartbeat.lock")
	first, ok := Acquire(t.Context(), path, time.Second)
	if !ok {
		t.Fatal("the first holder did not get the lock")
	}
	began := time.Now()
	if _, ok := Acquire(t.Context(), path, 300*time.Millisecond); ok {
		t.Fatal("a second holder got the lock while the first held it")
	}
	if waited := time.Since(began); waited < 250*time.Millisecond {
		t.Fatalf("the second holder gave up after %v, before its wait", waited)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, ok := Acquire(ctx, path, time.Second); ok {
		t.Fatal("a cancelled wait got the lock while the first held it")
	}

	first()
	second, ok := Acquire(t.Context(), path, time.Second)
	if !ok {
		t.Fatal("the second holder did not get the lock once the first let go")
	}
	second()
}

// TryAcquire never waits: it takes a free lock, and answers ErrBusy for a
// held one. Wait takes the lock once the holder lets go.
func TestTryAcquireAndWait(t *testing.T) {
	path := filepath.Join(t.TempDir(), "locks", "x.lock")
	first, err := TryAcquire(path)
	if err != nil {
		t.Fatalf("a free lock: %v", err)
	}
	if again, err := TryAcquire(path); again != nil || !errors.Is(err, ErrBusy) {
		t.Fatalf("a held lock: taken %v, %v", again != nil, err)
	}
	got := make(chan error)
	go func() {
		release, err := Wait(t.Context(), path)
		if err == nil {
			release()
		}
		got <- err
	}()
	first()
	if err := <-got; err != nil {
		t.Fatalf("the wait: %v", err)
	}
}

// A lock that cannot be made is a failure, never ErrBusy, and Wait answers it
// at once: a lock folder that is a plain file.
func TestALockThatCannotBeMadeFailsAtOnce(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "locks"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "locks", "x.lock")
	if release, err := TryAcquire(path); release != nil || err == nil || errors.Is(err, ErrBusy) {
		t.Fatalf("TryAcquire: taken %v, %v", release != nil, err)
	}
	if release, err := Wait(t.Context(), path); release != nil || err == nil || errors.Is(err, ErrBusy) {
		t.Fatalf("Wait: taken %v, %v", release != nil, err)
	}
}
