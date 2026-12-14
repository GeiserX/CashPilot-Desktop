package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// A cleanup a refused deploy still runs (here the removal of the container
// Docker would not start) ignores the caller's cancel, but ends at its own
// bound: a daemon that never answers it cannot keep the deploy, and with it
// the service's lock, for ever.
func TestACleanupTheDaemonNeverAnswersEndsAtItsBound(t *testing.T) {
	docker, p, _ := rollbackDaemon(t)
	svc := plainEarner()
	node := containerName(svc.Slug)
	old := cleanupSlack
	cleanupSlack = 200 * time.Millisecond
	t.Cleanup(func() { cleanupSlack = old })

	docker.FailStartOfNext(node, portRefusal)
	reached, unblock := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	docker.BeforeCall("DELETE /containers/"+node+"/", func() {
		close(reached)
		<-unblock
	})
	done := make(chan error, 1)
	go func() {
		_, err := p.Deploy(context.Background(), slughold.MintForTest(svc.Slug), DeploySpec{Slug: svc.Slug, Service: svc}, nil)
		done <- err
	}()
	select {
	case err := <-done:
		select {
		case <-reached:
		default:
			t.Fatalf("the deploy returned (%v) without trying to remove the refused container", err)
		}
		if err == nil {
			t.Fatal("a deploy whose start Docker refused succeeded")
		}
	case <-time.After(10 * time.Second): // a watchdog only
		t.Fatal("the deploy still waits on a removal the daemon never answers")
	}
}
