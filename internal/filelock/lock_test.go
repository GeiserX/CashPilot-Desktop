package filelock

import (
	"context"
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

// TryAcquire never waits: it takes a free lock, and reports a held one as
// busy. A Forever wait takes the lock once the holder lets go.
func TestTryAcquireAndAForeverWait(t *testing.T) {
	path := filepath.Join(t.TempDir(), "locks", "x.lock")
	first, busy := TryAcquire(path)
	if first == nil || busy {
		t.Fatalf("a free lock: %v, busy %v", first != nil, busy)
	}
	if again, busy := TryAcquire(path); again != nil || !busy {
		t.Fatalf("a held lock: taken %v, busy %v", again != nil, busy)
	}
	got := make(chan func())
	go func() {
		release, ok := Acquire(t.Context(), path, Forever)
		if !ok {
			release = nil
		}
		got <- release
	}()
	first()
	second := <-got
	if second == nil {
		t.Fatal("the Forever wait gave up")
	}
	second()
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if release, busy := TryAcquire(filepath.Join(file, "x.lock")); release != nil || busy {
		// A path under a file cannot be opened: neither taken nor busy.
		t.Fatalf("an unopenable lock: taken %v, busy %v", release != nil, busy)
	}
}
