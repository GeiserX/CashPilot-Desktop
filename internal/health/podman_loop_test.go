package health

import (
	"context"
	"testing"
	"time"
)

// Podman's Docker-compatible API never says "restarting": a container its restart
// policy keeps starting again reads "running" (or, for an instant, "exited") with a
// restart count that grows and a run that is always young. That is a loop.
func TestAPodmanShapedLoopIsALoop(t *testing.T) {
	now := time.Now()
	for _, restarts := range []int{2, 7, 140} {
		got := Collect(context.Background(), &fakeWindowLogs{run: "Error: invalid credentials\n"}, fakeCatalog{}, []Deployed{{
			Slug: "urnetwork", ContainerState: "running", Runtime: "docker", ContainerID: "c1",
			Run: &RunFacts{ContainerID: "c1", Status: "running", RestartCount: restarts, StartedAt: now.Add(-1500 * time.Millisecond), ReadAt: now},
		}})["urnetwork"]
		if got.State != StateFailing || !got.Looping {
			t.Errorf("%d restarts, up 1.5 s, never restarting: a loop; got %+v", restarts, got)
		}
	}
}
