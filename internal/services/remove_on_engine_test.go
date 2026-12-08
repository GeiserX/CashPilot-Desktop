package services

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// onEngineRig is the manager over the real Docker provider, with two fake
// engines: a, where the service's container is and DOCKER_HOST points first,
// and b, an engine DOCKER_HOST can move to.
type onEngineRig struct {
	a, b *harness.Docker
	m    *Manager
	st   *store.Store
	dir  string
	// refA is engine a as a list names it: over tcp, its address and the
	// ID it gives.
	refA allow.EngineRef
}

func newOnEngineRig(t *testing.T) *onEngineRig {
	t.Helper()
	r := &onEngineRig{a: harness.NewDocker(), b: harness.NewDocker()}
	t.Cleanup(r.a.Close)
	t.Cleanup(r.b.Close)
	r.a.SetEngineID("engine-a", false)
	r.b.SetEngineID("engine-b", false)
	for key, value := range map[string]string{"DOCKER_HOST": r.a.Host(), "DOCKER_CONTEXT": "", "DOCKER_TLS_VERIFY": "", "DOCKER_CERT_PATH": "", "DOCKER_API_VERSION": ""} {
		t.Setenv(key, value)
	}
	addr, err := runtime.ResolvedEngine()
	if err != nil {
		t.Fatal(err)
	}
	r.refA = allow.EngineRef{Addr: addr, Daemon: "engine-a"}
	id := r.a.Seed(exampleContainer())
	r.dir, r.st = newTestStoreInDir(t)
	if err := r.st.UpsertDeployment(store.Deployment{Slug: "example", ContainerID: id, Name: "cashpilot-example"}); err != nil {
		t.Fatal(err)
	}
	r.m = NewManager(runtime.NewDockerProvider(), newRemovalCatalog(t), r.st)
	return r
}

// exampleContainer is the service's container as Desktop makes it.
func exampleContainer() harness.Container {
	return harness.Container{Name: "cashpilot-example", Image: "example/image:1.0.0", State: "running",
		Labels: map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: "example"}}
}

// gen is the generation of the service's row, "" without one.
func (r *onEngineRig) gen(t *testing.T) string {
	t.Helper()
	dep, ok, err := r.st.GetDeployment("example")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return ""
	}
	return dep.Generation
}

// redeploy is another Desktop process removing the service and deploying
// it again: a new container under the same name, and a new row.
func (r *onEngineRig) redeploy(t *testing.T) string {
	t.Helper()
	if err := r.st.DeleteDeployment("example"); err != nil {
		t.Error(err)
	}
	id := r.a.Seed(exampleContainer())
	if err := r.st.UpsertDeployment(store.Deployment{Slug: "example", ContainerID: id, Name: "cashpilot-example"}); err != nil {
		t.Error(err)
	}
	return id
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
			err := r.m.RemoveOnEngine(ctx, "example", r.refA, r.gen(t))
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
	// Over tcp only the ID tells the engines at one address apart. Another
	// engine there now, or a ref with no ID to check, fails before any
	// request but /info reaches the engine, and its "no such container"
	// never clears the row.
	for name, c := range map[string]struct {
		id  string
		ref func(r *onEngineRig) allow.EngineRef
	}{
		"another engine at its address": {"engine-b", func(r *onEngineRig) allow.EngineRef { return r.refA }},
		"a ref with no ID":              {"engine-a", func(r *onEngineRig) allow.EngineRef { return allow.EngineRef{Addr: r.refA.Addr} }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newOnEngineRig(t)
			r.a.SetEngineID(c.id, false)
			r.a.ResetCalls()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := r.m.RemoveOnEngine(ctx, "example", c.ref(r), r.gen(t))
			if !errors.Is(err, runtime.ErrEngineChanged) {
				t.Fatalf("RemoveOnEngine = %v, want the engine-changed refusal", err)
			}
			if !r.row(t) || r.removed(t) {
				t.Fatal("an unchecked engine's answer cleared the row")
			}
			if _, ok := r.a.Container("cashpilot-example"); !ok {
				t.Fatal("the container went")
			}
			for _, call := range r.a.Calls() {
				if call != "GET /info" {
					t.Fatalf("the engine at the address was asked %q", r.a.Calls())
				}
			}
		})
	}
	t.Run("on its engine", func(t *testing.T) {
		r := newOnEngineRig(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := r.m.RemoveOnEngine(ctx, "example", r.refA, r.gen(t)); err != nil {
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
		if err := r.m.RemoveOnEngine(ctx, "example", allow.EngineRef{}, r.gen(t)); err != nil {
			t.Fatal(err)
		}
		if r.row(t) {
			t.Fatal("the row stayed")
		}
	})
}

// A removal of a row that is gone, or of another generation, touches
// nothing: no Docker request, no event, no removal mark, and the row and
// the container stay as they are.
func TestRemoveOnEngineLeavesASupersededRow(t *testing.T) {
	for _, c := range []struct {
		name   string
		before func(t *testing.T, r *onEngineRig)
	}{
		{"no row", func(t *testing.T, r *onEngineRig) {
			if err := r.st.DeleteDeployment("example"); err != nil {
				t.Fatal(err)
			}
		}},
		{"another generation", func(t *testing.T, r *onEngineRig) { r.redeploy(t) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newOnEngineRig(t)
			read := r.gen(t)
			c.before(t, r)
			now := r.gen(t)
			r.a.ResetCalls()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := r.m.RemoveOnEngine(ctx, "example", r.refA, read)
			if !errors.Is(err, ErrDeploymentSuperseded) {
				t.Fatalf("RemoveOnEngine = %v, want ErrDeploymentSuperseded", err)
			}
			if calls := r.a.Calls(); len(calls) != 0 {
				t.Fatalf("the engine was asked %q", calls)
			}
			if h := historyOf(t, r.dir, "example"); len(h) != 0 {
				t.Fatalf("events %q", h)
			}
			if r.removed(t) || r.gen(t) != now {
				t.Fatalf("marked %v, row %q (was %q)", r.removed(t), r.gen(t), now)
			}
			if _, ok := r.a.Container("cashpilot-example"); !ok {
				t.Fatal("the container went")
			}
		})
	}
}

// Another process removes the service and deploys it again while a removal
// of the first row runs, after its row read: before the proxied copies, or
// just before the service's own container goes. The removal takes only the
// first container, by its ID, and leaves the new container, the new row,
// and the removal mark alone, with no "removed" event.
func TestRemoveOnEngineKeepsARedeployMadeDuringTheRemoval(t *testing.T) {
	for _, c := range []struct {
		name string
		at   func(r *onEngineRig, old string) []string
	}{
		{"before the proxied copies", func(*onEngineRig, string) []string { return []string{"GET /containers/json"} }},
		// The removal by ID and the one by name.
		{"before the container goes", func(_ *onEngineRig, old string) []string {
			return []string{"DELETE /containers/" + old, "DELETE /containers/cashpilot-example"}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newOnEngineRig(t)
			read := r.gen(t)
			old, _ := r.a.Container("cashpilot-example")
			var redeployed string
			for _, call := range c.at(r, old.ID) {
				r.a.BeforeCall(call, func() {
					if redeployed == "" {
						redeployed = r.redeploy(t)
					}
				})
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := r.m.RemoveOnEngine(ctx, "example", r.refA, read)
			if !errors.Is(err, ErrDeploymentSuperseded) {
				t.Fatalf("RemoveOnEngine = %v, want ErrDeploymentSuperseded", err)
			}
			if redeployed == "" {
				t.Fatal("the redeploy never ran")
			}
			if now, ok := r.a.Container("cashpilot-example"); !ok || now.ID != redeployed || now.State != "running" {
				t.Fatalf("the redeployed container: %+v, %v", now, ok)
			}
			if dep, ok, _ := r.st.GetDeployment("example"); !ok || dep.ContainerID != redeployed || dep.Generation == read {
				t.Fatalf("the redeployed row: %+v, %v", dep, ok)
			}
			if r.removed(t) || slices.ContainsFunc(historyOf(t, r.dir, "example"), func(e string) bool { return strings.HasPrefix(e, "removed:") }) {
				t.Fatalf("marked %v, events %q", r.removed(t), historyOf(t, r.dir, "example"))
			}
		})
	}
}

// The Remove button reads no generation and names no container: it removes
// whatever holds the service's name, with the row whatever it is, and marks
// the service removed, as before. That holds for a row with no container ID,
// a row whose ID is another container's, and no row at all.
func TestRemoveButtonGoesByName(t *testing.T) {
	for _, c := range []struct {
		name string
		row  func(t *testing.T, r *onEngineRig)
	}{
		{"its row", func(*testing.T, *onEngineRig) {}},
		{"a row with no container ID", func(t *testing.T, r *onEngineRig) {
			if err := r.st.UpsertDeployment(store.Deployment{Slug: "example", Name: "cashpilot-example"}); err != nil {
				t.Fatal(err)
			}
		}},
		{"a row naming another container", func(t *testing.T, r *onEngineRig) {
			if err := r.st.UpsertDeployment(store.Deployment{Slug: "example", ContainerID: "elsewhere", Name: "cashpilot-example"}); err != nil {
				t.Fatal(err)
			}
		}},
		{"no row", func(t *testing.T, r *onEngineRig) {
			if err := r.st.DeleteDeployment("example"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newOnEngineRig(t)
			c.row(t, r)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := r.m.Remove(ctx, "example", false, false); err != nil {
				t.Fatal(err)
			}
			if _, ok := r.a.Container("cashpilot-example"); ok || r.row(t) || !r.removed(t) {
				t.Fatalf("container left %v, row %v, marked %v", ok, r.row(t), r.removed(t))
			}
			if h := historyOf(t, r.dir, "example"); !slices.Equal(h, []string{"removed: container removed, stored data kept"}) {
				t.Fatalf("events %q", h)
			}
		})
	}
}

// Another process deploys the service again over its row, as a redeploy, an
// image update or a settings save does: Deploy writes the row it finds,
// without deleting it first. That deploy is a new generation. A removal of
// the generation read before it, whether the deploy came before the removal
// or during it, leaves the new row, the removal mark and the events alone,
// and answers ErrDeploymentSuperseded.
func TestRemoveOnEngineKeepsADeployOverTheRow(t *testing.T) {
	for _, c := range []struct {
		name string
		// at are the calls the deploy runs before; none is before the removal.
		at func(old string) []string
	}{
		{"before the removal", func(string) []string { return nil }},
		{"before the proxied copies", func(string) []string { return []string{"GET /containers/json"} }},
		{"before the container goes", func(old string) []string {
			return []string{"DELETE /containers/" + old, "DELETE /containers/cashpilot-example"}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newOnEngineRig(t)
			read := r.gen(t)
			old, _ := r.a.Container("cashpilot-example")
			// other is the other process: its own manager over the same store.
			other := NewManager(runtime.NewDockerProvider(), newRemovalCatalog(t), r.st)
			deployed := false
			deploy := func() {
				if deployed {
					return
				}
				deployed = true
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				if _, err := other.Deploy(ctx, "example", map[string]string{"TOKEN": "sample-value"}); err != nil {
					t.Errorf("the other process's deploy: %v", err)
				}
			}
			calls := c.at(old.ID)
			if len(calls) == 0 {
				deploy()
			}
			for _, call := range calls {
				r.a.BeforeCall(call, deploy)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := r.m.RemoveOnEngine(ctx, "example", r.refA, read)
			if !deployed {
				t.Fatal("the deploy never ran")
			}
			if !errors.Is(err, ErrDeploymentSuperseded) {
				t.Fatalf("RemoveOnEngine = %v, want ErrDeploymentSuperseded", err)
			}
			dep, ok, _ := r.st.GetDeployment("example")
			if !ok || dep.Generation == read || dep.ContainerID == old.ID {
				t.Fatalf("the deployed row: %+v, %v (generation read %q)", dep, ok, read)
			}
			if now, ok := r.a.Container("cashpilot-example"); !ok || now.ID != dep.ContainerID {
				t.Fatalf("the deployed container: %+v, %v; row names %q", now, ok, dep.ContainerID)
			}
			if r.removed(t) || slices.ContainsFunc(historyOf(t, r.dir, "example"), func(e string) bool { return strings.HasPrefix(e, "removed:") }) {
				t.Fatalf("marked %v, events %q", r.removed(t), historyOf(t, r.dir, "example"))
			}
		})
	}
}

// Another process can deploy the service again the moment the removal
// deletes the row it read: a new row, and its removal mark cleared. The
// trigger below makes exactly those two writes right after the delete. The
// removal then marks nothing: the new deployment stays in use.
func TestRemoveOnEngineNeverMarksADeployMadeAfterTheDelete(t *testing.T) {
	r := newOnEngineRig(t)
	read := r.gen(t)
	raw, err := sql.Open("sqlite", filepath.Join(r.dir, "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	if _, err := raw.Exec(`CREATE TRIGGER other_deploy AFTER DELETE ON deployments WHEN old.slug = 'example' BEGIN
		INSERT INTO deployments(slug, container_id, name, image, status, runtime, created_at, updated_at, generation)
		VALUES('example', 'other', 'cashpilot-example', 'example/image:1.0.0', 'running', 'existing-docker', 'now', 'now', 'g2');
		DELETE FROM removed_services WHERE slug = 'example';
	END`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := r.m.RemoveOnEngine(ctx, "example", r.refA, read); err != nil {
		t.Fatalf("RemoveOnEngine = %v", err)
	}
	if now := r.gen(t); now != "g2" || r.removed(t) {
		t.Fatalf("row %q, marked removed %v", now, r.removed(t))
	}
}

// Another process's deploy made a new container under the service's name,
// and the refresh wrote the new container's ID into the row before that
// deploy wrote its own row. The row then names another container, so it is
// another generation: a removal that read the first row answers
// ErrDeploymentSuperseded and leaves the new container and its row.
func TestRemoveOnEngineLeavesTheContainerARefreshWroteInTheRow(t *testing.T) {
	r := newOnEngineRig(t)
	read := r.gen(t)
	// The new container takes the name, as a remove and a create would.
	other := r.a.Seed(exampleContainer())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := r.m.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	dep, ok, _ := r.st.GetDeployment("example")
	if !ok || dep.ContainerID != other {
		t.Fatalf("the refreshed row: %+v, %v", dep, ok)
	}
	err := r.m.RemoveOnEngine(ctx, "example", r.refA, read)
	if !errors.Is(err, ErrDeploymentSuperseded) {
		t.Fatalf("RemoveOnEngine = %v, want ErrDeploymentSuperseded", err)
	}
	if now, ok := r.a.Container("cashpilot-example"); !ok || now.ID != other {
		t.Fatalf("the new container: %+v, %v", now, ok)
	}
	if !r.row(t) || r.gen(t) != dep.Generation || r.removed(t) {
		t.Fatalf("row %v %q (was %q), marked removed %v", r.row(t), r.gen(t), dep.Generation, r.removed(t))
	}
}
