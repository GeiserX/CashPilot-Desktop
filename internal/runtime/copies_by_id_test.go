package runtime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
)

// desktopUnit is a container of slug as Desktop labels it, with extra labels.
func desktopUnit(name, slug string, extra map[string]string) harness.Container {
	labels := map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: slug}
	for k, v := range extra {
		labels[k] = v
	}
	return harness.Container{Name: name, Image: "example/image:1.0.0", State: "running", Labels: labels}
}

// CopyIDs gives copies 2 and up of the service, Desktop's own, in copy
// order, with each one's generation label. The fake daemon answers every
// managed container whatever the filter asks, as a runtime that ignores a
// filter does, so the check of the labels is what leaves out the service's
// first copy, its proxied copy, another service's copy and a CashPilot web
// worker's copy of the same service.
func TestCopyIDsGivesOnlyDesktopsCopiesOfTheService(t *testing.T) {
	docker := startHarnessDocker(t)
	three := docker.Seed(desktopUnit("cashpilot-x-3", "x", map[string]string{LabelInstance: "3"}))
	two := docker.Seed(desktopUnit("cashpilot-x-2", "x", map[string]string{LabelInstance: "2", LabelGeneration: "g1"}))
	docker.Seed(desktopUnit("cashpilot-x", "x", nil))
	docker.Seed(desktopUnit("cashpilot-x-p1", "x", map[string]string{LabelProxy: "1"}))
	docker.Seed(desktopUnit("cashpilot-y-2", "y", map[string]string{LabelInstance: "2"}))
	docker.Seed(harness.Container{Name: "worker-x-2", Image: "example/image:1.0.0", State: "running",
		Labels: map[string]string{LabelManaged: "true", LabelService: "x", LabelInstance: "2"}})
	for name, p := range map[string]interface {
		CopyIDs(context.Context, string) ([]CopyID, error)
	}{"the provider": NewDockerProvider(), "the bound view": boundOn(t, docker)} {
		got, err := p.CopyIDs(context.Background(), "x")
		if err != nil {
			t.Fatal(err)
		}
		want := []CopyID{{N: 2, ID: two, Generation: "g1"}, {N: 3, ID: three}}
		if !slices.Equal(got, want) {
			t.Errorf("%s: CopyIDs = %+v, want %+v", name, got, want)
		}
	}
}

// boundOn is a provider bound to a client of d.
func boundOn(t *testing.T, d *harness.Docker) Bound {
	t.Helper()
	cli, err := NewDockerClient()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return NewDockerProvider().On(cli)
}

// A copy whose container goes while its removal waits for the stop, which
// can take the copy's whole grace period, is removed all the same: its own
// volume goes, and whatever holds its name by then is left alone.
func TestRemoveCopyByIDTakesACopyThatWentDuringItsStop(t *testing.T) {
	docker := startHarnessDocker(t)
	p := NewDockerProvider()
	ctx := context.Background()
	for n := 1; n <= 2; n++ {
		if _, err := p.Deploy(ctx, DeploySpec{Slug: perCopyService.Slug, Service: perCopyService, Env: map[string]string{"TOKEN": "t"}, Instance: n}, nil); err != nil {
			t.Fatalf("Deploy copy %d: %v", n, err)
		}
	}
	ids, err := p.CopyIDs(ctx, perCopyService.Slug)
	if err != nil || len(ids) != 1 {
		t.Fatalf("control: CopyIDs = %+v, %v", ids, err)
	}
	name := copyName(perCopyService.Slug, 2)
	var other string
	docker.BeforeCall("DELETE /containers/"+ids[0].ID, func() {
		other = docker.Seed(harness.Container{Name: name, Image: "other/image:1.0.0", State: "running"})
	})
	if err := p.RemoveCopyByID(ctx, perCopyService.Slug, 2, ids[0].ID, 5, []string{"percopy-data-2"}); err != nil {
		t.Fatalf("RemoveCopyByID = %v, want the copy that went counted as removed", err)
	}
	if other == "" {
		t.Fatal("control: the copy never went during the removal")
	}
	if now, ok := docker.Container(name); !ok || now.ID != other {
		t.Fatalf("what holds the name now: %+v, %v", now, ok)
	}
	if got := docker.Volumes(); !slices.Equal(got, []string{"percopy-data"}) {
		t.Fatalf("volumes %v, want only copy 1's", got)
	}
}

// RemoveCopyByID takes only the container it is given when that is copy n
// of the service: never copy 1, another copy, another service's copy or a
// web worker's, each refused and left running. An ID with no container is
// no failure: there is nothing to take.
func TestRemoveCopyByIDRefusesWhatIsNotThatCopy(t *testing.T) {
	docker := startHarnessDocker(t)
	p := NewDockerProvider()
	ctx := context.Background()
	first := docker.Seed(desktopUnit("cashpilot-x", "x", nil))
	three := docker.Seed(desktopUnit("cashpilot-x-3", "x", map[string]string{LabelInstance: "3"}))
	other := docker.Seed(desktopUnit("cashpilot-y-2", "y", map[string]string{LabelInstance: "2"}))
	worker := docker.Seed(harness.Container{Name: "worker-x-2", Image: "example/image:1.0.0", State: "running",
		Labels: map[string]string{LabelManaged: "true", LabelService: "x", LabelInstance: "2"}})
	for _, c := range []struct {
		name string
		n    int
		id   string
	}{
		{"copy 1 as copy 1", 1, first},
		{"copy 1 as copy 2", 2, first},
		{"copy 3 as copy 2", 2, three},
		{"another service's copy 2", 2, other},
		{"a web worker's copy 2", 2, worker},
	} {
		if err := p.RemoveCopyByID(ctx, "x", c.n, c.id, 5, nil); err == nil {
			t.Errorf("%s: removed", c.name)
		}
	}
	if names := docker.Names(); len(names) != 4 {
		t.Fatalf("left %q, want all four", names)
	}
	if err := p.RemoveCopyByID(ctx, "x", 2, "no-such-container", 5, nil); err != nil {
		t.Fatalf("a gone ID: %v", err)
	}
	if err := p.RemoveCopyByID(ctx, "x", 3, three, 5, nil); err != nil {
		t.Fatalf("copy 3 as copy 3: %v", err)
	}
	if _, ok := docker.Container("cashpilot-x-3"); ok {
		t.Fatal("copy 3 stayed")
	}
}

// A deploy labels every container it makes with its generation, copy 1 and
// the copies after it; a deploy that names none labels nothing.
func TestDeployLabelsItsGeneration(t *testing.T) {
	docker := startHarnessDocker(t)
	p := NewDockerProvider()
	ctx := context.Background()
	for n := 1; n <= 2; n++ {
		if _, err := p.Deploy(ctx, DeploySpec{Slug: "cmd-example", Service: commandService, Env: map[string]string{"TOKEN": "t"}, Instance: n, Generation: "g1"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"cashpilot-cmd-example", "cashpilot-cmd-example-2"} {
		if c, ok := docker.Container(name); !ok || c.Labels[LabelGeneration] != "g1" {
			t.Errorf("%s: %+v, %v", name, c.Labels, ok)
		}
	}
	if _, err := p.Deploy(ctx, DeploySpec{Slug: "cmd-example", Service: commandService, Env: map[string]string{"TOKEN": "t"}, Instance: 3}, nil); err != nil {
		t.Fatal(err)
	}
	if c, _ := docker.Container("cashpilot-cmd-example-3"); c.Labels[LabelGeneration] != "" {
		t.Errorf("a deploy with no generation labelled %q", c.Labels[LabelGeneration])
	}
}

// A proxied copy's earner and tunnel both carry the generation of the row
// they were added beside, and a removal that does not own that generation
// leaves the pair; one that does takes it, earner first.
func TestAProxiedCopyCarriesItsGeneration(t *testing.T) {
	withTestTunnel(t)
	f := newFakeTunnelDocker()
	ctx := context.Background()
	req := deployRequest()
	req.Generation = "g1"
	if _, err := deployProxied(ctx, f, req); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cashpilot-earner-p3", "cashpilot-tunnel-earner-p3"} {
		c := f.containers[name]
		if c == nil || c.opts.Config.Labels[LabelGeneration] != "g1" {
			t.Fatalf("%s: %+v", name, c)
		}
	}
	owns := func(want string) Owns {
		return func(labels map[string]string) bool { return labels[LabelGeneration] == want }
	}
	if removed, err := removeAllProxied(ctx, f, "earner", owns("g2")); err != nil || len(removed) != 0 {
		t.Fatalf("a removal of another generation took %v, %v", removed, err)
	}
	if f.containers["cashpilot-earner-p3"] == nil || f.containers["cashpilot-tunnel-earner-p3"] == nil {
		t.Fatal("the pair went")
	}
	removed, err := removeAllProxied(ctx, f, "earner", owns("g1"))
	if err != nil || !slices.Equal(removed, []string{"cashpilot-earner-p3", "cashpilot-tunnel-earner-p3"}) {
		t.Fatalf("the owning removal took %v, %v", removed, err)
	}
}

// A removal by name with Owns asks it about what it would take, before it
// stops anything: the container under the name, or the one set aside under
// it when only that is left. One Owns refuses stays running, and Remove
// answers ErrNotOwned. One it accepts goes.
func TestRemoveByNameAsksOwns(t *testing.T) {
	refuse := func(map[string]string) bool { return false }
	accept := func(map[string]string) bool { return true }
	for _, name := range []string{"cashpilot-x", "cashpilot-x" + setAsideSuffix} {
		t.Run(name, func(t *testing.T) {
			docker := startHarnessDocker(t)
			p := NewDockerProvider()
			id := docker.Seed(desktopUnit(name, "x", map[string]string{LabelGeneration: "g-newer"}))
			err := p.Remove(context.Background(), "x", RemoveOptions{Owns: refuse})
			if !errors.Is(err, ErrNotOwned) {
				t.Fatalf("Remove = %v, want ErrNotOwned", err)
			}
			if c, ok := docker.Container(name); !ok || c.ID != id || c.State != "running" {
				t.Fatalf("it went: %+v, %v", c, ok)
			}
			for _, call := range docker.Calls() {
				if strings.HasPrefix(call, "POST") || strings.HasPrefix(call, "DELETE") {
					t.Fatalf("Remove sent %s", call)
				}
			}
			if err := p.Remove(context.Background(), "x", RemoveOptions{Owns: accept}); err != nil {
				t.Fatal(err)
			}
			if _, ok := docker.Container(name); ok {
				t.Fatal("an owned container stayed")
			}
		})
	}
}
