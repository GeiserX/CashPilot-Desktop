package health

import (
	"context"
	"maps"
	"testing"
	"time"
)

// The restart watch tells the window to redraw while Loops differs from what the
// window last drew (LoopsOf of the verdicts it was handed). So for the same runtime
// answer and the same logs the two must agree, or the watch would redraw every pass
// forever; here for a loop its run explains, one the provider refused (an
// account-disabled card, which is a loop all the same), and one with nothing to
// explain it yet. A service that is not looping is not in either, and Loops reads no
// log of it.
func TestLoopsAgreesWithWhatTheDashboardDraws(t *testing.T) {
	now := time.Now()
	young := func(id string) *RunFacts {
		return &RunFacts{ContainerID: id, Status: "running", RestartCount: 3, StartedAt: now.Add(-2 * time.Second), ReadAt: now}
	}
	logs := &fakeWindowLogs{run: urnetworkRun, fakeRunLogs: fakeRunLogs{lastRun: "user is disabled\n"}}
	services := fakeCatalog{
		"pawns":  withSignals(userDisabled),
		"steady": withSignals(loginFailed),
	}
	deployed := []Deployed{
		{Slug: "urnetwork", ContainerState: "running", Runtime: "docker", ContainerID: "a", Run: young("a")},
		{Slug: "pawns", ContainerState: "running", Runtime: "docker", ContainerID: "b", Run: young("b")},
		{Slug: "steady", ContainerState: "running", Runtime: "docker", ContainerID: "c",
			Run: &RunFacts{ContainerID: "c", Status: "running", RestartCount: 3, StartedAt: now.Add(-time.Hour), ReadAt: now}},
	}
	drawn := LoopsOf(Collect(context.Background(), logs, services, deployed))
	want := map[string]string{"urnetwork": "go.health.running.login", "pawns": userDisabled.Means}
	if !maps.Equal(drawn, want) {
		t.Fatalf("the dashboard's loops: got %v, want %v", drawn, want)
	}

	fresh := &fakeWindowLogs{run: urnetworkRun, fakeRunLogs: fakeRunLogs{lastRun: "user is disabled\n"}}
	watched := Loops(context.Background(), fresh, services, deployed)
	if !maps.Equal(watched, drawn) {
		t.Errorf("the watch's loops %v differ from the dashboard's %v: it would redraw every pass", watched, drawn)
	}
	if len(fresh.got) != 0 {
		t.Errorf("Loops reads no service's log tail, only a loop's run; read %v", fresh.got)
	}

	// Nothing explains it yet: in both, with nothing to say.
	quiet := &fakeWindowLogs{run: "connecting\n"}
	one := deployed[:1]
	if got, want := Loops(context.Background(), quiet, fakeCatalog{}, one), LoopsOf(Collect(context.Background(), quiet, fakeCatalog{}, one)); !maps.Equal(got, want) || got["urnetwork"] != "" || len(got) != 1 {
		t.Errorf("a loop with nothing to explain it: watch %v, dashboard %v", got, want)
	}
}
