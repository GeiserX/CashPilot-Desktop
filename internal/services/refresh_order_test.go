package services

import (
	"context"
	"errors"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// A refresh writes rows from a listing taken before, without the deploy lock.
// What changes a row between that listing and the write (a deploy, a removal,
// a sweep) wins: the refresh's write of the row is dropped, and the next
// refresh, whose listing comes after the change, writes what it finds.

// listThen is a provider whose List takes its listing, then runs after once,
// before it returns that listing to the refresh. So after runs once the
// refresh has listed and before it writes anything.
type listThen struct {
	*fakeProvider
	after func()
}

func (p *listThen) List(ctx context.Context) ([]runtime.ContainerInfo, error) {
	infos, err := p.fakeProvider.List(ctx)
	if after := p.after; after != nil {
		p.after = nil
		after()
	}
	return infos, err
}

func exampleIn(container string) runtime.ContainerInfo {
	return runtime.ContainerInfo{Slug: "example", ContainerID: container, Name: "cashpilot-example", Image: "example/image:1.0.0", Status: "running"}
}

func recordExample(t *testing.T, st *store.Store, container string) string {
	t.Helper()
	if err := st.RecordDeployment(store.Deployment{Slug: "example", ContainerID: container, Name: "cashpilot-example", Image: "example/image:1.0.0", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	dep, ok, err := st.GetDeployment("example")
	if err != nil || !ok {
		t.Fatalf("the recorded row: %v, %v", ok, err)
	}
	return dep.Generation
}

func marked(t *testing.T, st *store.Store) bool {
	t.Helper()
	marks, err := st.RemovedSlugs()
	if err != nil {
		t.Fatal(err)
	}
	return marks["example"]
}

// The refresh lists the old container x, a deploy records y, then the
// refresh writes. Its write of x is dropped: the row stays y, of y's
// generation, so the sweep's removal of that generation takes the row and
// marks the service removed.
func TestARefreshListedBeforeADeployNeverWritesOverIt(t *testing.T) {
	st := newTestStore(t)
	recordExample(t, st, "cid-x")
	var genY string
	p := &listThen{fakeProvider: &fakeProvider{listResult: []runtime.ContainerInfo{exampleIn("cid-x")}}}
	p.after = func() { genY = recordExample(t, st, "cid-y") }
	m := NewManager(p, newTestCatalog(t), st)
	ctx := context.Background()
	if _, err := m.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if genY == "" {
		t.Fatal("the deploy never ran")
	}
	dep, ok, err := st.GetDeployment("example")
	if err != nil || !ok || dep.ContainerID != "cid-y" || dep.Generation != genY {
		t.Fatalf("the row after the late refresh: %+v, %v, %v; want cid-y of generation %q", dep, ok, err, genY)
	}
	if err := m.RemoveOnEngine(ctx, "example", allow.EngineRef{}, genY); err != nil {
		t.Fatalf("the sweep's removal of y: %v", err)
	}
	if _, ok, _ := st.GetDeployment("example"); ok {
		t.Fatal("the sweep's removal left the row")
	}
	if !marked(t, st) {
		t.Fatal("the sweep's removal wrote no removal mark")
	}
}

// The refresh lists containers of other services only, a deploy records
// example, then the refresh drops the rows it found nothing of. The row the
// deploy made after the listing stays.
func TestARefreshListedBeforeADeployNeverDeletesIt(t *testing.T) {
	st := newTestStore(t)
	var genY string
	other := runtime.ContainerInfo{Slug: "other", ContainerID: "cid-o", Name: "cashpilot-other", Status: "running"}
	p := &listThen{fakeProvider: &fakeProvider{listResult: []runtime.ContainerInfo{other}}}
	p.after = func() { genY = recordExample(t, st, "cid-y") }
	m := NewManager(p, newTestCatalog(t), st)
	if _, err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	dep, ok, err := st.GetDeployment("example")
	if err != nil || !ok || dep.Generation != genY {
		t.Fatalf("the row the deploy made: %+v, %v, %v; want generation %q", dep, ok, err, genY)
	}
	// Control: a refresh whose listing comes after the deploy, and finds no
	// container of example, drops the row.
	if _, err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.GetDeployment("example"); ok {
		t.Fatal("a current refresh kept a row of no container")
	}
}

// The refresh lists x, the Remove button takes x and its row, then the
// refresh writes. It never brings the row back.
func TestARefreshListedBeforeARemovalNeverBringsTheRowBack(t *testing.T) {
	st := newTestStore(t)
	recordExample(t, st, "cid-x")
	p := &listThen{fakeProvider: &fakeProvider{listResult: []runtime.ContainerInfo{exampleIn("cid-x")}}}
	m := NewManager(p, newTestCatalog(t), st)
	ctx := context.Background()
	removed := false
	p.after = func() {
		if err := m.Remove(ctx, "example", false, false); err != nil {
			t.Error(err)
		}
		removed = true
	}
	if _, err := m.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if !removed {
		t.Fatal("the removal never ran")
	}
	if dep, ok, _ := st.GetDeployment("example"); ok {
		t.Fatalf("the late refresh brought the row back: %+v", dep)
	}
	if !marked(t, st) {
		t.Fatal("the removal mark went")
	}
}

// A refresh whose listing comes after the deploy, and finds another
// container under the slug, writes that container with a new generation. A
// removal of the generation it replaced is refused and leaves the row; a
// removal of the new one takes it.
func TestACurrentRefreshWritesAnotherContainer(t *testing.T) {
	st := newTestStore(t)
	genY := recordExample(t, st, "cid-y")
	m := NewManager(&fakeProvider{listResult: []runtime.ContainerInfo{exampleIn("cid-x")}}, newTestCatalog(t), st)
	ctx := context.Background()
	if _, err := m.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	dep, ok, err := st.GetDeployment("example")
	if err != nil || !ok || dep.ContainerID != "cid-x" || dep.Generation == "" || dep.Generation == genY {
		t.Fatalf("the row after a current refresh: %+v, %v, %v; y's generation %q", dep, ok, err, genY)
	}
	if err := m.RemoveOnEngine(ctx, "example", allow.EngineRef{}, genY); !errors.Is(err, ErrDeploymentSuperseded) {
		t.Fatalf("a removal of the replaced generation = %v, want ErrDeploymentSuperseded", err)
	}
	if now, ok, _ := st.GetDeployment("example"); !ok || now.Generation != dep.Generation || marked(t, st) {
		t.Fatalf("the refused removal touched the row: %+v, %v, marked %v", now, ok, marked(t, st))
	}
	if err := m.RemoveOnEngine(ctx, "example", allow.EngineRef{}, dep.Generation); err != nil {
		t.Fatalf("a removal of the current generation: %v", err)
	}
	if _, ok, _ := st.GetDeployment("example"); ok || !marked(t, st) {
		t.Fatalf("the removal of the current generation: row %v, marked %v", ok, marked(t, st))
	}
}
