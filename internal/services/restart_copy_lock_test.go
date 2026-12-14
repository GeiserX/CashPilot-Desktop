package services

import (
	"context"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// stopHookCopies is a copyFake that runs onStop once, inside the first copy stop.
type stopHookCopies struct {
	*copyFake
	onStop func()
}

func (f *stopHookCopies) StopCopy(ctx context.Context, h slughold.HeldSlug, slug string, n, timeout int) error {
	if hook := f.onStop; hook != nil {
		f.onStop = nil
		hook()
	}
	return f.copyFake.StopCopy(ctx, h, slug, n, timeout)
}

// A restart of copy 2 holds the service's lock from its stop to its start. A
// stop of that copy from another process, which shares only that lock with
// this one, waits for the restart and runs after it: the copy ends stopped.
// With the lock let go between the steps, that stop lands in the gap and the
// restart's start undoes it.
func TestARestartOfACopyDoesNotUndoAStopThatCameBetweenItsSteps(t *testing.T) {
	_, st := newTestStoreInDir(t)
	f := &stopHookCopies{copyFake: newCopyFake()}
	f.listResult = []runtime.ContainerInfo{
		{Slug: "example", Instance: 1, Status: "running"},
		{Slug: "example", Instance: 2, Status: "running"},
	}
	m := NewManager(f, newTestCatalog(t), st)
	ctx := context.Background()
	var otherDone <-chan struct{}
	f.onStop = func() {
		otherDone, _ = runWaiting(t, func() {
			h, release, err := m.lockSlug(ctx, "example")
			if err != nil {
				t.Errorf("the other process's lock: %v", err)
				return
			}
			defer release()
			if err := m.stopCopy(ctx, h, "example", 2); err != nil {
				t.Errorf("the other process's stop: %v", err)
			}
		})
	}
	if err := m.RestartCopy(ctx, "example", 2); err != nil {
		t.Fatalf("RestartCopy: %v", err)
	}
	select {
	case <-otherDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the other process's stop never ran")
	}
	want := []string{"stop 2", "start 2", "stop 2"}
	if len(f.calls) != len(want) {
		t.Fatalf("copy calls = %v, want %v", f.calls, want)
	}
	for i := range want {
		if f.calls[i] != want[i] {
			t.Fatalf("copy calls = %v, want %v: the restart's start undid the other stop", f.calls, want)
		}
	}
}

// A health check read copy 2 before the owner restarted it by hand. The
// owner's restart stops the copy, so the check's automatic restart sees that
// stop and leaves the copy alone instead of restarting it a second time.
func TestAnAutomaticRestartAfterAManualRestartOfACopyLeavesItAlone(t *testing.T) {
	_, st := newTestStoreInDir(t)
	f := newRestartingCopies(copy2Running)
	m := NewManager(f, newTestCatalog(t), st)
	listedAt := time.Now()
	if err := m.RestartCopy(context.Background(), "example", 2); err != nil {
		t.Fatalf("RestartCopy: %v", err)
	}
	if err := m.RestartStuckCopy(context.Background(), "example", 2, 0, listedAt, "stuck"); err != nil {
		t.Fatalf("RestartStuckCopy: %v", err)
	}
	if len(f.restarted) != 0 {
		t.Fatalf("copy restarts after the manual one = %v, want none", f.restarted)
	}
}
