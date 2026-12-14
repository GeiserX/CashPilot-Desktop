package runtime

import (
	"context"
	"slices"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	cerrdefs "github.com/containerd/errdefs"
)

// A removal that names the container by ID takes that container and no
// other: not the one that holds the service's name now, and not one set
// aside under that name. One of that ID that is gone answers not found.
// Without an ID the removal goes by the name, as the Remove button does.
func TestRemoveByIDTakesOnlyThatContainer(t *testing.T) {
	svc := plainEarner()
	name := containerName(svc.Slug)
	t.Run("the name holds another container", func(t *testing.T) {
		docker, p, _ := rollbackDaemon(t)
		old := deployed(t, docker, p, svc)
		// Another process removed the service and deployed it again.
		if err := p.Remove(context.Background(), slughold.MintForTest(svc.Slug), svc.Slug, RemoveOptions{}); err != nil {
			t.Fatal(err)
		}
		redeploy := deployed(t, docker, p, svc)
		err := p.Remove(context.Background(), slughold.MintForTest(svc.Slug), svc.Slug, RemoveOptions{ContainerID: old.ID})
		if !cerrdefs.IsNotFound(err) {
			t.Fatalf("Remove of a gone ID = %v, want not found", err)
		}
		if c, ok := docker.Container(name); !ok || c.ID != redeploy.ID || c.State != "running" {
			t.Fatalf("the container under the name was touched: %+v, %v", c, ok)
		}
		if err := p.Remove(context.Background(), slughold.MintForTest(svc.Slug), svc.Slug, RemoveOptions{ContainerID: redeploy.ID}); err != nil {
			t.Fatalf("Remove by ID: %v", err)
		}
		sameBox(t, box(docker, svc.Slug), map[string]string{})
	})
	t.Run("set aside", func(t *testing.T) {
		docker, p, _ := rollbackDaemon(t)
		old := leaveOnlySetAside(t, docker, p, svc, 1)
		if err := p.Remove(context.Background(), slughold.MintForTest(svc.Slug), svc.Slug, RemoveOptions{ContainerID: old.ID}); err != nil {
			t.Fatalf("Remove by ID: %v", err)
		}
		sameBox(t, box(docker, svc.Slug), map[string]string{})
		if !slices.Contains(docker.Volumes(), "cashpilot-orderly-data") {
			t.Fatalf("a remove that keeps the data took the volume: %v", docker.Volumes())
		}
	})
	t.Run("by name", func(t *testing.T) {
		docker, p, _ := rollbackDaemon(t)
		deployed(t, docker, p, svc)
		if err := p.Remove(context.Background(), slughold.MintForTest(svc.Slug), svc.Slug, RemoveOptions{}); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		sameBox(t, box(docker, svc.Slug), map[string]string{})
	})
}
