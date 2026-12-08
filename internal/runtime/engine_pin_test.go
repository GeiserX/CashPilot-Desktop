package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// Every call of the removal path, under a context pinned to one engine,
// fails with ErrEngineChanged once DOCKER_HOST names another, and the other
// engine is never asked: the copies, a copy, the proxied copies, a proxied
// copy, the plan and the service itself. Unpinned, the same call reaches
// the engine DOCKER_HOST names, as before.
func TestEnginePinRefusesAnotherEngine(t *testing.T) {
	a := startHarnessDocker(t)
	b := harness.NewDocker()
	t.Cleanup(b.Close)
	t.Setenv("DOCKER_CONTEXT", "")
	addrA, err := ResolvedEngine()
	if err != nil {
		t.Fatal(err)
	}
	a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running",
		Labels: map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "repocket"}})
	t.Setenv("DOCKER_HOST", b.Host())
	p := NewDockerProvider()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pinned := OnEngine(ctx, allow.EngineRef{Addr: addrA})
	for name, call := range map[string]func(context.Context) error{
		"Copies":           func(ctx context.Context) error { _, err := p.Copies(ctx, "repocket"); return err },
		"RemoveCopy":       func(ctx context.Context) error { return p.RemoveCopy(ctx, "repocket", 2, 1) },
		"RemoveAllProxied": func(ctx context.Context) error { _, err := p.RemoveAllProxied(ctx, "repocket"); return err },
		"RemoveProxied":    func(ctx context.Context) error { _, err := p.RemoveProxied(ctx, "repocket", 1, 1); return err },
		"PlanRemoval": func(ctx context.Context) error {
			_, err := p.PlanRemoval(ctx, "repocket", map[string]string{})
			return err
		},
		"Remove": func(ctx context.Context) error {
			return p.Remove(ctx, "repocket", RemoveOptions{Critical: map[string]string{}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			b.ResetCalls()
			if err := call(pinned); !errors.Is(err, ErrEngineChanged) {
				t.Fatalf("pinned: %v, want the engine-changed refusal", err)
			}
			if calls := b.Calls(); len(calls) != 0 {
				t.Fatalf("the other engine was asked %q", calls)
			}
			_ = call(ctx)
			if len(b.Calls()) == 0 {
				t.Fatal("unpinned, the call never reached the engine DOCKER_HOST names")
			}
		})
	}
	if _, ok := a.Container("cashpilot-repocket"); !ok {
		t.Fatal("the pinned engine's container went")
	}
	// Pinned to the engine it runs on, the removal goes.
	t.Setenv("DOCKER_HOST", a.Host())
	if err := p.Remove(pinned, "repocket", RemoveOptions{Critical: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Container("cashpilot-repocket"); ok {
		t.Fatal("the container is still there")
	}
}
