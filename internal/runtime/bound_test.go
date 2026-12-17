package runtime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// openCalls are the only requests a session sends before an act: the ping
// that negotiates the API version and the two reads of /info.
func onlyOpenCalls(t *testing.T, d *harness.Docker, what string) {
	t.Helper()
	for _, c := range d.Calls() {
		if c != "HEAD /_ping" && c != "GET /info" {
			t.Fatalf("%s: the engine was asked %q", what, d.Calls())
		}
	}
}

// Every step of the removal path on the provider bound to a session on
// engine A (OpenEngine, On) stays on A once DOCKER_HOST names engine B: the
// copies, a copy, the proxied copies and the service itself. B is never
// asked, and A gets every request on the one connection the session
// opened. The provider's own methods, unbound, reach the engine DOCKER_HOST
// names, as before.
func TestBoundStaysOnItsEngine(t *testing.T) {
	a := startHarnessDocker(t)
	a.SetEngineID("engine-a", false)
	b := harness.NewDocker()
	t.Cleanup(b.Close)
	b.SetEngineID("engine-b", false)
	t.Setenv("DOCKER_CONTEXT", "")
	addrA, err := ResolvedEngine()
	if err != nil {
		t.Fatal(err)
	}
	labels := func(n string) map[string]string {
		l := map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "repocket"}
		if n != "" {
			l[LabelInstance] = n
		}
		return l
	}
	a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running", Labels: labels("")})
	a.Seed(harness.Container{Name: "cashpilot-repocket-2", Image: "repocket/repocket:1", State: "running", Labels: labels("2")})
	proxied := labels("")
	proxied[LabelProxy] = "1"
	a.Seed(harness.Container{Name: "cashpilot-repocket-p1", Image: "repocket/repocket:1", State: "running", Labels: proxied})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := OpenEngine(ctx, allow.EngineRef{Addr: addrA, Daemon: "engine-a"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t.Setenv("DOCKER_HOST", b.Host())
	p := NewDockerProvider()
	on := p.On(s.Client())
	if copies, err := on.Copies(ctx, "repocket"); err != nil || !slices.Equal(copies, []int{2}) {
		t.Fatalf("Copies = %v, %v", copies, err)
	}
	if err := on.RemoveCopy(ctx, slughold.MintForTest("repocket"), "repocket", 2, 1, nil); err != nil {
		t.Fatal(err)
	}
	if removed, err := on.RemoveAllProxied(ctx, slughold.MintForTest("repocket"), "repocket"); err != nil || !slices.Equal(removed, []string{"cashpilot-repocket-p1"}) {
		t.Fatalf("RemoveAllProxied = %q, %v", removed, err)
	}
	if err := on.Remove(ctx, slughold.MintForTest("repocket"), "repocket", RemoveOptions{Critical: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if names := a.Names(); len(names) != 0 {
		t.Fatalf("left on A: %q", names)
	}
	if calls := b.Calls(); len(calls) != 0 {
		t.Fatalf("the other engine was asked %q", calls)
	}
	if n := a.Conns(); n != 1 {
		t.Fatalf("A saw %d connections, want 1", n)
	}
	// Unbound, the provider reaches the engine DOCKER_HOST names.
	if _, err := p.Copies(ctx, "repocket"); err != nil {
		t.Fatal(err)
	}
	if len(b.Calls()) == 0 {
		t.Fatal("unbound, the call never reached the engine DOCKER_HOST names")
	}
}

// OpenEngine opens a session only on the engine a list read. Over tcp only
// the ID tells two engines at one address apart: another ID there is
// refused with ErrEngineChanged after nothing but _ping and /info, and a
// ref with no ID names nothing to check, so it is refused with nothing sent.
// Another address than the one Desktop resolves is refused before anything
// is dialled.
func TestOpenEngineRefusals(t *testing.T) {
	d := startHarnessDocker(t)
	t.Setenv("DOCKER_CONTEXT", "")
	d.SetEngineID("engine-b", false)
	addr, err := ResolvedEngine()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for name, c := range map[string]struct {
		ref   allow.EngineRef
		calls bool
	}{
		"another engine at the address": {allow.EngineRef{Addr: addr, Daemon: "engine-a"}, true},
		"a ref with no ID":              {allow.EngineRef{Addr: addr}, false},
		"another address":               {allow.EngineRef{Addr: "tcp://203.0.113.7:2375", Daemon: "engine-b"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			d.ResetCalls()
			s, err := OpenEngine(ctx, c.ref)
			if !errors.Is(err, ErrEngineChanged) {
				if s != nil {
					s.Close()
				}
				t.Fatalf("OpenEngine(%+v) = %v, want the engine-changed refusal", c.ref, err)
			}
			onlyOpenCalls(t, d, name)
			if !c.calls && len(d.Calls()) != 0 {
				t.Fatalf("the engine was asked %q", d.Calls())
			}
		})
	}
	// The engine's own ID: the session opens, and its client reaches it.
	s, err := OpenEngine(ctx, allow.EngineRef{Addr: addr, Daemon: "engine-b"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Ref().Daemon != "engine-b" || !strings.HasPrefix(s.Ref().Addr, "tcp://") {
		t.Fatalf("the session read %+v", s.Ref())
	}
}

// Bound.VolumesOnComputer, Bound.ContainerCLI, and Bound.EngineLabel stay on the
// engine OpenBound opened even after DOCKER_HOST switches to a second engine.
func TestBoundInspectionStaysOnItsEngine(t *testing.T) {
	a := startHarnessDocker(t)
	b := harness.NewDocker()
	t.Cleanup(b.Close)
	t.Setenv("DOCKER_CONTEXT", "ctx-a")
	a.Seed(harness.Container{
		Name:   "cashpilot-repocket",
		Image:  "repocket/repocket:1",
		State:  "running",
		Mounts: []harness.Mount{{Source: "kept-vol", Target: "/data"}},
	})
	p := NewDockerProvider()
	bound, closeBound, err := p.OpenBound()
	if err != nil {
		t.Fatalf("OpenBound: %v", err)
	}
	defer closeBound()

	// Switch DOCKER_HOST to engine B before inspecting volumes/CLI on bound.
	t.Setenv("DOCKER_HOST", b.Host())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if label := bound.EngineLabel(); !strings.Contains(label, a.Host()) {
		t.Fatalf("EngineLabel = %q, want host %s", label, a.Host())
	}
	if cli := bound.ContainerCLI(ctx); cli != "docker" {
		t.Fatalf("ContainerCLI = %q, want docker", cli)
	}
	present, err := bound.VolumesOnComputer(ctx, []string{"kept-vol", "kept-vol", "missing-vol"})
	if err != nil || !slices.Equal(present, []string{"kept-vol"}) {
		t.Fatalf("VolumesOnComputer = %v, %v; want [kept-vol]", present, err)
	}
	if calls := b.Calls(); len(calls) != 0 {
		t.Fatalf("engine B was asked %q after bound open", calls)
	}
	a.SetPodman(true)
	if cli := bound.ContainerCLI(ctx); cli != "podman" {
		t.Fatalf("ContainerCLI on podman = %q, want podman", cli)
	}
	a.FailVersion(true)
	if cli := bound.ContainerCLI(ctx); cli != "" {
		t.Fatalf("ContainerCLI on failing version = %q, want empty", cli)
	}
	// Unbound wrapper calls hit engine B (DOCKER_HOST).
	if _, err := p.VolumesOnComputer(ctx, []string{"kept-vol"}); err != nil {
		t.Fatalf("unbound VolumesOnComputer: %v", err)
	}
	if cli := p.ContainerCLI(ctx); cli != "docker" {
		t.Fatalf("unbound ContainerCLI = %q, want docker", cli)
	}
	if got := formatEngineLabel("ctx-a", "unix:///a.sock"); got != "ctx-a (unix:///a.sock)" {
		t.Fatalf("formatEngineLabel(both) = %q", got)
	}
	if got := formatEngineLabel("", "unix:///a.sock"); got != "unix:///a.sock" {
		t.Fatalf("formatEngineLabel(host) = %q", got)
	}
	if got := formatEngineLabel("only-ctx", ""); got != "only-ctx" {
		t.Fatalf("formatEngineLabel(ctx) = %q", got)
	}
	if got := formatEngineLabel("", ""); got != "" {
		t.Fatalf("formatEngineLabel(empty) = %q", got)
	}
	_ = engineLabelFor(nil)
}
