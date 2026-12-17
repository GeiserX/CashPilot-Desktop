package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// fakeRunFacts lists items and answers inspect per container ID; an ID it does not
// know fails the inspect with a plain error. It counts the inspects in flight.
type fakeRunFacts struct {
	items []container.Summary
	byID  map[string]container.InspectResponse

	mu              sync.Mutex
	asked           []string
	inFlight, peak  int
	inspectDuration time.Duration
}

func (f *fakeRunFacts) ContainerList(context.Context, client.ContainerListOptions) (client.ContainerListResult, error) {
	return client.ContainerListResult{Items: f.items}, nil
}

func (f *fakeRunFacts) ContainerInspect(_ context.Context, id string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	f.mu.Lock()
	f.asked = append(f.asked, id)
	f.inFlight++
	f.peak = max(f.peak, f.inFlight)
	f.mu.Unlock()
	time.Sleep(f.inspectDuration)
	f.mu.Lock()
	f.inFlight--
	f.mu.Unlock()
	got, ok := f.byID[id]
	if !ok {
		return client.ContainerInspectResult{}, errors.New("the daemon did not answer")
	}
	return client.ContainerInspectResult{Container: got}, nil
}

func managed(slug string) map[string]string {
	return map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: slug}
}

func byService(facts []RunFacts) map[string]RunFacts {
	out := map[string]RunFacts{}
	for _, f := range facts {
		out[f.Slug] = f
	}
	return out
}

// The container list says only "running" or "restarting", a snapshot a crash loop
// flips between every second. The inspect says how often the restart policy started
// it again and when this run began and the last one ended. A first copy that is not
// up is reported with the list's word and no inspect; one whose inspect failed is
// left out, so the caller falls back to its row rather than reading zero restarts.
func TestRunFactsReadsFirstCopiesAndLeavesOutWhatItCouldNotRead(t *testing.T) {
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
			"loop": {RestartCount: 10, State: &container.State{Status: container.StateRunning,
				StartedAt: started.Format(time.RFC3339Nano), FinishedAt: finished.Format(time.RFC3339Nano)}},
			"wait": {RestartCount: 3, State: &container.State{Status: container.StateRestarting, ExitCode: 2,
				StartedAt: "0001-01-01T00:00:00Z", FinishedAt: finished.Format(time.RFC3339Nano)}},
		},
	}
	got, err := runFacts(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	by := byService(got)
	if len(got) != 3 {
		t.Fatalf("want the two up first copies it could read and the stopped one, got %+v", got)
	}
	if g := by["urnetwork"]; g.ContainerID != "loop" || g.Status != "running" || g.RestartCount != 10 ||
		!g.StartedAt.Equal(started) || !g.FinishedAt.Equal(finished) {
		t.Errorf("loop: got %+v", g)
	}
	if g := by["honeygain"]; g.Status != "restarting" || g.RestartCount != 3 || !g.StartedAt.IsZero() {
		t.Errorf("wait: got %+v (Docker's zero time must stay zero)", g)
	}
	if g := by["earnapp"]; g.Status != "exited" || g.RestartCount != 0 {
		t.Errorf("stopped: got %+v", g)
	}
	for _, id := range f.asked {
		if id == "stopped" || id == "proxied" || id == "foreign" {
			t.Errorf("%s is not an up first copy of this app; it must not be inspected", id)
		}
	}
}

// One service with a hundred copies is inspected once: copies 2 and up are dropped
// by their labels before any inspect, and the inspects that do run are bounded.
func TestRunFactsFiltersFirstCopiesBeforeItInspects(t *testing.T) {
	f := &fakeRunFacts{byID: map[string]container.InspectResponse{}, inspectDuration: 5 * time.Millisecond}
	for s := range 10 {
		slug := fmt.Sprintf("svc%d", s)
		for n := 1; n <= 10; n++ {
			labels := managed(slug)
			if n > 1 {
				labels[LabelInstance] = fmt.Sprint(n)
			}
			id := fmt.Sprintf("%s-%d", slug, n)
			f.items = append(f.items, container.Summary{ID: id, Names: []string{"/cashpilot-" + id}, State: container.StateRunning, Labels: labels})
			f.byID[id] = container.InspectResponse{State: &container.State{Status: container.StateRunning}}
		}
	}
	got, err := runFacts(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 10 || len(f.asked) != 10 {
		t.Errorf("100 copies of 10 services: want 10 facts from 10 inspects, got %d facts from %d inspects", len(got), len(f.asked))
	}
	for _, id := range f.asked {
		if !strings.HasSuffix(id, "-1") {
			t.Errorf("inspected copy %s, which is not a first copy", id)
		}
	}
	if f.peak > runFactsConcurrency {
		t.Errorf("at most %d inspects at once, saw %d", runFactsConcurrency, f.peak)
	}
}

// podmanInspect is the shape Podman's Docker-compatible API answers an inspect of a
// container its restart policy keeps starting again: "running", never "restarting",
// times with the host's offset and nanoseconds, and a restart count.
const podmanInspect = `{
  "Id": "4f1c0ffee",
  "Created": "2026-12-15T23:40:01.402314188+01:00",
  "State": {"Status": "running", "Running": true, "Paused": false, "Restarting": false, "OOMKilled": false,
    "Dead": false, "Pid": 81234, "ExitCode": 0, "Error": "",
    "StartedAt": "2026-12-15T23:59:58.912345678+01:00", "FinishedAt": "2026-12-15T23:59:58.501112003+01:00"},
  "Name": "/cashpilot-urnetwork",
  "RestartCount": 6
}`

func TestRunFactsReadsAPodmanShapedInspect(t *testing.T) {
	var resp container.InspectResponse
	if err := json.Unmarshal([]byte(podmanInspect), &resp); err != nil {
		t.Fatal(err)
	}
	f := &fakeRunFacts{
		items: []container.Summary{{ID: "4f1c0ffee", Names: []string{"/cashpilot-urnetwork"}, State: container.StateRunning, Labels: managed("urnetwork")}},
		byID:  map[string]container.InspectResponse{"4f1c0ffee": resp},
	}
	got, err := runFacts(context.Background(), f)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
	want := time.Date(2026, 12, 15, 22, 59, 58, 912345678, time.UTC)
	if g := got[0]; g.Status != "running" || g.RestartCount != 6 || !g.StartedAt.Equal(want) || g.FinishedAt.IsZero() {
		t.Errorf("Podman's facts: got %+v, want running, 6 restarts, started %s", g, want)
	}
}

// fakeWindowLogs records the options of a log read.
type fakeWindowLogs struct{ opts []client.ContainerLogsOptions }

func (f *fakeWindowLogs) ContainerLogs(_ context.Context, _ string, o client.ContainerLogsOptions) (client.ContainerLogsResult, error) {
	f.opts = append(f.opts, o)
	return io.NopCloser(strings.NewReader("")), nil
}

// A run window has both bounds, always; a window with either missing, or ending
// before it starts, is not read at all. Tail is applied locally rather than sent
// to Docker so lines written after Until cannot displace the run window.
func TestRunWindowLogsAlwaysBoundsBothEnds(t *testing.T) {
	since := time.Date(2026, 12, 15, 18, 50, 41, 123456789, time.UTC)
	until := since.Add(800 * time.Millisecond)
	f := &fakeWindowLogs{}
	if _, err := runWindowLogs(context.Background(), f, "c1", since, until, 200); err != nil {
		t.Fatal(err)
	}
	if len(f.opts) != 1 || f.opts[0].Since != since.Format(time.RFC3339Nano) || f.opts[0].Until != until.Format(time.RFC3339Nano) || f.opts[0].Tail != "" {
		t.Errorf("got %+v", f.opts)
	}
	for name, w := range map[string][2]time.Time{"no start": {{}, until}, "no end": {since, {}}, "backwards": {until, since}} {
		if _, err := runWindowLogs(context.Background(), f, "c1", w[0], w[1], 200); err == nil {
			t.Errorf("%s: must not be read", name)
		}
	}
	if len(f.opts) != 1 {
		t.Errorf("only the good window is read, got %d reads", len(f.opts))
	}
}

func TestTailLogLinesKeepsOnlyLastLines(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 250; i++ {
		fmt.Fprintf(&b, "line-%03d\n", i)
	}
	got := tailLogLines(b.String(), 200)
	if strings.Contains(got, "line-050\n") || !strings.Contains(got, "line-051\n") || !strings.Contains(got, "line-250\n") {
		t.Errorf("unexpected tail window: len=%d", len(got))
	}
}

func TestStripDockerLogHeadersTruncatedFrameDoesNotPanic(t *testing.T) {
	// Complete frame "ok\n" followed by an 8-byte header with non-zero length
	// cut right after the header (the exact boundary LimitReader can hit).
	complete := []byte{1, 0, 0, 0, 0, 0, 0, 3, 'o', 'k', '\n'}
	danglingHeader := []byte{1, 0, 0, 0, 0, 0, 0, 10}
	if got := stripDockerLogHeaders(append(append([]byte{}, complete...), danglingHeader...)); got != "ok\n" {
		t.Fatalf("dangling header = %q, want %q", got, "ok\\n")
	}
	// Truncated mid-payload keeps the available payload bytes without header bytes.
	partial := []byte{2, 0, 0, 0, 0, 0, 0, 10, 'e', 'r', 'r'}
	if got := stripDockerLogHeaders(append(append([]byte{}, complete...), partial...)); got != "ok\nerr" {
		t.Fatalf("partial payload = %q, want %q", got, "ok\\nerr")
	}
}

func TestRunFactsPreservesStatusWhenDaemonClockAhead(t *testing.T) {
	future := time.Now().Add(5 * time.Second).UTC().Format(time.RFC3339Nano)
	f := &fakeRunFacts{
		items: []container.Summary{{ID: "skew1", Names: []string{"/cashpilot-skew"}, State: container.StateRunning, Labels: managed("skew")}},
		byID: map[string]container.InspectResponse{
			"skew1": {
				ID:           "skew1",
				RestartCount: 4,
				State:        &container.State{Status: container.StateRunning, Running: true, StartedAt: future},
			},
		},
	}
	got, err := runFacts(context.Background(), f)
	if err != nil || len(got) != 1 {
		t.Fatalf("runFacts with ahead daemon clock = %+v, %v; want 1 fact", got, err)
	}
	if got[0].Status != "running" || got[0].RestartCount != 4 || !got[0].ReadAt.Before(got[0].StartedAt) {
		t.Fatalf("skew fact = %+v, want running, 4 restarts, ReadAt < StartedAt", got[0])
	}
}
