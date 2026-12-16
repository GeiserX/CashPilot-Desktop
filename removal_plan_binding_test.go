package main

import (
	"context"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/config"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// A service routed through a proxy has no container of its own, and its removal keeps
// its volumes whatever the owner answers (docs/proxies.md). The plan the remove dialog
// reads says so, so the dialog and the message after it never offer a delete of data
// the removal cannot delete.
func TestTheRemovalPlanOfARoutedServiceSaysItIsRouted(t *testing.T) {
	t.Setenv("CASHPILOT_DESKTOP_DATA_DIR", t.TempDir())
	cfg, err := config.NewManager()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cat, err := catalog.LoadEmbedded(serviceFiles)
	if err != nil {
		t.Fatal(err)
	}
	provider := &deployRecorder{}
	app := &App{ctx: context.Background(), cfg: cfg, catalog: cat, store: st, runtime: provider,
		services: services.NewManager(provider, cat, st)}

	const slug = "honeygain"
	if plan, err := app.PlanServiceRemoval(slug); err != nil || plan.Routed {
		t.Fatalf("control: a service with no route planned as %+v, %v", plan, err)
	}
	id, err := st.InsertProxy([]byte(`{"name":"Gate","kind":"socks5","host":"203.0.113.50","port":"1080"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SetRoute(slug, id); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveProxiedCopy(slughold.MintForTest(slug), id, slug, nil); err != nil {
		t.Fatal(err)
	}
	plan, err := app.PlanServiceRemoval(slug)
	if err != nil {
		t.Fatalf("PlanServiceRemoval: %v", err)
	}
	if !plan.Routed || len(plan.Volumes) != 0 {
		t.Fatalf("a routed service planned as %+v, want routed with no volume to delete", plan)
	}
}
