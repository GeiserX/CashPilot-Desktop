package main

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// The Proxies section reads what the bindings return: a proxy without its secrets,
// each deployed service with why it cannot go behind a proxy or what it needs there
// (its ticks, and a Tailscale exit node for one that needs UDP), and a plain reason when
// the tunnel image cannot be used (here a floating override, which is refused).
func TestProxiesStateNeverCarriesSecretsAndSaysWhatCannotRun(t *testing.T) {
	app := newAppUnderTest(t)
	t.Setenv("CASHPILOT_TUNNEL_IMAGE", "drumsergio/cashpilot-tunnel:latest")
	for _, slug := range []string{"honeygain", "mysterium", "storj"} {
		if err := app.store.UpsertDeployment(store.Deployment{Slug: slug, Name: "cashpilot-" + slug, Status: "running", Runtime: "existing-docker"}); err != nil {
			t.Fatal(err)
		}
	}
	view, err := app.SaveProxy(0, map[string]string{"name": "Gate", "kind": "socks5", "host": "gate.example.net", "port": "7000", "username": "u-SECRET", "password": "p-SECRET"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.SaveProxy(0, map[string]string{"name": "Bad", "kind": "socks5", "host": "gate.example.net", "port": "0"}); err == nil {
		t.Fatal("a port of 0 is refused")
	}
	state, err := app.GetProxiesState()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Proxies) != 1 || state.Proxies[0].ID != view.ID || !state.Proxies[0].Secrets["password"] {
		t.Fatalf("proxies: %+v", state.Proxies)
	}
	refusals := map[string]string{}
	for _, c := range state.Candidates {
		refusals[c.Slug] = c.Refusal
	}
	if refusals["honeygain"] != "" {
		t.Fatalf("honeygain can run behind a proxy, got %q", refusals["honeygain"])
	}
	if !strings.Contains(refusals["storj"], "cannot") {
		t.Fatalf("storj publishes a port and cannot, got %q", refusals["storj"])
	}
	if refusals["mysterium"] != "" {
		t.Fatalf("mysterium runs in an isolated tunnel, got %q", refusals["mysterium"])
	}
	needs := map[string][]string{}
	udp := map[string]bool{}
	for _, c := range state.Candidates {
		needs[c.Slug] = c.Needs
		udp[c.Slug] = c.UDP
	}
	if !udp["mysterium"] || udp["honeygain"] {
		t.Fatalf("only Mysterium needs UDP, so only it says a Tailscale exit node: %v", udp)
	}
	if len(needs["honeygain"]) != 1 || needs["honeygain"][0] != "account_risk" {
		t.Fatalf("Honeygain's copy form asks its account-risk tick, got %v", needs["honeygain"])
	}
	if got := strings.Join(needs["mysterium"], ","); got != "net_admin,tun_device,no_inbound" {
		t.Fatalf("Mysterium's copy form asks a tick for each thing that lowers its isolation, got %v", needs["mysterium"])
	}
	// The Route box on the setup card says the same of UDP.
	if route := app.routeState(app.catalog.ListVisible()); !route.UDP["mysterium"] || route.UDP["honeygain"] {
		t.Fatalf("route UDP: %v", route.UDP)
	}
	// The binding passes the owner's ticks on: without account_risk the copy is refused.
	if _, err := app.DeployProxiedCopy("honeygain", view.ID, nil); err == nil || !strings.Contains(err.Error(), "must acknowledge") {
		t.Fatalf("a Honeygain copy without its tick must be refused: %v", err)
	}
	if state.TunnelImage != "" || !strings.Contains(state.TunnelImageError, "CASHPILOT_TUNNEL_IMAGE") {
		t.Fatalf("a refused tunnel image is said: %+v", state)
	}
	if err := app.DeleteProxy(view.ID); err != nil {
		t.Fatal(err)
	}
}

// The paste bindings: Check adds nothing, Add adds the ready lines, and neither sends
// a user or a password back to the window.
func TestProxyListBindingsCheckThenAdd(t *testing.T) {
	app := newAppUnderTest(t)
	list := "gate.example.net:7000:u-SECRET:p-SECRET\nhttps://gate.example.net:443"
	checked, err := app.CheckProxyList(list, map[string]string{"name_prefix": "isp"})
	if err != nil || checked.Counts.OK != 1 || checked.Counts.Error != 1 || len(checked.Added) != 0 {
		t.Fatalf("%+v %v", checked, err)
	}
	if state, _ := app.GetProxiesState(); len(state.Proxies) != 0 {
		t.Fatalf("a check adds nothing: %+v", state.Proxies)
	}
	added, err := app.AddProxyList(list, map[string]string{"name_prefix": "isp"})
	if err != nil || added.Counts.Added != 1 {
		t.Fatalf("%+v %v", added, err)
	}
	state, err := app.GetProxiesState()
	if err != nil || len(state.Proxies) != 1 || state.Proxies[0].Name != "isp 1" || !state.Proxies[0].Secrets["password"] {
		t.Fatalf("%+v %v", state.Proxies, err)
	}
	if raw, _ := json.Marshal([]any{checked, added, state}); strings.Contains(string(raw), "SECRET") {
		t.Fatalf("a secret reached the window: %s", raw)
	}
}

// TestRouteStateNamesProxiedCopies pins what the wizard's "Already deployed
// here" mark reads for proxied copies (DI-31): every service with a proxied
// copy whose container exists, even with no deployment row of its own. Never a
// copy record whose pair is gone (a failed routed replacement removes the pair
// and keeps the record), and never a remembered route that has no copy.
func TestRouteStateNamesProxiedCopies(t *testing.T) {
	app := newAppUnderTest(t)
	view, err := app.SaveProxy(0, map[string]string{"name": "Gate", "kind": "socks5", "host": "gate.example.net", "port": "7000"})
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(view.ID, 10)
	for _, slug := range []string{"honeygain", "earnapp"} {
		if err := app.store.SaveProxiedCopy(slughold.MintForTest(slug), view.ID, slug, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Honeygain's copy runs: its earner and its tunnel exist. EarnApp's
	// replacement failed: its record stayed and its pair went.
	labels := func(role string) map[string]string {
		l := map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: "honeygain", runtime.LabelProxy: id}
		if role != "" {
			l[runtime.LabelRole] = role
		}
		return l
	}
	app.Docker.Seed(harness.Container{Name: "cashpilot-honeygain-p" + id, Image: "example/honeygain:1.0.0", State: "running", Labels: labels("")})
	app.Docker.Seed(harness.Container{Name: "cashpilot-tunnel-honeygain-p" + id, Image: "example/tunnel:1.0.0", State: "running", Labels: labels(runtime.RoleTunnel)})
	if _, _, err := app.store.SetRoute("repocket", view.ID); err != nil {
		t.Fatal(err)
	}
	app.proxyTickOnce(context.Background())
	route := app.routeState(app.catalog.ListVisible())
	raw, err := json.Marshal(route)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Proxied  map[string]bool  `json:"proxied"`
		Recorded map[string]int64 `json:"recorded"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if !wire.Proxied["honeygain"] {
		t.Errorf("proxied = %v, want honeygain: its copy runs with no deployment row", wire.Proxied)
	}
	if wire.Proxied["earnapp"] {
		t.Errorf("proxied = %v: earnapp has only the record a failed replacement left, and no container", wire.Proxied)
	}
	if _, recorded := wire.Recorded["repocket"]; !recorded || wire.Proxied["repocket"] {
		t.Errorf("repocket: recorded %v, proxied %v; want a remembered route with no copy", wire.Recorded, wire.Proxied)
	}
}
