package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// fakeRunFacts answers inspect per container ID; an ID it does not know fails.
type fakeRunFacts struct {
	byID  map[string]container.InspectResponse
	asked []string
}

func (f *fakeRunFacts) ContainerInspect(_ context.Context, id string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	f.asked = append(f.asked, id)
	got, ok := f.byID[id]
	if !ok {
		return client.ContainerInspectResult{}, errors.New("no such container")
	}
	return client.ContainerInspectResult{Container: got}, nil
}

// The container list says only "running" or "restarting", a snapshot that a crash
// loop flips between every second. What the runtime remembers about the runs is in
// the inspect: how often its restart policy started it again, how the last run
// ended, and when this one began.
func TestWithRunFactsReadsRestartsAndTheLastExit(t *testing.T) {
	started := time.Date(2026, 12, 15, 18, 51, 8, 0, time.UTC)
	f := &fakeRunFacts{byID: map[string]container.InspectResponse{
		"loop": {RestartCount: 10, State: &container.State{Status: "running", Running: true, ExitCode: 2, StartedAt: started.Format(time.RFC3339Nano)}},
		"wait": {RestartCount: 3, State: &container.State{Status: "restarting", Restarting: true, ExitCode: 1, StartedAt: "0001-01-01T00:00:00Z"}},
	}}
	infos := []ContainerInfo{
		{ContainerID: "loop", Status: "running"},
		{ContainerID: "wait", Status: "restarting"},
		{ContainerID: "stopped", Status: "exited"},
		{ContainerID: "gone", Status: "running"},
	}
	withRunFacts(context.Background(), f, infos)

	if got := infos[0]; got.RestartCount != 10 || got.ExitCode != 2 || !got.StartedAt.Equal(started) {
		t.Errorf("loop: got restarts %d, exit %d, started %v", got.RestartCount, got.ExitCode, got.StartedAt)
	}
	if got := infos[1]; got.RestartCount != 3 || got.ExitCode != 1 || !got.StartedAt.IsZero() {
		t.Errorf("wait: got restarts %d, exit %d, started %v (Docker's zero time must stay zero)", got.RestartCount, got.ExitCode, got.StartedAt)
	}
	if got := infos[3]; got.RestartCount != 0 || got.ExitCode != 0 {
		t.Errorf("a failed inspect must leave the facts unknown (zero), got %+v", got)
	}
	for _, id := range f.asked {
		if id == "stopped" {
			t.Error("a stopped container is not up, so its restarts are not read")
		}
	}
}

func TestToContainerInfoKeepsWhenTheContainerWasMade(t *testing.T) {
	made := time.Date(2026, 12, 15, 18, 50, 0, 0, time.UTC)
	info := toContainerInfo(container.Summary{ID: "c", Created: made.Unix(), State: "running"}, 0, 0)
	if !info.Created.Equal(made) {
		t.Errorf("Created = %v, want %v", info.Created, made)
	}
	if info := toContainerInfo(container.Summary{ID: "c"}, 0, 0); !info.Created.IsZero() {
		t.Errorf("an unknown creation time must stay zero, got %v", info.Created)
	}
}
