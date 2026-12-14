package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

func catchNotHeld(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(error); ok {
				err = e
				return
			}
			panic(r)
		}
	}()
	return fn()
}

func badHeldSlugs(t *testing.T, slug string) []struct {
	name string
	h    slughold.HeldSlug
} {
	t.Helper()
	l := slughold.New("")
	released, rel, err := l.Lock(context.Background(), slug)
	if err != nil {
		t.Fatalf("Lock(%s): %v", slug, err)
	}
	rel()
	return []struct {
		name string
		h    slughold.HeldSlug
	}{
		{name: "zero", h: slughold.HeldSlug{}},
		{name: "wrong-slug", h: slughold.MintForTest("other-service")},
		{name: "released", h: released},
	}
}

func seedRepocketContainers(d *harness.Docker) {
	base := map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "repocket"}
	d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running", Labels: base})
	copy2 := map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "repocket", LabelInstance: "2"}
	d.Seed(harness.Container{Name: "cashpilot-repocket-2", Image: "repocket/repocket:1", State: "running", Labels: copy2})
	p1 := map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "repocket", LabelProxy: "1"}
	d.Seed(harness.Container{Name: "cashpilot-repocket-p1", Image: "repocket/repocket:1", State: "running", Labels: p1})
	t1 := map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "repocket", LabelProxy: "1", LabelRole: RoleTunnel}
	d.Seed(harness.Container{Name: "cashpilot-repocket-p1-tunnel", Image: "qmcgaw/gluetun:v3", State: "running", Labels: t1})
}

// Every DockerProvider mutating method refuses a zero, wrong-slug, or released
// HeldSlug with slughold.ErrNotHeld before sending a single Docker request.
func TestDockerProviderRefusesInvalidHeldSlug(t *testing.T) {
	slughold.ReturnRefusalsForTest(t)
	d := startHarnessDocker(t)
	seedRepocketContainers(d)
	p := NewDockerProvider()
	ctx := context.Background()
	svc := catalog.Service{Slug: "repocket", Name: "Repocket", Docker: catalog.DockerConfig{Image: "repocket/repocket:1"}}
	holdCalled := false

	ops := []struct {
		name string
		call func(h slughold.HeldSlug) error
	}{
		// runtime.go
		{name: "Deploy", call: func(h slughold.HeldSlug) error {
			_, err := p.Deploy(ctx, h, DeploySpec{Slug: "repocket", Service: svc}, nil)
			return err
		}},
		{name: "Stop", call: func(h slughold.HeldSlug) error { return p.Stop(ctx, h, "repocket", 1) }},
		{name: "Start", call: func(h slughold.HeldSlug) error { return p.Start(ctx, h, "repocket") }},
		{name: "Restart", call: func(h slughold.HeldSlug) error { return p.Restart(ctx, h, "repocket", 1) }},
		{name: "Remove", call: func(h slughold.HeldSlug) error { return p.Remove(ctx, h, "repocket", RemoveOptions{}) }},
		// copies.go
		{name: "StopCopy", call: func(h slughold.HeldSlug) error { return p.StopCopy(ctx, h, "repocket", 2, 1) }},
		{name: "StartCopy", call: func(h slughold.HeldSlug) error { return p.StartCopy(ctx, h, "repocket", 2) }},
		{name: "RestartCopy", call: func(h slughold.HeldSlug) error { return p.RestartCopy(ctx, h, "repocket", 2, 1) }},
		{name: "RemoveCopy", call: func(h slughold.HeldSlug) error { return p.RemoveCopy(ctx, h, "repocket", 2, 1, nil) }},
		// proxied.go
		{name: "DeployProxied", call: func(h slughold.HeldSlug) error {
			_, err := p.DeployProxied(ctx, h, ProxiedDeploy{Slug: "repocket", ProxyID: 1, Service: svc})
			return err
		}},
		{name: "StopProxied", call: func(h slughold.HeldSlug) error {
			_, err := p.StopProxied(ctx, h, "repocket", 1, 1)
			return err
		}},
		{name: "StartProxied", call: func(h slughold.HeldSlug) error {
			_, err := p.StartProxied(ctx, h, "repocket", 1, 1, ProxySpec{}, "", false)
			return err
		}},
		{name: "RestartProxied", call: func(h slughold.HeldSlug) error {
			return p.RestartProxied(ctx, h, "repocket", 1, 1)
		}},
		{name: "RemoveProxied", call: func(h slughold.HeldSlug) error {
			_, err := p.RemoveProxied(ctx, h, "repocket", 1, 1)
			return err
		}},
		{name: "RemoveAllProxied", call: func(h slughold.HeldSlug) error {
			_, err := p.RemoveAllProxied(ctx, h, "repocket")
			return err
		}},
		// restore.go
		{name: "RestoreState", call: func(h slughold.HeldSlug) error {
			_, err := p.RestoreState(ctx, h, RestoreRequest{
				Spec: DeploySpec{Slug: "repocket", Service: svc},
				Hold: func(map[string]string) error { holdCalled = true; return nil },
			})
			return err
		}},
		{name: "DiscardRestore", call: func(h slughold.HeldSlug) error {
			_, err := p.DiscardRestore(ctx, h, "repocket", map[string]string{"vol": "nonce"})
			return err
		}},
	}

	wantNames := d.Names()
	for _, op := range ops {
		for _, bad := range badHeldSlugs(t, "repocket") {
			t.Run(op.name+"/"+bad.name, func(t *testing.T) {
				beforeCalls := len(d.Calls())
				err := catchNotHeld(func() error { return op.call(bad.h) })
				if !errors.Is(err, slughold.ErrNotHeld) {
					t.Fatalf("%s(%s): err = %v, want slughold.ErrNotHeld", op.name, bad.name, err)
				}
				if got := d.Calls()[beforeCalls:]; len(got) != 0 {
					t.Fatalf("%s(%s) sent Docker requests despite refusal: %q", op.name, bad.name, got)
				}
				if !slices.Equal(d.Names(), wantNames) {
					t.Fatalf("%s(%s) changed containers: got %q, want %q", op.name, bad.name, d.Names(), wantNames)
				}
				if holdCalled {
					t.Fatalf("%s(%s) invoked RestoreRequest.Hold despite refusal", op.name, bad.name)
				}
			})
		}
	}
}

// Bound.Remove, Bound.RemoveCopy, and Bound.RemoveAllProxied refuse an invalid
// HeldSlug before sending any request on the bound engine session.
func TestBoundRefusesInvalidHeldSlug(t *testing.T) {
	slughold.ReturnRefusalsForTest(t)
	d := startHarnessDocker(t)
	d.SetEngineID("engine-a", false)
	t.Setenv("DOCKER_CONTEXT", "")
	addr, err := ResolvedEngine()
	if err != nil {
		t.Fatal(err)
	}
	seedRepocketContainers(d)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := OpenEngine(ctx, allow.EngineRef{Addr: addr, Daemon: "engine-a"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	on := NewDockerProvider().On(s.Client())

	ops := []struct {
		name string
		call func(h slughold.HeldSlug) error
	}{
		{name: "Remove", call: func(h slughold.HeldSlug) error {
			return on.Remove(ctx, h, "repocket", RemoveOptions{Critical: map[string]string{}})
		}},
		{name: "RemoveCopy", call: func(h slughold.HeldSlug) error {
			return on.RemoveCopy(ctx, h, "repocket", 2, 1, nil)
		}},
		{name: "RemoveAllProxied", call: func(h slughold.HeldSlug) error {
			_, err := on.RemoveAllProxied(ctx, h, "repocket")
			return err
		}},
	}

	wantNames := d.Names()
	for _, op := range ops {
		for _, bad := range badHeldSlugs(t, "repocket") {
			t.Run(op.name+"/"+bad.name, func(t *testing.T) {
				beforeCalls := len(d.Calls())
				err := catchNotHeld(func() error { return op.call(bad.h) })
				if !errors.Is(err, slughold.ErrNotHeld) {
					t.Fatalf("Bound.%s(%s): err = %v, want slughold.ErrNotHeld", op.name, bad.name, err)
				}
				if got := d.Calls()[beforeCalls:]; len(got) != 0 {
					t.Fatalf("Bound.%s(%s) sent Docker requests despite refusal: %q", op.name, bad.name, got)
				}
				if !slices.Equal(d.Names(), wantNames) {
					t.Fatalf("Bound.%s(%s) changed containers: got %q, want %q", op.name, bad.name, d.Names(), wantNames)
				}
			})
		}
	}
}

// DockerProvider.StopProxied, RemoveProxied, and RemoveAllProxied succeed with
// a valid HeldSlug and stop/remove the expected proxied copy containers.
func TestDockerProviderProxiedWrappersWithHeldSlug(t *testing.T) {
	d := startHarnessDocker(t)
	p1 := map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "repocket", LabelProxy: "1"}
	t1 := map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "repocket", LabelProxy: "1", LabelRole: RoleTunnel}
	p2 := map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "repocket", LabelProxy: "2"}
	t2 := map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "repocket", LabelProxy: "2", LabelRole: RoleTunnel}
	d.Seed(harness.Container{Name: "cashpilot-repocket-p1", Image: "repocket/repocket:1", State: "running", Labels: p1})
	d.Seed(harness.Container{Name: "cashpilot-repocket-p1-tunnel", Image: "qmcgaw/gluetun:v3", State: "running", Labels: t1})
	d.Seed(harness.Container{Name: "cashpilot-repocket-p2", Image: "repocket/repocket:1", State: "running", Labels: p2})
	d.Seed(harness.Container{Name: "cashpilot-repocket-p2-tunnel", Image: "qmcgaw/gluetun:v3", State: "running", Labels: t2})

	p := NewDockerProvider()
	h := slughold.MintForTest("repocket")
	ctx := context.Background()

	wasRunning, err := p.StopProxied(ctx, h, "repocket", 1, 1)
	if err != nil || !wasRunning {
		t.Fatalf("StopProxied = %v, %v; want true, nil", wasRunning, err)
	}
	if c, ok := d.Container("cashpilot-repocket-p1"); !ok || c.State == "running" {
		t.Fatalf("earner p1 after StopProxied: ok=%v state=%q", ok, c.State)
	}

	removed, err := p.RemoveProxied(ctx, h, "repocket", 1, 1)
	if err != nil || len(removed) == 0 {
		t.Fatalf("RemoveProxied = %q, %v; want removed containers", removed, err)
	}
	if _, ok := d.Container("cashpilot-repocket-p1"); ok {
		t.Fatal("earner p1 still present after RemoveProxied")
	}

	removedAll, err := p.RemoveAllProxied(ctx, h, "repocket")
	if err != nil || len(removedAll) == 0 {
		t.Fatalf("RemoveAllProxied = %q, %v; want remaining p2 containers removed", removedAll, err)
	}
	if names := d.Names(); len(names) != 0 {
		t.Fatalf("containers left after RemoveAllProxied: %q", names)
	}
}

// Every NativeProcessProvider mutating method refuses an invalid HeldSlug with
// slughold.ErrNotHeld and leaves the registry and service directory untouched.
func TestNativeProcessProviderRefusesInvalidHeldSlug(t *testing.T) {
	slughold.ReturnRefusalsForTest(t)
	appDir := t.TempDir()
	p := NewNativeProcessProvider(appDir)
	svcDir := filepath.Join(p.baseDir, "example")
	if err := os.MkdirAll(svcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(svcDir, "marker")
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.mutateRegistry(func(reg *nativeRegistry) {
		reg.Entries["example"] = &nativeRegistryEntry{
			Slug:    "example",
			BinPath: filepath.Join(svcDir, "bin"),
			Desired: "running",
		}
	}); err != nil {
		t.Fatal(err)
	}
	regFile := filepath.Join(p.baseDir, "state.json")
	beforeReg, err := os.ReadFile(regFile)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	svc := catalog.Service{Slug: "example", Name: "Example"}
	ops := []struct {
		name string
		call func(h slughold.HeldSlug) error
	}{
		{name: "Deploy", call: func(h slughold.HeldSlug) error {
			_, err := p.Deploy(ctx, h, DeploySpec{Slug: "example", Service: svc}, nil)
			return err
		}},
		{name: "Start", call: func(h slughold.HeldSlug) error { return p.Start(ctx, h, "example") }},
		{name: "Stop", call: func(h slughold.HeldSlug) error { return p.Stop(ctx, h, "example", 1) }},
		{name: "Restart", call: func(h slughold.HeldSlug) error { return p.Restart(ctx, h, "example", 1) }},
		{name: "Remove", call: func(h slughold.HeldSlug) error { return p.Remove(ctx, h, "example", RemoveOptions{}) }},
	}

	for _, op := range ops {
		for _, bad := range badHeldSlugs(t, "example") {
			t.Run(op.name+"/"+bad.name, func(t *testing.T) {
				err := catchNotHeld(func() error { return op.call(bad.h) })
				if !errors.Is(err, slughold.ErrNotHeld) {
					t.Fatalf("Native.%s(%s): err = %v, want slughold.ErrNotHeld", op.name, bad.name, err)
				}
				afterReg, readErr := os.ReadFile(regFile)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if string(afterReg) != string(beforeReg) {
					t.Fatalf("Native.%s(%s) modified registry", op.name, bad.name)
				}
				if data, err := os.ReadFile(marker); err != nil || string(data) != "keep" {
					t.Fatalf("Native.%s(%s) touched service dir: data=%q err=%v", op.name, bad.name, data, err)
				}
			})
		}
	}

	// Restart with a valid token on an undeployed slug returns Stop's error
	// without mutating the registry.
	if err := p.Restart(ctx, slughold.MintForTest("not-deployed"), "not-deployed", 1); err == nil {
		t.Fatal("Native.Restart on undeployed slug returned nil, want Stop error")
	}
}
