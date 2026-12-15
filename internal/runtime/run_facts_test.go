package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// fakeRunFacts lists items and answers inspect per container ID; an ID it does not
// know fails the inspect with a plain error.
type fakeRunFacts struct {
	items []container.Summary
	byID  map[string]container.InspectResponse
	asked []string
}

func (f *fakeRunFacts) ContainerList(context.Context, client.ContainerListOptions) (client.ContainerListResult, error) {
	return client.ContainerListResult{Items: f.items}, nil
}

func (f *fakeRunFacts) ContainerInspect(_ context.Context, id string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	f.asked = append(f.asked, id)
	got, ok := f.byID[id]
	if !ok {
		return client.ContainerInspectResult{}, errors.New("the daemon did not answer")
	}
	return client.ContainerInspectResult{Container: got}, nil
}

func managed(slug string) map[string]string {
	return map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: slug}
}

// The container list says only "running" or "restarting", a snapshot a crash loop
// flips between every second. The inspect says how often the restart policy started
// it again, when this run began and the last one ended, and, while it is restarting,
// how the last run ended. A container whose inspect failed is left out, so the caller
// keeps what it knew rather than reading zero restarts.
func TestRunFactsReadsUpEarnersAndLeavesOutWhatItCouldNotRead(t *testing.T) {
	made := time.Date(2026, 12, 15, 18, 50, 0, 0, time.UTC)
	started := made.Add(68 * time.Second)
	finished := made.Add(66 * time.Second)
	proxied := managed("p")
	proxied[LabelProxy] = "3"
	f := &fakeRunFacts{
		items: []container.Summary{
			{ID: "loop", Names: []string{"/cashpilot-urnetwork"}, State: container.StateRunning, Created: made.Unix(), Labels: managed("urnetwork")},
			{ID: "wait", Names: []string{"/cashpilot-honeygain"}, State: container.StateRestarting, Labels: managed("honeygain")},
			{ID: "stopped", Names: []string{"/cashpilot-earnapp"}, State: container.StateExited, Labels: managed("earnapp")},
			{ID: "unread", Names: []string{"/cashpilot-repocket"}, State: container.StateRunning, Labels: managed("repocket")},
			{ID: "proxied", Names: []string{"/cashpilot-p-proxy-3"}, State: container.StateRunning, Labels: proxied},
			{ID: "foreign", Names: []string{"/someone-else"}, State: container.StateRunning, Labels: map[string]string{LabelService: "x"}},
		},
		byID: map[string]container.InspectResponse{
			"loop": {RestartCount: 10, State: &container.State{Status: container.StateRunning, ExitCode: 0,
				StartedAt: started.Format(time.RFC3339Nano), FinishedAt: finished.Format(time.RFC3339Nano)}},
			"wait": {RestartCount: 3, State: &container.State{Status: container.StateRestarting, ExitCode: 2,
				StartedAt: "0001-01-01T00:00:00Z", FinishedAt: finished.Format(time.RFC3339Nano)}},
		},
	}
	got, err := runFacts(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want the two up earners it could read, got %+v", got)
	}
	if g := got[0]; g.Slug != "urnetwork" || g.ContainerID != "loop" || g.Status != "running" || g.RestartCount != 10 ||
		!g.StartedAt.Equal(started) || !g.FinishedAt.Equal(finished) || !g.Created.Equal(made) || g.Instance != 1 {
		t.Errorf("loop: got %+v", g)
	}
	if g := got[1]; g.Status != "restarting" || g.ExitCode != 2 || g.RestartCount != 3 || !g.StartedAt.IsZero() {
		t.Errorf("wait: got %+v (Docker's zero time must stay zero)", g)
	}
	for _, id := range f.asked {
		if id == "stopped" || id == "proxied" || id == "foreign" {
			t.Errorf("%s is not an up earner of this app; it must not be inspected", id)
		}
	}
}
