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

	"github.com/moby/moby/client"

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

// onlyOpenCalls fails when d was asked anything but what a session asks
// when it opens: the ping and /info.
func onlyOpenCalls(t *testing.T, d *harness.Docker) {
	t.Helper()
	for _, call := range d.Calls() {
		if call != "HEAD /_ping" && call != "GET /info" {
			t.Fatalf("the engine at the address was asked %q", d.Calls())
		}
	}
}

// A removal on the engine the sweep read fails, and touches neither a
// container nor the deployment row, when the engine Desktop resolves is at
// another address when the removal starts. Another engine's "no such
// container" never clears the row. On the engine it runs on, the removal
// goes as Remove does.
func TestRemoveOnEngineRefusesAnotherEngine(t *testing.T) {
	t.Run("before the removal", func(t *testing.T) {
		r := newOnEngineRig(t)
		moveTo(t, r.b)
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
	// Over tcp only the ID tells the engines at one address apart. Another
	// engine there now fails before any request but _ping and /info reaches
	// it, and a ref with no ID to check fails before anything is sent. Its
	// "no such container" never clears the row.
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
			onlyOpenCalls(t, r.a)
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

// A removal on one engine runs on one session there, opened after the row
// read: when DOCKER_HOST moves to engine b once the session is open, every
// step still goes to engine a on the session's one connection. That holds
// for the proxied copy and its isolated gate, which dropGate removes with
// a context of its own, for copy 2 and for the service's own container. b
// is never asked, and the row goes. An engine at a's address that gives
// another ID is refused after only _ping and /info, and the row stays.
func TestRemoveOnEngineStaysOnEngine(t *testing.T) {
	const tag = "g0sample"
	gate := "cashpilot-tunnel-gate-" + tag
	seed := func(t *testing.T, r *onEngineRig) {
		t.Helper()
		labels := func(extra map[string]string) map[string]string {
			l := map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: "example"}
			for k, v := range extra {
				l[k] = v
			}
			return l
		}
		r.a.Seed(harness.Container{Name: "cashpilot-example-2", Image: "example/image:1.0.0", State: "running", Labels: labels(map[string]string{runtime.LabelInstance: "2"})})
		r.a.Seed(harness.Container{Name: "cashpilot-example-p1", Image: "example/image:1.0.0", State: "running", Labels: labels(map[string]string{runtime.LabelProxy: "1"})})
		r.a.Seed(harness.Container{Name: "cashpilot-tunnel-example-p1", Image: "drumsergio/cashpilot-tunnel:1", State: "running",
			Labels: labels(map[string]string{runtime.LabelProxy: "1", runtime.LabelRole: runtime.RoleTunnel, runtime.LabelGate: tag})})
		r.a.Seed(harness.Container{Name: gate, Image: "drumsergio/cashpilot-tunnel:1", State: "running",
			Labels: map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelGateOf: tag}})
		// The gate's network, made the way the app makes it.
		cli, err := client.New(client.WithHost(r.a.Host()))
		if err != nil {
			t.Fatal(err)
		}
		defer cli.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := cli.NetworkCreate(ctx, gate, client.NetworkCreateOptions{Driver: "macvlan", Labels: map[string]string{runtime.LabelGateOf: tag}}); err != nil {
			t.Fatal(err)
		}
		r.a.ResetCalls()
	}
	t.Run("DOCKER_HOST moved to b after the open", func(t *testing.T) {
		r := newOnEngineRig(t)
		seed(t, r)
		conns := r.a.Conns()
		// The first request after the session opened is the proxied copies' list.
		r.a.BeforeCall("GET /containers/json", func() { moveTo(t, r.b) })
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := r.m.RemoveOnEngine(ctx, "example", r.refA, r.gen(t)); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("DOCKER_HOST") != r.b.Host() {
			t.Fatal("control: DOCKER_HOST never moved")
		}
		if calls := r.b.Calls(); len(calls) != 0 {
			t.Fatalf("b was asked %q", calls)
		}
		if n := r.a.Conns() - conns; n != 1 {
			t.Fatalf("a saw %d connections, want 1", n)
		}
		if names := r.a.Names(); len(names) != 0 {
			t.Fatalf("left on a: %q", names)
		}
		if !slices.ContainsFunc(r.a.Calls(), func(c string) bool { return strings.HasPrefix(c, "DELETE /networks/") }) {
			t.Fatalf("the gate's network was not removed: %q", r.a.Calls())
		}
		if r.row(t) || !r.removed(t) {
			t.Fatalf("row %v, marked %v", r.row(t), r.removed(t))
		}
	})
	t.Run("another ID at a's address", func(t *testing.T) {
		r := newOnEngineRig(t)
		seed(t, r)
		r.a.SetEngineID("engine-b", false)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := r.m.RemoveOnEngine(ctx, "example", r.refA, r.gen(t)); !errors.Is(err, runtime.ErrEngineChanged) {
			t.Fatalf("RemoveOnEngine = %v, want the engine-changed refusal", err)
		}
		onlyOpenCalls(t, r.a)
		if len(r.a.Names()) != 5 || !r.row(t) || r.removed(t) {
			t.Fatalf("containers %q, row %v, marked %v", r.a.Names(), r.row(t), r.removed(t))
		}
	})
}

// Only a service on the Docker provider with a container of its own goes
// to one engine. A service on another runtime, and a routed one, whose copy
// through a proxy is the service, are refused with ErrNotOnEngine before
// any engine is asked, and their rows stay.
func TestRemoveOnEngineRefusesWhatIsNotOnAnEngine(t *testing.T) {
	t.Run("another runtime", func(t *testing.T) {
		r := newOnEngineRig(t)
		r.m = NewManager(&fakeProvider{}, newRemovalCatalog(t), r.st)
		r.a.ResetCalls()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := r.m.RemoveOnEngine(ctx, "example", r.refA, r.gen(t)); !errors.Is(err, ErrNotOnEngine) {
			t.Fatalf("RemoveOnEngine = %v, want ErrNotOnEngine", err)
		}
		if calls := r.a.Calls(); len(calls) != 0 || !r.row(t) || r.removed(t) {
			t.Fatalf("calls %q, row %v, marked %v", calls, r.row(t), r.removed(t))
		}
	})
	t.Run("routed", func(t *testing.T) {
		r := newOnEngineRig(t)
		if err := r.st.DeleteDeployment("example"); err != nil {
			t.Fatal(err)
		}
		id, err := r.st.InsertProxy([]byte(`{"name":"Gate","kind":"socks5","host":"203.0.113.50","port":"1080"}`))
		if err != nil {
			t.Fatal(err)
		}
		if err := r.st.SaveProxiedCopy(id, "example", nil); err != nil {
			t.Fatal(err)
		}
		if _, _, err := r.st.SetRoute("example", id); err != nil {
			t.Fatal(err)
		}
		if _, ok := r.m.Route("example"); !ok {
			t.Fatal("control: the service is not routed")
		}
		r.a.ResetCalls()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := r.m.RemoveOnEngine(ctx, "example", r.refA, ""); !errors.Is(err, ErrNotOnEngine) {
			t.Fatalf("RemoveOnEngine = %v, want ErrNotOnEngine", err)
		}
		if calls := r.a.Calls(); len(calls) != 0 || r.removed(t) {
			t.Fatalf("calls %q, marked %v", calls, r.removed(t))
		}
		if _, ok := r.m.Route("example"); !ok {
			t.Fatal("the route went")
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

// A removal of one generation takes copies 2 and up by the IDs it listed
// right after the row read. Another process that deploys the service again
// during the removal, with a new copy 2 under the old one's name, keeps that
// copy: the removal never takes a container it did not list. Without such a
// deploy, the copy it listed goes. Both on one engine and on whatever engine
// Desktop resolves.
func TestRemoveOnEngineKeepsACopyARedeployMadeDuringTheRemoval(t *testing.T) {
	copy2 := harness.Container{Name: "cashpilot-example-2", Image: "example/image:1.0.0", State: "running",
		Labels: map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: "example", runtime.LabelInstance: "2"}}
	for _, on := range []struct {
		name string
		ref  func(r *onEngineRig) allow.EngineRef
	}{
		{"on one engine", func(r *onEngineRig) allow.EngineRef { return r.refA }},
		{"on the engine Desktop resolves", func(*onEngineRig) allow.EngineRef { return allow.EngineRef{} }},
	} {
		t.Run(on.name+", a redeploy", func(t *testing.T) {
			r := newOnEngineRig(t)
			listed := r.a.Seed(copy2)
			read := r.gen(t)
			var replacement, redeployed string
			// The removal's first look at copy 2, after its list: the other
			// process has replaced it, and the service's row, by then.
			r.a.BeforeCall("GET /containers/cashpilot-example-2/json", func() {
				replacement = r.a.Seed(copy2)
				redeployed = r.redeploy(t)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := r.m.RemoveOnEngine(ctx, "example", on.ref(r), read); !errors.Is(err, ErrDeploymentSuperseded) {
				t.Fatalf("RemoveOnEngine = %v, want ErrDeploymentSuperseded", err)
			}
			if replacement == "" || replacement == listed {
				t.Fatal("control: copy 2 was never replaced")
			}
			if now, ok := r.a.Container("cashpilot-example-2"); !ok || now.ID != replacement || now.State != "running" {
				t.Fatalf("the redeploy's copy 2: %+v, %v; calls %q", now, ok, r.a.Calls())
			}
			if now, ok := r.a.Container("cashpilot-example"); !ok || now.ID != redeployed {
				t.Fatalf("the redeployed container: %+v, %v", now, ok)
			}
			for _, call := range r.a.Calls() {
				if call == "DELETE /containers/"+replacement || call == "DELETE /containers/cashpilot-example-2" || call == "POST /containers/"+replacement+"/stop" || call == "POST /containers/cashpilot-example-2/stop" {
					t.Fatalf("the removal touched the redeploy's copy 2: %q", r.a.Calls())
				}
			}
			if dep, ok, _ := r.st.GetDeployment("example"); !ok || dep.ContainerID != redeployed {
				t.Fatalf("the redeployed row: %+v, %v", dep, ok)
			}
		})
		t.Run(on.name+", no redeploy", func(t *testing.T) {
			r := newOnEngineRig(t)
			listed := r.a.Seed(copy2)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := r.m.RemoveOnEngine(ctx, "example", on.ref(r), r.gen(t)); err != nil {
				t.Fatal(err)
			}
			if names := r.a.Names(); len(names) != 0 {
				t.Fatalf("left: %q", names)
			}
			if !slices.Contains(r.a.Calls(), "DELETE /containers/"+listed) {
				t.Fatalf("copy 2 was not removed by its ID: %q", r.a.Calls())
			}
			if r.row(t) || !r.removed(t) {
				t.Fatalf("row %v, marked %v", r.row(t), r.removed(t))
			}
		})
	}
}
