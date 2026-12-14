package runtime

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// Item 6. Another Desktop process holds the node's service: its change may be
// the user's Stop, which this reconcile listed too early to see. The fence
// leaves the node down then, and the next reconcile, once the service is
// free, starts it.
func TestTheFenceStartsNoNodeAnotherProcessHolds(t *testing.T) {
	dir := t.TempDir()
	docker, p := gatedDaemon(t, filepath.Join(dir, "stopped"))
	p.SetSlugLocks(slughold.New(filepath.Join(dir, "locks")))
	other := slughold.New(filepath.Join(dir, "locks"))
	docker.SetState("cashpilot-mysterium", "exited")
	_, release, err := other.Lock(context.Background(), "mysterium")
	if err != nil {
		t.Fatal(err)
	}
	p.ReconcileFence(context.Background())
	if got := nodeState(docker); got != "exited" {
		release()
		t.Fatalf("state = %q: the fence started a node another process held", got)
	}
	release()
	p.ReconcileFence(context.Background())
	if got := nodeState(docker); got != "running" {
		t.Fatalf("state = %q once the service was free, want running", got)
	}
}
