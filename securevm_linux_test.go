//go:build linux

package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// placeEngine records Place and refuses it, as the Linux engine does until
// placement lands.
type placeEngine struct {
	securevm.Engine
	placed []string
	err    error
}

func (p *placeEngine) Place(_ context.Context, slug string, where securevm.Placement, _ securevm.Progress) error {
	p.placed = append(p.placed, slug+" "+string(where))
	return p.err
}

// On Linux a refused Place never stops, and so never restarts, the earner's
// copy on this computer: SecureVMPlace returns the engine's answer before it
// looks at this computer's deployments.
func TestLinuxPlaceNeverTouchesAHostCopy(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.UpsertDeployment(store.Deployment{Slug: "repocket"}); err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.LoadEmbedded(fstest.MapFS{})
	if err != nil {
		t.Fatal(err)
	}
	// store and services are set, the rest is not: a StopService here would
	// fail with "still starting" before Place was ever reached.
	a := &App{store: st, services: services.NewManager(runtime.NewDockerProvider(), cat, st), ctx: context.Background()}
	refused := errors.New("not in this version")
	e := &placeEngine{err: refused}
	useSecureVMEngine(t, e)
	for _, where := range []string{"vm", "host"} {
		if err := a.SecureVMPlace("repocket", where); !errors.Is(err, refused) || err.Error() != refused.Error() {
			t.Fatalf("Place %s = %v, want the engine's own refusal", where, err)
		}
	}
	if len(e.placed) != 2 {
		t.Fatalf("the engine was asked %q", e.placed)
	}
}

// On Linux the Security page lists the allowlisted earners, and no other:
// the guest block and terms filter of macOS and Windows does not apply.
func TestLinuxListsTheAllowlistOnLinux(t *testing.T) {
	if goos() != "linux" {
		t.Fatalf("goos() = %q", goos())
	}
	a := linuxDepsApp(t)
	var slugs []string
	for _, s := range a.secureVMApps() {
		slugs = append(slugs, s.Slug)
	}
	if !slices.Equal(slugs, allow.Slugs) {
		t.Fatalf("Linux lists %q, want %q", slugs, allow.Slugs)
	}
}

// The product engine on Linux is the linuxvm engine over the App.
func TestLinuxEngineIsTheVMEngine(t *testing.T) {
	e, err := newSecureVMEngine(linuxDepsApp(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := e.(*linuxvm.Engine); !ok {
		t.Fatalf("engine %T", e)
	}
	if _, ok := e.(securevm.UndoPlanner); !ok {
		t.Fatal("the Linux engine has no Undo preview")
	}
}
