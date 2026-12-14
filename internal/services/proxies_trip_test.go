package services

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/proxies"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// A copy's tunnel has no restart policy, so the app starts a tunnel that is down; and
// a tunnel its watchdog stopped (a trip) waits for its owner's Start, whatever else
// would start it: the cap's reset, its retry, or the start of a down copy.

func tripSetup(t *testing.T, capGB string) (*Manager, *fakeProxyProvider, *store.Store, int64, string) {
	t.Helper()
	newProxyManager(t) // for its own-IP stub
	dir, st := newTestStoreInDir(t)
	tripDirs[st] = dir
	p := newFakeProxyProvider()
	m := NewManager(p, newTestCatalog(t), st)
	ctx := context.Background()
	deployExample(t, st)
	values := map[string]string{"name": "Gate", "kind": "socks5", "host": "203.0.113.50", "port": "7000"}
	if capGB != "" {
		values["cap_gb"] = capGB
	}
	view, err := m.SaveProxy(ctx, 0, values)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.DeployProxied(ctx, "example", view.ID); err != nil {
		t.Fatal(err)
	}
	p.appStarts = true
	return m, p, st, view.ID, key("example", view.ID)
}

func record(t *testing.T, st *store.Store, id int64) store.ProxiedCopy {
	t.Helper()
	records, err := st.ListProxiedCopies(id)
	if err != nil || len(records) != 1 {
		t.Fatalf("records: %+v %v", records, err)
	}
	return records[0]
}

// A tunnel that went down (a reboot, a crash) is started by the next pass.
func TestADownCopyIsStartedByTheNextPass(t *testing.T) {
	m, p, _, _, k := tripSetup(t, "")
	p.running[k] = false
	p.starts = nil
	if _, err := m.ProxyTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !p.running[k] || !slices.Equal(p.starts, []string{k}) || !slices.Equal(p.unlessTripped, []bool{true}) {
		t.Fatalf("running=%v starts=%v unlessTripped=%v", p.running[k], p.starts, p.unlessTripped)
	}
}

// Control: an old tunnel Docker restarts by itself (unless-stopped) is left to it.
func TestControlADownTunnelWithARestartPolicyIsLeftToDocker(t *testing.T) {
	m, p, _, _, k := tripSetup(t, "")
	p.appStarts = false
	p.running[k] = false
	p.starts = nil
	if _, err := m.ProxyTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(p.starts) != 0 {
		t.Fatalf("the app started a tunnel Docker restarts: %v", p.starts)
	}
}

func TestStartDownCopyNotesTripWhenStartProxiedTrips(t *testing.T) {
	m, p, st, id, k := tripSetup(t, "")
	p.running[k] = false
	p.startErr = runtime.TunnelTripped()
	if _, err := m.ProxyTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := record(t, st, id); !r.Tripped {
		t.Fatalf("expected trip recorded when StartProxied returns TunnelTripped: %+v", r)
	}
}

// The owner's Stop is marked before the tunnel stops, so no pass starts it again,
// and the owner's Start clears the mark.
func TestAnOwnerStopHoldsThroughEveryPass(t *testing.T) {
	m, p, st, id, k := tripSetup(t, "")
	ctx := context.Background()
	marked := false
	p.stopFn = func() { marked = record(t, st, id).StoppedByOwner }
	if err := m.StopProxied(ctx, "example", id); err != nil {
		t.Fatal(err)
	}
	if !marked {
		t.Fatal("the mark must be in before the tunnel stops, or a pass in between starts it")
	}
	p.starts = nil
	for range 3 {
		if _, err := m.ProxyTick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(p.starts) != 0 || p.running[k] {
		t.Fatalf("a pass started a copy its owner stopped: %v", p.starts)
	}
	if err := m.StartProxied(ctx, "example", id); err != nil {
		t.Fatal(err)
	}
	if r := record(t, st, id); r.StoppedByOwner || !p.running[k] {
		t.Fatalf("the owner's start: %+v running=%v", r, p.running[k])
	}
}

// A trip the status read sees is recorded once, and no pass starts that copy again.
func TestATripIsRecordedAndNoPassStartsTheCopy(t *testing.T) {
	m, p, st, id, k := tripSetup(t, "")
	ctx := context.Background()
	p.running[k] = false
	p.tripped = map[string]bool{k: true}
	p.starts = nil
	for range 3 {
		if _, err := m.ProxyTick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if r := record(t, st, id); !r.Tripped {
		t.Fatalf("the trip was not recorded: %+v", r)
	}
	if len(p.starts) != 0 {
		t.Fatalf("a pass started a tripped copy: %v", p.starts)
	}
	if n := countEvents(t, st, "proxied_tripped"); n != 1 {
		t.Fatalf("the trip was recorded %d times, want once", n)
	}
	views, err := m.ListProxies()
	if err != nil || len(views) != 1 || len(views[0].Copies) != 1 || !views[0].Copies[0].Tripped {
		t.Fatalf("the list must show the trip: %+v %v", views, err)
	}
	// Even once Docker no longer reports it (the container was recreated), the record
	// holds until the owner's Start.
	delete(p.tripped, k)
	if _, err := m.ProxyTick(ctx); err != nil || len(p.starts) != 0 {
		t.Fatalf("the recorded trip did not hold: %v %v", p.starts, err)
	}
	if err := m.StartProxied(ctx, "example", id); err != nil {
		t.Fatal(err)
	}
	if r := record(t, st, id); r.Tripped || !p.running[k] || p.unlessTripped[len(p.unlessTripped)-1] {
		t.Fatalf("the owner's start must run it and clear the trip: %+v %v", r, p.unlessTripped)
	}
}

// tripDirs is the folder of each store tripSetup made, for countEvents.
var tripDirs = map[*store.Store]string{}

func countEvents(t *testing.T, st *store.Store, event string) int {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(tripDirs[st], "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM runtime_events WHERE event = ?`, event).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The cap's reset never starts a copy that tripped while it was capped: the trip
// takes over from the cap's mark.
func TestAResetNeverStartsATrippedCopy(t *testing.T) {
	m, p, st, id, k := tripSetup(t, "1")
	ctx := context.Background()
	p.rx[k] = 950_000_000
	if _, err := m.ProxyTick(ctx); err != nil {
		t.Fatal(err)
	}
	if r := record(t, st, id); !r.StoppedByCap {
		t.Fatalf("the cap's stop was not marked: %+v", r)
	}
	p.tripped = map[string]bool{k: true}
	if _, err := m.ProxyTick(ctx); err != nil {
		t.Fatal(err)
	}
	if r := record(t, st, id); !r.Tripped || r.StoppedByCap {
		t.Fatalf("the trip must replace the cap's mark: %+v", r)
	}
	p.starts = nil
	if started, err := m.ResetProxy(ctx, id); err != nil || len(started) != 0 || len(p.starts) != 0 {
		t.Fatalf("the reset started a tripped copy: %v %v %v", started, p.starts, err)
	}
}

// A trip the start itself meets (the record did not have it yet) is recorded there.
func TestATripMetByTheCapsStartIsRecorded(t *testing.T) {
	m, p, st, id, k := tripSetup(t, "")
	if err := st.SetProxiedCopyCapped(slughold.MintForTest("example"), id, "example", true); err != nil {
		t.Fatal(err)
	}
	p.running[k] = false
	p.tripped = map[string]bool{k: true}
	if m.retryCapStart(context.Background(), p, id, "example", "192.0.2.1") {
		t.Fatal("the retry reported a start of a tripped copy")
	}
	if r := record(t, st, id); !r.Tripped || r.StoppedByCap || p.running[k] {
		t.Fatalf("record %+v running=%v", r, p.running[k])
	}
}

// A UDP earner (Mysterium's inbound range) is refused through a SOCKS5 or HTTP proxy
// before anything is recorded, and goes through a Tailscale exit node with its ticks.
func TestAUDPEarnerGoesOnlyThroughAnExitNode(t *testing.T) {
	m, p, st := newProxyManager(t)
	yml := exampleServiceYAML + "  cap_add: [NET_ADMIN]\n  devices: [/dev/net/tun]\n  udp_port_range:\n    env: UDP_PORTS\n"
	cat, err := catalog.LoadEmbedded(fstest.MapFS{"services/bandwidth/example.yml": {Data: []byte(yml)}})
	if err != nil {
		t.Fatal(err)
	}
	m.catalog = cat
	ctx := context.Background()
	deployExample(t, st)
	svc, _ := cat.Get("example")
	ticks := proxies.Acknowledgements(svc)
	if !slices.Equal(ticks, []string{proxies.AckNetAdmin, proxies.AckTunDevice, proxies.AckNoInbound}) {
		t.Fatalf("ticks %v", ticks)
	}
	socks, _ := m.SaveProxy(ctx, 0, map[string]string{"name": "Socks", "kind": "socks5", "host": "203.0.113.50", "port": "1080"})
	if _, err := m.DeployProxied(ctx, "example", socks.ID, ticks...); err == nil || !strings.Contains(err.Error(), "Tailscale") {
		t.Fatalf("a UDP earner through SOCKS5 must be refused: %v", err)
	}
	if records, _ := st.ListProxiedCopies(socks.ID); len(records) != 0 || len(p.deploys) != 0 {
		t.Fatalf("a refused copy records and starts nothing: %+v %d", records, len(p.deploys))
	}
	exit, err := m.SaveProxy(ctx, 0, map[string]string{"name": "Exit", "kind": "tailscale", "auth_key": "tskey-auth-SECRET", "exit_node": "100.64.0.9"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.DeployProxied(ctx, "example", exit.ID, ticks[:2]...); err == nil {
		t.Fatal("a copy missing the no-inbound tick must be refused")
	}
	if _, err := m.DeployProxied(ctx, "example", exit.ID, ticks...); err != nil {
		t.Fatalf("with every tick through an exit node: %v", err)
	}
	if got := p.deploys[0].Acknowledged; !slices.Equal(got, ticks) {
		t.Fatalf("the runtime must get the ticks for its backstop: %v", got)
	}
	views, _ := m.ListProxies()
	for _, v := range views {
		for _, c := range v.Copies {
			// no_inbound lowers no isolation, as on the web.
			if !slices.Equal(c.Reduced, []string{proxies.AckNetAdmin, proxies.AckTunDevice}) {
				t.Fatalf("the copy row must name its reduced isolation: %v", c.Reduced)
			}
		}
	}
}

// A trip the status read sees is recorded only under the service's lock: while
// another change of the service holds it, the tick leaves the record, and the
// next tick after the lock is free writes it.
func TestATripIsRecordedOnlyUnderTheServiceLock(t *testing.T) {
	m, p, st, id, k := tripSetup(t, "")
	ctx := context.Background()
	p.running[k] = false
	p.tripped = map[string]bool{k: true}
	_, release, err := m.Locks().TryLock("example")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = m.noteTripsOnly(ctx)
	if r := record(t, st, id); r.Tripped {
		release()
		t.Fatalf("the trip was written while the service's lock was held: %+v", r)
	}
	release()
	_, _ = m.noteTripsOnly(ctx)
	if r := record(t, st, id); !r.Tripped {
		t.Fatalf("the trip was not recorded once the lock was free: %+v", r)
	}
}

// noteTripsOnly runs ProxyTick's status read and its trip records alone, so a
// test can hold a service's lock without the rest of the tick waiting on it.
func (m *Manager) noteTripsOnly(ctx context.Context) ([]CapNotice, error) {
	p, err := m.proxier()
	if err != nil {
		return nil, err
	}
	status, err := p.ProxiedStatus(ctx)
	if err != nil {
		return nil, err
	}
	m.noteTrips(ctx, p, status)
	return nil, nil
}
