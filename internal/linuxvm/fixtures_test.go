package linuxvm

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"
)

// The fixtures use the design's 10.213.0.x and the documentation ranges
// only, and build every key at run time: nothing here looks like a secret.

const (
	fixtureUID     = 1000
	fixtureBootID  = "00000000-0000-4000-8000-000000000001"
	fixtureUptime  = 5000.0
	fixtureGen     = 3
	fixtureNetBase = "10.213.0"
)

var fixtureInstallID = strings.Repeat("ab", 16)

// keyFixture is a 43-character base64url key made from a counter.
func keyFixture(t *testing.T, n uint64) string {
	t.Helper()
	b := make([]byte, 32)
	binary.BigEndian.PutUint64(b, n)
	k := base64.RawURLEncoding.EncodeToString(b)
	if len(k) != 43 {
		t.Fatalf("key fixture is %d characters", len(k))
	}
	return k
}

func intp(v int) *int              { return &v }
func floatp(v float64) *float64    { return &v }
func boolp(v bool) *bool           { return &v }
func routep(dev, gw string) *Route { return &Route{Dev: dev, Gateway: gw} }

// installFixture is install.json of a finished install by this user.
func installFixture(t *testing.T) Install {
	t.Helper()
	return Install{
		Schema: 1, InstallID: fixtureInstallID, OwnerUID: intp(fixtureUID), Phase: PhaseReady, Step: "ready",
		InstallPID: intp(4242), BootID: fixtureBootID, ScriptSHA: ScriptSHA256,
		WorkerURL: "http://" + fixtureNetBase + ".6:8081", NetBase: fixtureNetBase,
		RAMMB: intp(2048), CPUs: intp(2), DiskGB: intp(20),
		Ledger: Ledger{PkgManager: "apt", Pkgs: []string{"qemu-system-x86"}, IPForwardWas: intp(0), HostFirewallStarted: boolp(true)},
	}
}

// proofLinesFixture is a green Desktop proof as the script writes its lines
// (selftest_once and guest_layers), with two host addresses, so the host id
// repeats, and the two information lines.
func proofLinesFixture() []string {
	return []string{
		"ok    host 192.0.2.10:47801 blocked (reachable from outside the fence)",
		"ok    host 198.51.100.7:47801 blocked (reachable from outside the fence)",
		"ok    host-veth 10.213.0.5:47801 blocked (reachable from outside the fence)",
		"ok    namespace-gateway 10.213.0.1:22 blocked (reachable from outside the fence)",
		"ok    lan-gateway 192.0.2.1:53 blocked (reachable from outside the fence)",
		"skip  lan-device 192.0.2.20:445 blocked, but proves nothing: no answer from outside the fence either (blocked)",
		"ok    metadata 192.0.2.254:80 blocked (reachable from outside the fence)",
		"ok    desktop-worker http://10.213.0.6:8081/api/status answered with a client id",
		"ok    internet https://example.org/ by name",
		"ok    gVisor registered in the guest (runc runsc-hostnet )",
		"      managed containers: 1",
		"ok    the guest's own LAN fence (table ip cashpilot) is in place",
		"      worker health: ok",
	}
}

// statusFixture is status.json of a guard that passed 30 s ago, with a green
// proof of the gen in force that saw one earner.
func statusFixture(t *testing.T) GuardStatus {
	t.Helper()
	s := GuardStatus{
		Schema: 1, InstallID: fixtureInstallID, BootID: fixtureBootID, CheckedAt: 1796000000,
		CheckedUp: floatp(fixtureUptime - 30), Gen: fixtureGen,
		Tap: TapUp, Guest: GuestRunning, HostRules: RulesOK,
		InternetOKUp: floatp(fixtureUptime - 40), GuestInternetUp: floatp(fixtureUptime - 20),
		Path:  GuestPath{Uplink: "eth0", Gateway: "192.0.2.1", MainDefault: routep("eth0", "192.0.2.1"), Addrs: []string{"192.0.2.10", "198.51.100.7"}},
		Cuts:  []Cut{{At: 1795990000, Reason: "the network changed; the guard checks the new network"}},
		Proof: &ProofJSON{CheckedAt: 1795999000, Gen: fixtureGen, OK: true, Earners: intp(1), Lines: proofLinesFixture()},
	}
	s.Guard.State, s.Guard.Reason = GuardOK, "match"
	return s
}

// heldReadingsFixture is every fact the held row needs, all good.
func heldReadingsFixture(t *testing.T) Readings {
	t.Helper()
	in, s := installFixture(t), statusFixture(t)
	return Readings{
		Arch: "amd64", KVM: true, Systemd: true, DesktopDir: true,
		Install: &in, Status: &s,
		UID: fixtureUID, BootID: fixtureBootID, Uptime: fixtureUptime, UptimeOK: true,
		Host:   &HostView{MainDefault: routep("eth0", "192.0.2.1"), Addrs: []string{"192.0.2.10", "198.51.100.7"}},
		Worker: &WorkerStatus{ClientID: "desktop-secure-vm-id", DockerAvailable: true}, WorkerAge: 3e9,
		ListingOK: true, Managed: 1,
	}
}

// clone deep-copies r, so one case's flip never leaks into the next.
func clone(r Readings) Readings {
	if r.Install != nil {
		in := *r.Install
		if in.OwnerUID != nil {
			in.OwnerUID = intp(*in.OwnerUID)
		}
		r.Install = &in
	}
	if r.Status != nil {
		s := *r.Status
		if s.CheckedUp != nil {
			s.CheckedUp = floatp(*s.CheckedUp)
		}
		if s.GuestInternetUp != nil {
			s.GuestInternetUp = floatp(*s.GuestInternetUp)
		}
		s.Path.Addrs = append([]string(nil), s.Path.Addrs...)
		if s.Path.MainDefault != nil {
			s.Path.MainDefault = routep(s.Path.MainDefault.Dev, s.Path.MainDefault.Gateway)
		}
		if s.Proof != nil {
			p := *s.Proof
			if p.Earners != nil {
				p.Earners = intp(*p.Earners)
			}
			p.Lines = append([]string(nil), p.Lines...)
			s.Proof = &p
		}
		r.Status = &s
	}
	if r.Host != nil {
		h := *r.Host
		h.Addrs = append([]string(nil), h.Addrs...)
		if h.MainDefault != nil {
			h.MainDefault = routep(h.MainDefault.Dev, h.MainDefault.Gateway)
		}
		r.Host = &h
	}
	if r.Worker != nil {
		w := *r.Worker
		r.Worker = &w
	}
	return r
}
