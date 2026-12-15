package services

import (
	"context"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
)

// A container that exits on a wrong login under the restart policy is started again
// by the runtime, not by anyone in this app, so no event was ever written for it and
// its health read "100 · 0 restarts · 0 crashes" while it looped. The runtime counts
// those restarts itself; a refresh turns each new one into the events the health
// score already reads.
func TestRefreshRecordsTheRuntimesOwnRestartsAsHealthEvents(t *testing.T) {
	st := newTestStore(t)
	fake := &fakeProvider{}
	m := NewManager(fake, newTestCatalog(t), st)
	made := time.Now().Add(time.Second) // after the manager began watching

	fake.listResult = []runtime.ContainerInfo{{Slug: "urnetwork", ContainerID: "c1", Status: "running", Image: "i", Created: made, RestartCount: 4, ExitCode: 2}}
	if _, err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	hs := st.HealthScores(7)["urnetwork"]
	if hs.Restarts != 4 || hs.Crashes != 4 {
		t.Fatalf("after 4 restarts that followed exit code 2: got %d restarts, %d crashes; want 4 and 4", hs.Restarts, hs.Crashes)
	}
	if hs.Score >= 50 {
		t.Errorf("a crash loop must not score %d", hs.Score)
	}

	// The next read counts only what is new, and a refresh with nothing new adds nothing.
	fake.listResult[0].RestartCount = 6
	for range 2 {
		if _, err := m.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if hs := st.HealthScores(7)["urnetwork"]; hs.Restarts != 6 || hs.Crashes != 6 {
		t.Fatalf("after 6 restarts: got %d restarts, %d crashes", hs.Restarts, hs.Crashes)
	}

	// The runtime sets its count back to 0 when the container is started by hand; the
	// restarts after that are new.
	fake.listResult[0].RestartCount = 1
	if _, err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if hs := st.HealthScores(7)["urnetwork"]; hs.Restarts != 7 {
		t.Fatalf("after a reset and 1 more restart: got %d restarts, want 7", hs.Restarts)
	}

	if n, started := m.RuntimeRestarts("urnetwork"); n != 1 || !started.IsZero() {
		t.Errorf("RuntimeRestarts = %d, %v; want the runtime's current count 1", n, started)
	}
}

// A restart that ended a clean exit (code 0) is a restart, not a crash. A container
// that existed before the manager began watching keeps the restarts it had then: they
// were counted, or missed, by the run of the app that saw them, and counting them now
// would count them again on every start of the app.
func TestRefreshCountsCleanExitsAndOlderContainersFairly(t *testing.T) {
	st := newTestStore(t)
	fake := &fakeProvider{}
	m := NewManager(fake, newTestCatalog(t), st)
	fake.listResult = []runtime.ContainerInfo{
		{Slug: "clean", ContainerID: "c1", Status: "running", Image: "i", Created: time.Now().Add(time.Second), RestartCount: 2, ExitCode: 0},
		{Slug: "older", ContainerID: "c2", Status: "running", Image: "i", Created: time.Now().Add(-48 * time.Hour), RestartCount: 30, ExitCode: 1},
	}
	if _, err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	scores := st.HealthScores(7)
	if hs := scores["clean"]; hs.Restarts != 2 || hs.Crashes != 0 {
		t.Errorf("clean: got %d restarts, %d crashes; want 2 and 0", hs.Restarts, hs.Crashes)
	}
	if hs := scores["older"]; hs.Restarts != 0 || hs.Crashes != 0 {
		t.Errorf("older: got %d restarts, %d crashes; want none at first sight", hs.Restarts, hs.Crashes)
	}
	fake.listResult[1].RestartCount = 31
	if _, err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if hs := st.HealthScores(7)["older"]; hs.Restarts != 1 || hs.Crashes != 1 {
		t.Errorf("older: got %d restarts, %d crashes after one more; want 1 and 1", hs.Restarts, hs.Crashes)
	}
}
