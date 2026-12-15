package runtime

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/proxies"
)

// An earner like Bitping: NET_RAW, which a tunnel that holds a firewall never lets in.
var rawEarner = catalog.Service{
	Name: "Prober",
	Slug: "prober",
	Docker: catalog.DockerConfig{
		Image:  "example/prober:1.0",
		Env:    []catalog.EnvVar{{Key: "TOKEN", Required: true}},
		CapAdd: []string{"NET_RAW"},
	},
}

// An earner like Mysterium: NET_ADMIN, /dev/net/tun and an inbound UDP range.
var vpnEarner = catalog.Service{
	Name: "Node",
	Slug: "node",
	Docker: catalog.DockerConfig{
		Image:        "example/node:1.0",
		Env:          []catalog.EnvVar{{Key: "TOKEN", Required: true}},
		CapAdd:       []string{"NET_ADMIN", "SETUID", "SETGID"},
		Devices:      []string{"/dev/net/tun"},
		UDPPortRange: &catalog.UDPPortRange{Env: "UDP_PORTS"},
		FenceGated:   true,
	},
}

func isolatedRequest(svc catalog.Service) ProxiedDeploy {
	req := ProxiedDeploy{Slug: svc.Slug, ProxyID: 3, Service: svc, Env: map[string]string{"TOKEN": "tok"}, Proxy: testSpec(), OwnIP: "192.0.2.1"}
	req.Acknowledged = proxies.Acknowledgements(svc)
	return req
}

// theGate is the one gate container of the fake, or nil.
func theGate(f *fakeTunnelDocker) *fakeContainer {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.containers {
		if c.opts.Config.Labels[LabelGateOf] != "" {
			return c
		}
	}
	return nil
}

// An isolated copy is three containers and a network: the earner joins a tunnel that
// sits only on the gate's internal network and runs cp-inner, and the gate, a normal
// cp-tunnel on the bridge and that network, carries its traffic. The earner holds the
// capability it was ticked for, which no copy in a firewalled tunnel ever gets.
func TestAnIsolatedCopyJoinsATunnelBehindItsOwnGate(t *testing.T) {
	withTestTunnel(t)
	f := newFakeTunnelDocker()
	ctx := context.Background()
	if _, err := deployProxied(ctx, f, isolatedRequest(rawEarner)); err != nil {
		t.Fatal(err)
	}
	inner := f.containers[tunnelName("prober", 3)]
	gate := theGate(f)
	if inner == nil || gate == nil {
		t.Fatalf("want an inner tunnel and a gate, have %v", f.callList())
	}
	tag := inner.opts.Config.Labels[LabelGate]
	if tag == "" || gate.opts.Config.Labels[LabelGateOf] != tag || gate.name != gateName(tag) {
		t.Fatalf("the gate is not the inner's: inner tag %q, gate %q labels %v", tag, gate.name, gate.opts.Config.Labels)
	}
	if f.nets[gateName(tag)] != tag {
		t.Fatalf("no gate network for %s: %v", tag, f.nets)
	}
	if string(inner.opts.HostConfig.NetworkMode) != gateName(tag) || len(inner.opts.HostConfig.Resources.Devices) != 0 {
		t.Fatalf("the inner must sit on the gate's network only, with no tun device: mode=%q devices=%v",
			inner.opts.HostConfig.NetworkMode, inner.opts.HostConfig.Resources.Devices)
	}
	if inner.files["role"] != "inner" || inner.files["gate_ip"] == "" || inner.files["gate"] != "" {
		t.Fatalf("inner files: role=%q gate_ip=%q gate=%q", inner.files["role"], inner.files["gate_ip"], inner.files["gate"])
	}
	if gate.files["gate"] != "1" || gate.files["role"] != "" || gate.files["proxy_port"] != "7000" {
		t.Fatalf("gate files: gate=%q role=%q port=%q", gate.files["gate"], gate.files["role"], gate.files["proxy_port"])
	}
	if gate.opts.HostConfig.Sysctls["net.ipv4.ip_forward"] != "1" || !slices.Contains(gate.networks, gateName(tag)) {
		t.Fatalf("the gate must forward and sit on the copy's network: sysctls=%v networks=%v", gate.opts.HostConfig.Sysctls, gate.networks)
	}
	if string(gate.opts.HostConfig.NetworkMode) == gateName(tag) {
		t.Fatal("the gate's first network must be the bridge, or it has no way out")
	}
	// A resolver of its own, or an engine before 25.0.5 answers a copy that flushed
	// cp-inner's rules from the box's own IP (CVE-2024-29018).
	if !slices.Equal(inner.opts.HostConfig.DNS, []netip.Addr{netip.MustParseAddr("1.1.1.1")}) {
		t.Fatalf("the inner must have its own resolver, have %v", inner.opts.HostConfig.DNS)
	}
	earner := f.containers[proxiedName("prober", 3)]
	if earner == nil || string(earner.opts.HostConfig.NetworkMode) != "container:"+inner.id {
		t.Fatalf("the earner must join the inner tunnel: %+v", earner)
	}
	if !slices.Contains(earner.opts.HostConfig.CapAdd, "NET_RAW") {
		t.Fatalf("the ticked NET_RAW is missing: %v", earner.opts.HostConfig.CapAdd)
	}
	// The gate proves its exit and hands over its address before the inner starts,
	// and the earner starts last.
	calls := strings.Join(f.callList(), "\n")
	gateStart := strings.Index(calls, "start "+gate.name)
	gateIP := strings.LastIndex(calls, "copy "+tunnelName("prober", 3)+stagedSuffix)
	innerStart := strings.Index(calls, "start "+tunnelName("prober", 3)+stagedSuffix)
	earnerStart := strings.Index(calls, "start "+proxiedName("prober", 3))
	if gateStart < 0 || gateStart > gateIP || gateIP > innerStart || innerStart > earnerStart {
		t.Fatalf("order: gate start %d, gate_ip %d, inner start %d, earner start %d\n%s", gateStart, gateIP, innerStart, earnerStart, calls)
	}
}

// A copy that needs /dev/net/tun gets the device in its isolated namespace, and a
// copy with no such need never gets one.
func TestOnlyATickedIsolatedCopyGetsTheTunDevice(t *testing.T) {
	withTestTunnel(t)
	vpn := isolatedRequest(vpnEarner)
	vpn.Proxy = ProxySpec{Kind: "tailscale", AuthKey: "tskey-SECRET", ExitNode: "100.64.0.9"}
	opts, err := earnerCreate(vpn, "inner", "example/node:1.0", "linux")
	if err != nil {
		t.Fatal(err)
	}
	if d := opts.HostConfig.Resources.Devices; len(d) != 1 || d[0].PathOnHost != proxies.IsolatedDevice {
		t.Fatalf("devices %+v, want /dev/net/tun", d)
	}
	plain, err := earnerCreate(isolatedRequest(rawEarner), "inner", "example/prober:1.0", "linux")
	if err != nil {
		t.Fatal(err)
	}
	if len(plain.HostConfig.Resources.Devices) != 0 {
		t.Fatalf("a copy that needs no device got %+v", plain.HostConfig.Resources.Devices)
	}
}

// The worker-side backstop, whatever the UI sent: no tick, no capability; a UDP
// earner goes only through a Tailscale exit node; nothing reaches past a namespace.
func TestAnIsolatedCopyIsRefusedWithoutEachTick(t *testing.T) {
	withTestTunnel(t)
	tail := ProxySpec{Kind: "tailscale", AuthKey: "tskey-SECRET", ExitNode: "100.64.0.9"}
	for name, c := range map[string]struct {
		svc   catalog.Service
		acks  []string
		proxy ProxySpec
	}{
		"no tick":                {rawEarner, nil, testSpec()},
		"tun not ticked":         {vpnEarner, []string{proxies.AckNetAdmin, proxies.AckNoInbound}, tail},
		"inbound not ticked":     {vpnEarner, []string{proxies.AckNetAdmin, proxies.AckTunDevice}, tail},
		"UDP through SOCKS5":     {vpnEarner, proxies.Acknowledgements(vpnEarner), testSpec()},
		"SYS_ADMIN even ticked":  {withCaps(rawEarner, "SYS_ADMIN"), []string{proxies.AckNetRaw}, testSpec()},
		"ALL even ticked":        {withCaps(rawEarner, "ALL"), []string{proxies.AckNetRaw}, testSpec()},
		"NET_ADMIN with no tick": {withCaps(proxiedService, "NET_ADMIN"), nil, testSpec()},
	} {
		req := isolatedRequest(c.svc)
		req.Acknowledged, req.Proxy = c.acks, c.proxy
		if _, err := earnerCreate(req, "inner", "example/x:1.0", "linux"); err == nil {
			t.Errorf("%s: the copy was allowed", name)
		}
	}
	ok := isolatedRequest(vpnEarner)
	ok.Proxy = tail
	if _, err := earnerCreate(ok, "inner", "example/node:1.0", "linux"); err != nil {
		t.Fatalf("control: every tick through an exit node must pass: %v", err)
	}
}

func withCaps(svc catalog.Service, caps ...string) catalog.Service {
	svc.Docker.CapAdd = append(append([]string(nil), svc.Docker.CapAdd...), caps...)
	return svc
}

// Podman cannot make an internal network with no parent, so it gets no isolated
// copy, and nothing is left behind.
func TestAnIsolatedCopyIsRefusedOnPodman(t *testing.T) {
	withTestTunnel(t)
	f := newFakeTunnelDocker()
	f.podmanDaemon = true
	if _, err := deployProxied(context.Background(), f, isolatedRequest(rawEarner)); err == nil {
		t.Fatal("an isolated copy was deployed on Podman")
	}
	if len(f.containers) != 0 || len(f.nets) != 0 {
		t.Fatalf("left behind: %v %v", f.containers, f.nets)
	}
}

// A gate that never proves its exit fails the deploy, and the inner, the gate and the
// gate's network all go: nothing waits with a proxy login and no way out.
func TestAGateThatCannotStartLeavesNothingBehind(t *testing.T) {
	withTestTunnel(t)
	f := newFakeTunnelDocker()
	f.gateNotReady = true
	if _, err := deployProxied(context.Background(), f, isolatedRequest(rawEarner)); err == nil {
		t.Fatal("deployed behind a gate that never got an exit")
	}
	if len(f.containers) != 0 || len(f.nets) != 0 {
		t.Fatalf("left behind: containers %d, networks %v", len(f.containers), f.nets)
	}
}

// No tunnel or gate has a restart policy: Docker would start a tripped one again on
// its own, and the copy must wait for its owner.
func TestNoTunnelRestartsByItself(t *testing.T) {
	withTestTunnel(t)
	f := newFakeTunnelDocker()
	ctx := context.Background()
	if _, err := deployProxied(ctx, f, deployRequest()); err != nil {
		t.Fatal(err)
	}
	if _, err := deployProxied(ctx, f, isolatedRequest(rawEarner)); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.containers {
		if c.opts.Config.Labels[LabelRole] == RoleTunnel && c.opts.HostConfig.RestartPolicy.Name != "no" {
			t.Errorf("%s has restart policy %q", c.name, c.opts.HostConfig.RestartPolicy.Name)
		}
	}
	status, err := readProxied(ctx, f, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range status {
		if !c.AppStarts {
			t.Errorf("%s: a tunnel with no restart policy must be the app's to start", c.Slug)
		}
	}
}

// A tunnel the watchdog stopped is reported tripped, and only the owner's Start runs
// it again: the cap's start (unlessTripped) is refused. A tripped gate counts too.
func TestATrippedTunnelWaitsForItsOwnersStart(t *testing.T) {
	withTestTunnel(t)
	for _, isolated := range []bool{false, true} {
		f := newFakeTunnelDocker()
		ctx := context.Background()
		req := deployRequest()
		if isolated {
			req = isolatedRequest(rawEarner)
		}
		if _, err := deployProxied(ctx, f, req); err != nil {
			t.Fatal(err)
		}
		_, _ = stopProxied(ctx, f, req.Slug, 3, 0)
		if isolated {
			f.trip(theGate(f).name)
		} else {
			f.trip(tunnelName(req.Slug, 3))
		}
		status, err := readProxied(ctx, f, true)
		if err != nil || len(status) != 1 || !status[0].Tripped {
			t.Fatalf("isolated=%v: want one tripped copy, got %+v %v", isolated, status, err)
		}
		if _, err := startProxied(ctx, f, req.Slug, 3, 0, testSpec(), "192.0.2.1", true); !IsTunnelTripped(err) {
			t.Fatalf("isolated=%v: the cap's start ran a tripped copy: %v", isolated, err)
		}
		if _, err := startProxied(ctx, f, req.Slug, 3, 0, testSpec(), "192.0.2.1", false); err != nil {
			t.Fatalf("isolated=%v: the owner's start was refused: %v", isolated, err)
		}
		status, _ = readProxied(ctx, f, false)
		if status[0].Tripped || status[0].Status != "running" {
			t.Fatalf("isolated=%v: after the owner's start: %+v", isolated, status[0])
		}
	}
}

// Control for the test above: a tunnel that stopped for any other reason (a reboot,
// a crash) is not a trip, and the app's start runs it.
func TestControlATunnelThatJustStoppedIsNoTrip(t *testing.T) {
	withTestTunnel(t)
	f := newFakeTunnelDocker()
	ctx := context.Background()
	if _, err := deployProxied(ctx, f, isolatedRequest(rawEarner)); err != nil {
		t.Fatal(err)
	}
	_, _ = stopProxied(ctx, f, "prober", 3, 0)
	status, _ := readProxied(ctx, f, true)
	if len(status) != 1 || status[0].Tripped {
		t.Fatalf("a plain stop read as a trip: %+v", status)
	}
	if _, err := startProxied(ctx, f, "prober", 3, 0, testSpec(), "192.0.2.1", true); err != nil {
		t.Fatalf("the app's start of a stopped copy: %v", err)
	}
}

// Every start of an isolated tunnel gets a new gate: the old one goes, a new one
// proves its exit, and the inner gets the new gate's address.
func TestAStartGivesAnIsolatedTunnelANewGate(t *testing.T) {
	withTestTunnel(t)
	f := newFakeTunnelDocker()
	ctx := context.Background()
	if _, err := deployProxied(ctx, f, isolatedRequest(rawEarner)); err != nil {
		t.Fatal(err)
	}
	first := theGate(f).id
	_, _ = stopProxied(ctx, f, "prober", 3, 0)
	if _, err := startProxied(ctx, f, "prober", 3, 0, testSpec(), "192.0.2.1", false); err != nil {
		t.Fatal(err)
	}
	gate := theGate(f)
	if gate == nil || gate.id == first || gate.state != "running" {
		t.Fatalf("want a new running gate, have %+v (first %s)", gate, first)
	}
	gates := 0
	for _, c := range f.containers {
		if c.opts.Config.Labels[LabelGateOf] != "" {
			gates++
		}
	}
	if gates != 1 {
		t.Fatalf("%d gates, want the new one only", gates)
	}
}

// An inner whose gate went down has a ready file and no way out: the status read stops
// it and its earner, and a later start brings both back on a new gate.
func TestAnInnerWhoseGateWentDownIsStopped(t *testing.T) {
	withTestTunnel(t)
	f := newFakeTunnelDocker()
	ctx := context.Background()
	if _, err := deployProxied(ctx, f, isolatedRequest(rawEarner)); err != nil {
		t.Fatal(err)
	}
	gate := theGate(f)
	if err := f.stop(ctx, gate.id, 0); err != nil {
		t.Fatal(err)
	}
	status, err := readProxied(ctx, f, true)
	if err != nil || len(status) != 1 {
		t.Fatal(status, err)
	}
	if status[0].TunnelStatus == "running" || f.containers[tunnelName("prober", 3)].state == "running" || f.containers[proxiedName("prober", 3)].state == "running" {
		t.Fatalf("the inner and its earner must stop: %+v", status[0])
	}
	if status[0].Tripped {
		t.Fatal("a gate that just went down is no trip")
	}
	// Control: the report-only read stops nothing.
	f2 := newFakeTunnelDocker()
	if _, err := deployProxied(ctx, f2, isolatedRequest(rawEarner)); err != nil {
		t.Fatal(err)
	}
	_ = f2.stop(ctx, theGate(f2).id, 0)
	if _, err := readProxied(ctx, f2, false); err != nil {
		t.Fatal(err)
	}
	if f2.containers[tunnelName("prober", 3)].state != "running" {
		t.Fatal("the read-only status stopped a tunnel")
	}
}

// Removing an isolated copy removes its gate and the gate's network too, and a gate
// whose tunnel is gone (an app that quit midway) is swept once it is stale.
func TestARemovedIsolatedCopyTakesItsGateAlong(t *testing.T) {
	withTestTunnel(t)
	f := newFakeTunnelDocker()
	ctx := context.Background()
	if _, err := deployProxied(ctx, f, isolatedRequest(rawEarner)); err != nil {
		t.Fatal(err)
	}
	if _, err := removeProxied(ctx, f, "prober", 3, 0); err != nil {
		t.Fatal(err)
	}
	if len(f.containers) != 0 || len(f.nets) != 0 {
		t.Fatalf("left behind: %d containers, networks %v", len(f.containers), f.nets)
	}

	g := newFakeTunnelDocker()
	if _, err := deployProxied(ctx, g, isolatedRequest(rawEarner)); err != nil {
		t.Fatal(err)
	}
	inner := g.containers[tunnelName("prober", 3)]
	_ = g.remove(ctx, proxiedName("prober", 3), true)
	_ = g.remove(ctx, inner.id, true)
	sweepGates(ctx, g, time.Unix(g.created, 0).Add(staleTestTunnel-time.Second))
	if theGate(g) == nil {
		t.Fatal("a young orphan gate was swept: its deploy may still run")
	}
	sweepGates(ctx, g, time.Unix(g.created, 0).Add(staleTestTunnel))
	if theGate(g) != nil || len(g.nets) != 0 {
		t.Fatalf("a stale orphan gate stayed: %v", g.nets)
	}
}
