package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/health"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// factsProvider is a provider whose run facts a test sets; err fails the whole read.
type factsProvider struct {
	*fakeProvider
	facts []runtime.RunFacts
	err   error
}

func (p *factsProvider) RunFacts(context.Context) ([]runtime.RunFacts, error) {
	if p.err != nil {
		return nil, p.err
	}
	return append([]runtime.RunFacts(nil), p.facts...), nil
}

// watchClock steps the watch's clock by hand.
func watchClock(t *testing.T, start time.Time) func(time.Duration) time.Time {
	t.Helper()
	now := start
	old := restartNow
	restartNow = func() time.Time { return now }
	t.Cleanup(func() { restartNow = old })
	return func(d time.Duration) time.Time { now = now.Add(d); return now }
}

func restartsAndCrashes(st *store.Store, slug string) (int, int) {
	hs := st.HealthScores(7)[slug]
	return hs.Restarts, hs.Crashes
}

// A container that exits on a wrong login under the restart policy is started again
// by the runtime, not by anyone in this app. The watch turns each restart the runtime
// counted into a "restarted" event, and each run it saw end with an error, while
// Docker still held the code, into an "exit_error" crash.
func TestWatchRestartsCountsRestartsAndOnlyTheExitsItSaw(t *testing.T) {
	st := newTestStore(t)
	p := &factsProvider{fakeProvider: &fakeProvider{}}
	m := NewManager(p, newTestCatalog(t), st)
	step := watchClock(t, time.Now())
	made := step(time.Second) // after the manager began watching
	end := func(d time.Duration) time.Time { return made.Add(d) }
	read := func(f runtime.RunFacts) bool {
		f.Slug, f.ContainerID, f.Instance, f.Created = "urnetwork", "c1", 1, made
		p.facts = []runtime.RunFacts{f}
		step(15 * time.Second)
		return m.WatchRestarts(context.Background())
	}

	// Between runs after exit 2: two restarts so far, and the run that just ended crashed.
	if !read(runtime.RunFacts{Status: "restarting", RestartCount: 2, ExitCode: 2, FinishedAt: end(10 * time.Second)}) {
		t.Error("the first read of a loop must tell the window")
	}
	if r, c := restartsAndCrashes(st, "urnetwork"); r != 2 || c != 1 {
		t.Fatalf("after 2 restarts and one exit seen with code 2: got %d restarts, %d crashes; want 2 and 1", r, c)
	}
	// The same exit read again, now running: Docker has set its code to 0. Nothing new.
	if read(runtime.RunFacts{Status: "running", RestartCount: 2, StartedAt: end(12 * time.Second), FinishedAt: end(10 * time.Second)}) {
		t.Error("nothing new and still looping: no redraw")
	}
	if r, c := restartsAndCrashes(st, "urnetwork"); r != 2 || c != 1 {
		t.Fatalf("a read with nothing new added: %d restarts, %d crashes", r, c)
	}
	// Two more restarts while nobody looked, the last ended cleanly: two restarts,
	// no crash, and the unseen one's code is not made up.
	read(runtime.RunFacts{Status: "restarting", RestartCount: 4, ExitCode: 0, FinishedAt: end(40 * time.Second)})
	if r, c := restartsAndCrashes(st, "urnetwork"); r != 4 || c != 1 {
		t.Fatalf("after a clean exit: got %d restarts, %d crashes; want 4 and 1", r, c)
	}
	// Then one with exit 1.
	read(runtime.RunFacts{Status: "restarting", RestartCount: 5, ExitCode: 1, FinishedAt: end(70 * time.Second)})
	if r, c := restartsAndCrashes(st, "urnetwork"); r != 5 || c != 2 {
		t.Fatalf("after exit 1: got %d restarts, %d crashes; want 5 and 2", r, c)
	}
	// Three restarts since the last read, and only the last run's end seen, with code
	// 3: three restarts, one crash. The code of one run is never given to the others.
	read(runtime.RunFacts{Status: "restarting", RestartCount: 8, ExitCode: 3, FinishedAt: end(150 * time.Second)})
	if r, c := restartsAndCrashes(st, "urnetwork"); r != 8 || c != 3 {
		t.Fatalf("after three restarts and one exit seen: got %d restarts, %d crashes; want 8 and 3", r, c)
	}
}

// A read that failed is no answer: 10, then nothing, then 10 again adds nothing. Not
// for a whole provider whose read failed, nor for one container its read left out.
func TestWatchRestartsKeepsTheLastGoodCountThroughAFailedRead(t *testing.T) {
	st := newTestStore(t)
	p := &factsProvider{fakeProvider: &fakeProvider{}}
	m := NewManager(p, newTestCatalog(t), st)
	step := watchClock(t, time.Now())
	made := step(time.Second)
	ten := runtime.RunFacts{Slug: "urnetwork", ContainerID: "c1", Instance: 1, Created: made, Status: "running", RestartCount: 10, StartedAt: made}
	p.facts = []runtime.RunFacts{ten}
	m.WatchRestarts(context.Background())

	p.err = errors.New("the daemon did not answer")
	step(15 * time.Second)
	m.WatchRestarts(context.Background())
	p.err, p.facts = nil, nil // the list worked, the inspect of c1 did not
	step(15 * time.Second)
	m.WatchRestarts(context.Background())
	p.facts = []runtime.RunFacts{ten}
	step(15 * time.Second)
	m.WatchRestarts(context.Background())

	if r, _ := restartsAndCrashes(st, "urnetwork"); r != 10 {
		t.Fatalf("10, unknown, unknown, 10: got %d restarts, want the first 10 only", r)
	}
}

// The baseline outlives the app. Restarts made while it was closed are counted once
// when it opens again, and none it counted before are counted again. A container
// older than any watch keeps its count as the baseline; one made after the last read
// of its service, a redeploy, is new with all its restarts.
func TestWatchRestartsBaselineSurvivesAnAppRestart(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	step := watchClock(t, time.Now())
	p := &factsProvider{fakeProvider: &fakeProvider{}}
	m := NewManager(p, newTestCatalog(t), st)
	made := step(time.Second)
	p.facts = []runtime.RunFacts{
		{Slug: "urnetwork", ContainerID: "c1", Instance: 1, Created: made, Status: "running", RestartCount: 3},
		{Slug: "older", ContainerID: "o1", Instance: 1, Created: made.Add(-48 * time.Hour), Status: "running", RestartCount: 30},
	}
	m.WatchRestarts(context.Background())
	if r, _ := restartsAndCrashes(st, "urnetwork"); r != 3 {
		t.Fatalf("got %d restarts, want 3", r)
	}
	if r, _ := restartsAndCrashes(st, "older"); r != 0 {
		t.Fatalf("a container older than the watch keeps its count as the baseline, got %d", r)
	}

	// The app closes and opens again, an hour later; meanwhile urnetwork restarted 2
	// more times and older once.
	step(time.Hour)
	again := NewManager(p, newTestCatalog(t), st)
	p.facts[0].RestartCount, p.facts[1].RestartCount = 5, 31
	again.WatchRestarts(context.Background())
	if r, _ := restartsAndCrashes(st, "urnetwork"); r != 5 {
		t.Fatalf("after the app restarted: got %d restarts, want 3 + the 2 made while it was closed", r)
	}
	if r, _ := restartsAndCrashes(st, "older"); r != 1 {
		t.Fatalf("older: got %d restarts, want the 1 made while the app was closed", r)
	}

	// A redeploy: a new container, made after the last read, with one restart.
	step(time.Minute)
	p.facts = []runtime.RunFacts{{Slug: "urnetwork", ContainerID: "c2", Instance: 1, Created: restartNow(), Status: "running", RestartCount: 1}}
	step(15 * time.Second)
	again.WatchRestarts(context.Background())
	if r, _ := restartsAndCrashes(st, "urnetwork"); r != 6 {
		t.Fatalf("after a redeploy: got %d restarts, want 5 + 1", r)
	}
}

// What the watch read reaches the loop verdict: one restart is no loop, a second
// within ten minutes with a young run is, and a facts read for a container the row
// no longer names says nothing.
func TestWatchRestartsFeedsTheLoopVerdict(t *testing.T) {
	st := newTestStore(t)
	p := &factsProvider{fakeProvider: &fakeProvider{}}
	m := NewManager(p, newTestCatalog(t), st)
	step := watchClock(t, time.Now())
	made := step(time.Second)
	verdict := func(containerID string) bool {
		return health.Looping(health.Deployed{ContainerState: "running", ContainerID: containerID, Run: m.RunFacts("urnetwork")}, restartNow())
	}
	if m.RunFacts("urnetwork") != nil {
		t.Fatal("no read yet: no facts")
	}
	p.facts = []runtime.RunFacts{{Slug: "urnetwork", ContainerID: "c1", Instance: 1, Created: made, Status: "running", RestartCount: 1, StartedAt: made.Add(time.Second)}}
	m.WatchRestarts(context.Background())
	if verdict("c1") {
		t.Error("one restart is not a loop")
	}
	step(30 * time.Second)
	p.facts[0].RestartCount, p.facts[0].StartedAt = 2, restartNow()
	if !m.WatchRestarts(context.Background()) {
		t.Error("a service starting a loop must tell the window")
	}
	if !verdict("c1") {
		t.Error("two restarts in ten minutes and a run two seconds old is a loop")
	}
	if verdict("c2") {
		t.Error("facts about c1 say nothing about c2")
	}
	// It stays up: past two minutes the loop is over, and the window is told.
	step(3 * time.Minute)
	if !m.WatchRestarts(context.Background()) || verdict("c1") {
		t.Error("a run up for three minutes recovered, and the window must be told")
	}
}
