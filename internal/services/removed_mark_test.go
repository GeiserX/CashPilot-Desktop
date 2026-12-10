package services

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
)

// The removal mark keeps a removed service out of the reminders while its
// credentials stay (store.MarkRemoved). A real deploy clears it, and nothing else
// that writes a deployment row does.

func exampleRunning() runtime.ContainerInfo {
	return runtime.ContainerInfo{Slug: "example", ContainerID: "cid-1", Name: "cashpilot-example", Image: "example/image:1.0.0", Status: "running"}
}

func TestARemovalIsMarkedAndADeployClearsIt(t *testing.T) {
	st := newTestStore(t)
	m := NewManager(&fakeProvider{deployResult: exampleRunning()}, newTestCatalog(t), st)
	ctx := context.Background()
	if _, err := m.Deploy(ctx, "example", map[string]string{"TOKEN": "abc"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(ctx, "example", false, false); err != nil {
		t.Fatal(err)
	}
	if removed, err := st.RemovedSlugs(); err != nil || !removed["example"] {
		t.Fatalf("removed, not marked: %v, %v", removed, err)
	}
	if _, err := m.Deploy(ctx, "example", map[string]string{"TOKEN": "abc"}); err != nil {
		t.Fatal(err)
	}
	if removed, err := st.RemovedSlugs(); err != nil || removed["example"] {
		t.Fatalf("deployed again, still marked: %v, %v", removed, err)
	}
}

// Refresh writes rows without the deploy lock, from a listing taken before. A row
// it writes for a removed service must not undo the removal.
func TestARefreshNeverClearsTheMark(t *testing.T) {
	st := newTestStore(t)
	if err := st.MarkRemoved("example"); err != nil {
		t.Fatal(err)
	}
	m := NewManager(&fakeProvider{listResult: []runtime.ContainerInfo{exampleRunning()}}, newTestCatalog(t), st)
	if _, err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.GetDeployment("example"); !ok {
		t.Fatal("control: the refresh did write the row")
	}
	if removed, err := st.RemovedSlugs(); err != nil || !removed["example"] {
		t.Fatalf("a refresh cleared the mark: %v, %v", removed, err)
	}
}

// The service is gone when the mark is written, so a mark that cannot be saved is
// an error the user sees, and an event, never hidden.
func TestARemovalWhoseMarkCannotBeSavedSaysSo(t *testing.T) {
	dir, st := newTestStoreInDir(t)
	m := NewManager(&fakeProvider{deployResult: exampleRunning()}, newTestCatalog(t), st)
	ctx := context.Background()
	if _, err := m.Deploy(ctx, "example", map[string]string{"TOKEN": "abc"}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DROP TABLE removed_services`); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(ctx, "example", false, false); err == nil {
		t.Fatal("the mark was not saved and Remove said nothing")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM runtime_events WHERE slug = 'example' AND event = 'remove_mark_error'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("remove_mark_error events: %d, %v", n, err)
	}
}

// A removal that left a copy's volume on disk and could not save its mark reports
// both, so the user still learns which volume stayed.
func TestARemovalWhoseMarkFailsStillNamesTheVolumesLeft(t *testing.T) {
	dir, st := newTestStoreInDir(t)
	fake := newCopyFake()
	m := NewManager(fake, newScalingCatalog(t), st)
	ctx := context.Background()
	if _, err := m.DeployWith(ctx, "scalable", nil, DeployOptions{Instances: intPtr(2)}); err != nil {
		t.Fatalf("DeployWith error: %v", err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DROP TABLE removed_services`); err != nil {
		t.Fatal(err)
	}
	fake.copyErr = &runtime.VolumesLeftError{Volumes: []string{"scalable-data-2"}, Errs: []error{errors.New("in use")}}
	err = m.Remove(ctx, "scalable", true, false)
	var left *runtime.VolumesLeftError
	if !errors.As(err, &left) || left.Volumes[0] != "scalable-data-2" {
		t.Fatalf("Remove = %v, want it to name the volume left on disk", err)
	}
}
