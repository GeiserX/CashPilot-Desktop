package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// stallingProvider lists like fakeProvider, except that the calls listed in
// stallOn block until the read deadline expires and return its error, the way a
// Docker list behaves when the daemon hangs.
type stallingProvider struct {
	*fakeProvider
	calls   int
	stallOn map[int]bool
}

func (p *stallingProvider) List(ctx context.Context) ([]runtime.ContainerInfo, error) {
	p.calls++
	if p.stallOn[p.calls] {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return p.fakeProvider.List(ctx)
}

func shortRefreshTimeout(t *testing.T) {
	t.Helper()
	old := refreshTimeout
	refreshTimeout = 50 * time.Millisecond
	t.Cleanup(func() { refreshTimeout = old })
}

func seedRow(t *testing.T, st *store.Store, slug, kind string) {
	t.Helper()
	if err := st.UpsertDeployment(store.Deployment{Slug: slug, ContainerID: slug + "-id", Status: "running", Runtime: kind}); err != nil {
		t.Fatalf("seed %s: %v", slug, err)
	}
}

// A Docker list that times out while the native list succeeds must abort the
// refresh: the Docker rows stay, because a failed read is not "the container is
// gone".
func TestRefreshKeepsRowsWhenDockerListTimesOut(t *testing.T) {
	shortRefreshTimeout(t)
	st := newTestStore(t)
	docker := &stallingProvider{fakeProvider: &fakeProvider{}, stallOn: map[int]bool{1: true}}
	native := &fakeProvider{listResult: []runtime.ContainerInfo{{Slug: "earnapp", ContainerID: "n1", Status: "running", Image: "i"}}}
	m := NewManager(docker, newTestCatalog(t), st)
	m.providers["native-process"] = native
	seedRow(t, st, "storj", "existing-docker")
	seedRow(t, st, "earnapp", "native-process")

	_, err := m.Refresh(context.Background())
	for _, slug := range []string{"storj", "earnapp"} {
		if _, ok, _ := st.GetDeployment(slug); !ok {
			t.Fatalf("row %s was deleted after a failed Docker list", slug)
		}
	}
	if err == nil {
		t.Fatal("Refresh must report the timed-out Docker list")
	}
}

// The second read, taken after the refresh locks a service the first read found,
// follows the same rule.
func TestRefreshKeepsRowsWhenSecondDockerListTimesOut(t *testing.T) {
	shortRefreshTimeout(t)
	st := newTestStore(t)
	docker := &stallingProvider{
		fakeProvider: &fakeProvider{listResult: []runtime.ContainerInfo{{Slug: "fresh", ContainerID: "f1", Status: "running", Image: "i"}}},
		stallOn:      map[int]bool{2: true},
	}
	native := &fakeProvider{listResult: []runtime.ContainerInfo{{Slug: "earnapp", ContainerID: "n1", Status: "running", Image: "i"}}}
	m := NewManager(docker, newTestCatalog(t), st)
	m.providers["native-process"] = native
	seedRow(t, st, "storj", "existing-docker")

	_, err := m.Refresh(context.Background())
	if docker.calls != 2 {
		t.Fatalf("expected the second read to run, got %d Docker lists", docker.calls)
	}
	if _, ok, _ := st.GetDeployment("storj"); !ok {
		t.Fatal("row storj was deleted after the second Docker list failed")
	}
	if err == nil {
		t.Fatal("Refresh must report the timed-out second Docker list")
	}
}

// A Docker list error (not a timeout) beside a working native list is the same
// case.
func TestRefreshKeepsRowsWhenDockerListFails(t *testing.T) {
	st := newTestStore(t)
	docker := &fakeProvider{listErr: errors.New("docker down")}
	native := &fakeProvider{listResult: []runtime.ContainerInfo{{Slug: "earnapp", ContainerID: "n1", Status: "running", Image: "i"}}}
	m := NewManager(docker, newTestCatalog(t), st)
	m.providers["native-process"] = native
	seedRow(t, st, "storj", "existing-docker")

	_, err := m.Refresh(context.Background())
	if _, ok, _ := st.GetDeployment("storj"); !ok {
		t.Fatal("row storj was deleted after a failed Docker list")
	}
	if err == nil {
		t.Fatal("Refresh must report the failed Docker list")
	}
}
