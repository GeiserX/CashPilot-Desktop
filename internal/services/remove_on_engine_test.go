package services

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// onEngineRig is the manager over the real Docker provider, with two fake
// engines: a, where the service's container is and DOCKER_HOST points first,
// and b, an engine DOCKER_HOST can move to.
type onEngineRig struct {
	a, b  *harness.Docker
	m     *Manager
	st    *store.Store
	addrA string
}

func newOnEngineRig(t *testing.T) *onEngineRig {
	t.Helper()
	r := &onEngineRig{a: harness.NewDocker(), b: harness.NewDocker()}
	t.Cleanup(r.a.Close)
	t.Cleanup(r.b.Close)
	for key, value := range map[string]string{"DOCKER_HOST": r.a.Host(), "DOCKER_CONTEXT": "", "DOCKER_TLS_VERIFY": "", "DOCKER_CERT_PATH": "", "DOCKER_API_VERSION": ""} {
		t.Setenv(key, value)
	}
	addr, err := runtime.ResolvedEngine()
	if err != nil {
		t.Fatal(err)
	}
	r.addrA = addr
	r.a.Seed(harness.Container{Name: "cashpilot-example", Image: "example/image:1.0.0", State: "running",
		Labels: map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: "example"}})
	r.st = newTestStore(t)
	if err := r.st.UpsertDeployment(store.Deployment{Slug: "example", Name: "cashpilot-example"}); err != nil {
		t.Fatal(err)
	}
	r.m = NewManager(runtime.NewDockerProvider(), newRemovalCatalog(t), r.st)
	return r
}

// moveTo points DOCKER_HOST at d. t.Setenv in newOnEngineRig restores it.
func moveTo(t *testing.T, d *harness.Docker) {
	t.Helper()
	if err := os.Setenv("DOCKER_HOST", d.Host()); err != nil {
		t.Error(err)
	}
}

func (r *onEngineRig) row(t *testing.T) bool {
	t.Helper()
	deps, err := r.st.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	return len(deps) == 1
}

func (r *onEngineRig) removed(t *testing.T) bool {
	t.Helper()
	marks, err := r.st.RemovedSlugs()
	if err != nil {
		t.Fatal(err)
	}
	return marks["example"]
}

// A removal pinned to the engine the sweep read fails, and touches neither
// a container nor the deployment row, when the engine Desktop resolves is
// another one: before the removal, or once it moved in the middle of it,
// between the proxied copies, the copies and the service's own container.
// Another engine's "no such container" never clears the row. Pinned to the
// engine it runs on, the removal goes as Remove does.
func TestRemoveOnEngineRefusesAnotherEngine(t *testing.T) {
	for _, c := range []struct {
		name string
		move func(t *testing.T, r *onEngineRig)
	}{
		{"before the removal", func(t *testing.T, r *onEngineRig) { moveTo(t, r.b) }},
		{"after the proxied copies", func(t *testing.T, r *onEngineRig) {
			// The first list on a is the proxied copies'.
			r.a.BeforeCall("GET /containers/json", func() { moveTo(t, r.b) })
		}},
		{"after the copies", func(t *testing.T, r *onEngineRig) {
			r.a.BeforeCall("GET /containers/json", func() {
				r.a.BeforeCall("GET /containers/json", func() { moveTo(t, r.b) })
			})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newOnEngineRig(t)
			c.move(t, r)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := r.m.RemoveOnEngine(ctx, "example", r.addrA)
			if !errors.Is(err, runtime.ErrEngineChanged) {
				t.Fatalf("RemoveOnEngine = %v, want the engine-changed refusal", err)
			}
			if !r.row(t) || r.removed(t) {
				t.Fatal("another engine's answer cleared the row")
			}
			if _, ok := r.a.Container("cashpilot-example"); !ok {
				t.Fatal("the container went")
			}
			if calls := r.b.Calls(); len(calls) != 0 {
				t.Fatalf("the other engine was asked %q", calls)
			}
		})
	}
	t.Run("on its engine", func(t *testing.T) {
		r := newOnEngineRig(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := r.m.RemoveOnEngine(ctx, "example", r.addrA); err != nil {
			t.Fatal(err)
		}
		if _, ok := r.a.Container("cashpilot-example"); ok || r.row(t) || !r.removed(t) {
			t.Fatalf("container left %v, row %v, marked %v", ok, r.row(t), r.removed(t))
		}
	})
	// Unpinned, the Remove button's way, the engine Desktop resolves answers:
	// one that holds no container clears the row, as before.
	t.Run("unpinned", func(t *testing.T) {
		r := newOnEngineRig(t)
		moveTo(t, r.b)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := r.m.RemoveOnEngine(ctx, "example", ""); err != nil {
			t.Fatal(err)
		}
		if r.row(t) {
			t.Fatal("the row stayed")
		}
	})
}
