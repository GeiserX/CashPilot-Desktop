package services

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// ownedRig is a service deployed at generation g1 on engine a, with what a
// removal of g1 owns: copy 1, copies 2 and 3, a proxied copy through proxy 1
// (its earner and its tunnel) with its record, and copy 4, a leftover of an
// earlier deploy g0. With labelled false every container is unlabelled, as
// an older Desktop made it, and there is no copy 4.
type ownedRig struct {
	*onEngineRig
	labelled bool
	g0, g1   string
	// ids are the containers of g1 (and copy 4 of g0), by name.
	ids map[string]string
}

const (
	earnerName = "cashpilot-example-p1"
	tunnelName = "cashpilot-tunnel-example-p1"
)

// unit is a container of the example service with extra labels, labelled
// with gen when gen is set.
func unit(name, gen string, extra map[string]string) harness.Container {
	labels := map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: "example"}
	for k, v := range extra {
		labels[k] = v
	}
	if gen != "" {
		labels[genLabel] = gen
	}
	return harness.Container{Name: name, Image: "example/image:1.0.0", State: "running", Labels: labels}
}

func copyUnit(n, gen string) harness.Container {
	return unit("cashpilot-example-"+n, gen, map[string]string{runtime.LabelInstance: n})
}

func earnerUnit(gen string) harness.Container {
	return unit(earnerName, gen, map[string]string{runtime.LabelProxy: "1"})
}

func tunnelUnit(gen string) harness.Container {
	return unit(tunnelName, gen, map[string]string{runtime.LabelProxy: "1", runtime.LabelRole: runtime.RoleTunnel})
}

func newOwnedRig(t *testing.T, labelled bool) *ownedRig {
	t.Helper()
	r := &ownedRig{onEngineRig: newOnEngineRig(t), labelled: labelled, ids: map[string]string{}}
	r.g0 = r.gen(t)
	label := func(gen string) string {
		if labelled {
			return gen
		}
		return ""
	}
	// The deploy of g1: copy 1, the row, then its copies.
	id := r.a.Seed(unit("cashpilot-example", "", nil))
	if err := r.st.RecordDeployment(store.Deployment{Slug: "example", ContainerID: id, Name: "cashpilot-example"}); err != nil {
		t.Fatal(err)
	}
	r.g1 = r.gen(t)
	r.ids["cashpilot-example"] = id
	for _, n := range []string{"2", "3"} {
		r.ids["cashpilot-example-"+n] = r.a.Seed(copyUnit(n, label(r.g1)))
	}
	if labelled {
		r.ids["cashpilot-example-4"] = r.a.Seed(copyUnit("4", r.g0))
	}
	saveProxiedRecord(t, r.st, 1, "example", r.g1)
	r.ids[earnerName] = r.a.Seed(earnerUnit(label(r.g1)))
	r.ids[tunnelName] = r.a.Seed(tunnelUnit(label(r.g1)))
	return r
}

// redeploy is another Desktop process deploying the service again, with a
// proxied copy through proxy 1, in the order a deploy makes them: copy 1,
// the row, copies 2 and 3, then the proxied copy's record and its
// containers. Each replaces the one under its name. An older Desktop
// (labelled false) labels nothing. It returns the new containers by name.
func (r *ownedRig) redeploy(t *testing.T) map[string]string {
	t.Helper()
	made := map[string]string{"cashpilot-example": r.a.Seed(unit("cashpilot-example", "", nil))}
	if err := r.st.RecordDeployment(store.Deployment{Slug: "example", ContainerID: made["cashpilot-example"], Name: "cashpilot-example"}); err != nil {
		t.Error(err)
	}
	g2 := r.gen(t)
	label := ""
	if r.labelled {
		label = g2
	}
	for _, n := range []string{"2", "3"} {
		made["cashpilot-example-"+n] = r.a.Seed(copyUnit(n, label))
	}
	saveProxiedRecord(t, r.st, 1, "example", g2)
	made[earnerName] = r.a.Seed(earnerUnit(label))
	made[tunnelName] = r.a.Seed(tunnelUnit(label))
	return made
}

// untouched fails unless every container of made is there, running, and was
// never stopped or removed.
func untouched(t *testing.T, d *harness.Docker, made map[string]string) {
	t.Helper()
	for name, id := range made {
		if now, ok := d.Container(name); !ok || now.ID != id || now.State != "running" {
			t.Errorf("%s: %+v, %v", name, now, ok)
		}
		for _, call := range d.Calls() {
			if call == "DELETE /containers/"+id || call == "POST /containers/"+id+"/stop" || call == "POST /containers/"+id+"/kill" {
				t.Errorf("the removal touched %s of the redeploy: %s", name, call)
			}
		}
	}
}

func proxiedRecords(t *testing.T, st *store.Store) []int64 {
	t.Helper()
	records, err := st.ListProxiedCopies(0)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, c := range records {
		if c.Slug == "example" {
			ids = append(ids, c.ProxyID)
		}
	}
	return ids
}

// redeployPoints are the points of a removal of g1 another process deploys
// the service again at: before each list and before each container goes.
func redeployPoints(r *ownedRig) []struct{ name, call string } {
	return []struct{ name, call string }{
		{"before the copy list", "GET /containers/json"},
		// The second list: armed by the first.
		{"before the proxied list", "second GET /containers/json"},
		{"before the earner goes", "DELETE /containers/" + r.ids[earnerName]},
		{"before the tunnel goes", "DELETE /containers/" + r.ids[tunnelName]},
		{"before copy 2 is looked at", "GET /containers/" + r.ids["cashpilot-example-2"] + "/json"},
		{"before copy 3 goes", "DELETE /containers/" + r.ids["cashpilot-example-3"]},
		{"before copy 1 goes", "DELETE /containers/" + r.ids["cashpilot-example"]},
	}
}

// at arms hook before call; "second <call>" is the second such call.
func at(d *harness.Docker, call string, hook func()) {
	if rest, ok := strings.CutPrefix(call, "second "); ok {
		d.BeforeCall(rest, func() { d.BeforeCall(rest, hook) })
		return
	}
	d.BeforeCall(call, hook)
}

// A removal of generation g1 never takes what another Desktop process's
// redeploy makes, wherever in the removal the redeploy lands: its copy 1,
// copies 2 and 3, its proxied earner and tunnel, its record, and its row
// stay, with no removal mark, and the removal answers
// ErrDeploymentSuperseded. It holds with the revision reads before each step
// turned off: the generation label alone keeps the redeploy's containers,
// and the final transaction its row and record.
func TestRemoveOnEngineKeepsARedeployAtEveryPoint(t *testing.T) {
	for _, recheck := range []bool{true, false} {
		for _, point := range redeployPoints(newOwnedRig(t, true)) {
			name := point.name
			if !recheck {
				name += ", labels alone"
			}
			t.Run(name, func(t *testing.T) {
				r := newOwnedRig(t, true)
				if !recheck {
					withoutRevisionRecheck(t)
				}
				// The points name the first rig's IDs; read them again for this one.
				call := point.call
				for _, p := range redeployPoints(r) {
					if p.name == point.name {
						call = p.call
					}
				}
				var made map[string]string
				at(r.a, call, func() { made = r.redeploy(t) })
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				err := r.m.RemoveOnEngine(ctx, "example", r.refA, r.g1)
				if made == nil {
					t.Fatalf("control: the redeploy never ran; calls %q", r.a.Calls())
				}
				if !errors.Is(err, ErrDeploymentSuperseded) {
					t.Errorf("RemoveOnEngine = %v, want ErrDeploymentSuperseded", err)
				}
				untouched(t, r.a, made)
				if dep, ok, _ := r.st.GetDeployment("example"); !ok || dep.ContainerID != made["cashpilot-example"] || dep.Generation == r.g1 {
					t.Errorf("the redeploy's row: %+v, %v", dep, ok)
				}
				if r.removed(t) {
					t.Error("the service was marked removed")
				}
				if ids := proxiedRecords(t, r.st); !slices.Equal(ids, []int64{1}) {
					t.Errorf("proxied records %v, want the redeploy's [1]", ids)
				}
			})
		}
	}
}

// With nothing in between, a removal of g1 takes everything it owns: copy 1,
// copies 2 and 3, copy 4 an earlier deploy left, the proxied earner and
// tunnel, the proxied record, and the row, with the removal mark. Also when
// an older Desktop made them, unlabelled.
func TestRemoveOnEngineTakesAllItOwns(t *testing.T) {
	for _, labelled := range []bool{true, false} {
		for _, on := range []struct {
			name string
			ref  func(r *ownedRig) allow.EngineRef
		}{
			{"on one engine", func(r *ownedRig) allow.EngineRef { return r.refA }},
			{"on the engine Desktop resolves", func(*ownedRig) allow.EngineRef { return allow.EngineRef{} }},
		} {
			name := on.name
			if !labelled {
				name += ", unlabelled"
			}
			t.Run(name, func(t *testing.T) {
				r := newOwnedRig(t, labelled)
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				if err := r.m.RemoveOnEngine(ctx, "example", on.ref(r), r.g1); err != nil {
					t.Fatal(err)
				}
				if names := r.a.Names(); len(names) != 0 {
					t.Errorf("left: %q", names)
				}
				if r.row(t) || !r.removed(t) {
					t.Errorf("row %v, marked %v", r.row(t), r.removed(t))
				}
				if ids := proxiedRecords(t, r.st); len(ids) != 0 {
					t.Errorf("proxied records %v left", ids)
				}
			})
		}
	}
}

// An older Desktop that deploys the service again in the middle of the
// removal labels nothing. Its unlabelled containers are taken only while the
// row still names g1, read right before each goes, so a redeploy that has
// recorded its row by then keeps them.
func TestRemoveOnEngineKeepsAnOlderDesktopsRedeploy(t *testing.T) {
	for _, point := range []string{"before the copy list", "before the proxied list", "before copy 2 is looked at"} {
		t.Run(point, func(t *testing.T) {
			r := newOwnedRig(t, false)
			withoutRevisionRecheck(t)
			var call string
			for _, p := range redeployPoints(r) {
				if p.name == point {
					call = p.call
				}
			}
			var made map[string]string
			at(r.a, call, func() { made = r.redeploy(t) })
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := r.m.RemoveOnEngine(ctx, "example", r.refA, r.g1)
			if made == nil {
				t.Fatal("control: the redeploy never ran")
			}
			if !errors.Is(err, ErrDeploymentSuperseded) {
				t.Errorf("RemoveOnEngine = %v, want ErrDeploymentSuperseded", err)
			}
			untouched(t, r.a, made)
			if r.removed(t) || !r.row(t) {
				t.Errorf("row %v, marked %v", r.row(t), r.removed(t))
			}
		})
	}
}

// Another process adds a proxied copy through proxy 2 beside g1 itself, after
// the removal read the row: its record moves the revision, so the removal
// keeps the row and both records, and the copy it made after the list
// stays with them. Without that the copy would run on with no record and no
// row.
func TestRemoveOnEngineKeepsAProxiedCopyAddedBesideItsGeneration(t *testing.T) {
	for _, recheck := range []bool{true, false} {
		t.Run(map[bool]string{true: "with the revision reads", false: "the final transaction alone"}[recheck], func(t *testing.T) {
			r := newOwnedRig(t, true)
			if !recheck {
				withoutRevisionRecheck(t)
			}
			var made map[string]string
			r.a.BeforeCall("GET /containers/"+r.ids["cashpilot-example-2"]+"/json", func() {
				saveProxiedRecord(t, r.st, 2, "example", r.g1)
				made = map[string]string{
					"cashpilot-example-p2": r.a.Seed(unit("cashpilot-example-p2", r.g1, map[string]string{runtime.LabelProxy: "2"})),
					"cashpilot-tunnel-example-p2": r.a.Seed(unit("cashpilot-tunnel-example-p2", r.g1,
						map[string]string{runtime.LabelProxy: "2", runtime.LabelRole: runtime.RoleTunnel})),
				}
			})
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := r.m.RemoveOnEngine(ctx, "example", r.refA, r.g1)
			if made == nil {
				t.Fatal("control: the proxied copy was never added")
			}
			if !errors.Is(err, ErrDeploymentSuperseded) {
				t.Errorf("RemoveOnEngine = %v, want ErrDeploymentSuperseded", err)
			}
			untouched(t, r.a, made)
			if !r.row(t) || r.gen(t) != r.g1 || r.removed(t) {
				t.Errorf("row %v %q, marked %v", r.row(t), r.gen(t), r.removed(t))
			}
			if ids := proxiedRecords(t, r.st); !slices.Contains(ids, 2) {
				t.Errorf("proxied records %v, want 2 among them", ids)
			}
		})
	}
}

// A proxied copy beside the service carries the generation of the row it was
// added beside, in the request the runtime labels its containers from and in
// its record. When another process deploys the service again or removes it
// while the copy is added, after the row was read, the copy is refused before
// anything is recorded or made.
func TestDeployProxiedCarriesTheRowsGeneration(t *testing.T) {
	m, p, st := newProxyManager(t)
	ctx := context.Background()
	view, err := m.SaveProxy(ctx, 0, map[string]string{"name": "Gate", "kind": "http", "host": "203.0.113.50", "port": "8080"})
	if err != nil {
		t.Fatal(err)
	}
	deployExample(t, st)
	dep, _, _ := st.GetDeployment("example")
	if _, err := m.DeployProxied(ctx, "example", view.ID); err != nil {
		t.Fatal(err)
	}
	if len(p.deploys) != 1 || p.deploys[0].Generation != dep.Generation || dep.Generation == "" {
		t.Fatalf("requests %+v, want generation %q", p.deploys, dep.Generation)
	}
	if records, _ := st.ListProxiedCopies(view.ID); len(records) != 1 || records[0].Generation != dep.Generation {
		t.Fatalf("records %+v", records)
	}
	other, err := m.SaveProxy(ctx, 0, map[string]string{"name": "Gate 2", "kind": "http", "host": "203.0.113.51", "port": "8080"})
	if err != nil {
		t.Fatal(err)
	}
	// Another process deploys the service again right after the row is read.
	afterDeploymentRead = func(string) {
		if err := st.RecordDeployment(store.Deployment{Slug: "example", Name: "cashpilot-example", Status: "running", Runtime: "existing-docker"}); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterDeploymentRead = func(string) {} })
	if _, err := m.DeployProxied(ctx, "example", other.ID); !errors.Is(err, ErrDeploymentSuperseded) {
		t.Fatalf("DeployProxied = %v, want ErrDeploymentSuperseded", err)
	}
	if len(p.deploys) != 1 {
		t.Fatalf("a refused copy was made: %+v", p.deploys)
	}
	if records, _ := st.ListProxiedCopies(other.ID); len(records) != 0 {
		t.Fatalf("a refused copy was recorded: %+v", records)
	}
}

// A row with no container ID takes copy 1 by its name. Copy 1 goes only when
// the removal owns it: labelled with a generation its row had, or with no
// label while the row still names the generation read. A newer deploy's
// copy 1 under the name, labelled with a generation the removal never read,
// is left running, and so are the row and the service: the removal answers
// ErrDeploymentSuperseded.
func TestRemoveOnEngineTakesCopyOneByNameOnlyWhenItOwnsIt(t *testing.T) {
	for _, c := range []struct {
		name  string
		label func(g1 string) string
		owned bool
	}{
		{"a newer deploy's copy 1", func(string) string { return "g-newer" }, false},
		{"its own copy 1", func(g1 string) string { return g1 }, true},
		{"an unlabelled copy 1", func(string) string { return "" }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newOnEngineRig(t)
			// A row that names no container.
			if err := r.st.RecordDeployment(store.Deployment{Slug: "example", Name: "cashpilot-example"}); err != nil {
				t.Fatal(err)
			}
			g1 := r.gen(t)
			id := r.a.Seed(unit("cashpilot-example", c.label(g1), nil))
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			err := r.m.RemoveOnEngine(ctx, "example", r.refA, g1)
			now, there := r.a.Container("cashpilot-example")
			if !c.owned {
				if !errors.Is(err, ErrDeploymentSuperseded) {
					t.Errorf("RemoveOnEngine = %v, want ErrDeploymentSuperseded", err)
				}
				if !there || now.ID != id || now.State != "running" {
					t.Errorf("the newer copy 1: %+v, %v", now, there)
				}
				for _, call := range r.a.Calls() {
					if call == "DELETE /containers/"+id || call == "POST /containers/"+id+"/stop" || strings.HasPrefix(call, "DELETE /containers/cashpilot-example") || strings.HasPrefix(call, "POST /containers/cashpilot-example/stop") {
						t.Errorf("the removal touched it: %s", call)
					}
				}
				if !r.row(t) || r.gen(t) != g1 || r.removed(t) {
					t.Errorf("row %v %q, marked %v", r.row(t), r.gen(t), r.removed(t))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if there {
				t.Errorf("copy 1 stayed: %+v", now)
			}
			if r.row(t) || !r.removed(t) {
				t.Errorf("row %v, marked %v", r.row(t), r.removed(t))
			}
		})
	}
}
