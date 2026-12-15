package health

import (
	"context"
	"testing"
	"time"
)

// A refresh during a loop wrote "restarting" into the deployment row. The container
// has since recovered: the runtime says it is running, and has been for ten minutes.
// The row is older than that answer and must not keep reporting a loop.
func TestAStaleRestartingRowDoesNotWinOverTheRuntimeNow(t *testing.T) {
	now := time.Now()
	logs := &fakeRunLogs{lastRun: urnetworkRun}
	got := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{{
		Slug: "urnetwork", ContainerState: "restarting", Runtime: "docker", ContainerID: "c1",
		Run: &RunFacts{ContainerID: "c1", Status: "running", StartedAt: now.Add(-10 * time.Minute)},
	}})["urnetwork"]
	if got.State != StateNotChecked {
		t.Errorf("recovered ten minutes ago, whatever the row says: want not-checked, got %+v", got)
	}
}
