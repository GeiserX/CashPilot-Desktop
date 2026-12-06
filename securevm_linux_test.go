//go:build linux

package main

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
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

// Linux lists no earner on the Security page until its allowlist lands, so
// no row offers the VM.
func TestLinuxListsNoSecureVMApps(t *testing.T) {
	cat, err := catalog.LoadEmbedded(fstest.MapFS{
		"services/bandwidth/term.yml": {Data: []byte("name: Term\nslug: term\ncategory: bandwidth\nstatus: active\n" +
			"docker:\n  image: term/image:1.0.0\nguest:\n  refused: terms\n")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.List()) != 1 {
		t.Fatalf("the catalog fixture has %d services", len(cat.List()))
	}
	a := &App{catalog: cat}
	if apps := a.secureVMApps(); len(apps) != 0 {
		t.Fatalf("Linux lists %+v", apps)
	}
	if goos() != "linux" {
		t.Fatalf("goos() = %q", goos())
	}
}
