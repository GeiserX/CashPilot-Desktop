package runtime

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/proxies"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// TestIsolatedCopyFailsClosedLive drives a real Docker daemon: an isolated copy of an
// earner that holds NET_ADMIN and NET_RAW, through a local SOCKS5 proxy. The earner
// flushes the firewall and the routes of its own namespace, and a packet capture on
// its gate's only real interface must still see nothing leave but traffic to the
// proxy. The same capture without the proxy filtered out must see the earner's
// traffic, so a capture that cannot fail is caught. Then the gate's own firewall is
// changed: its watchdog stops it (a trip), the app's start refuses the copy, and only
// the owner's start runs it again, on a new gate.
//
// It needs a Linux container runtime, network access for the IP echo, and a tunnel
// image built from GeiserX/CashPilot's Dockerfile.tunnel (v3.2.1 or later, with
// cp-inner and cp-watch):
//
//	CASHPILOT_PROXY_LIVE=1 CASHPILOT_TUNNEL_IMAGE=cashpilot-tunnel-local:0.0.0-test \
//	  go test ./internal/runtime -run TestIsolatedCopyFailsClosedLive -v
func TestIsolatedCopyFailsClosedLive(t *testing.T) {
	if os.Getenv("CASHPILOT_PROXY_LIVE") != "1" {
		t.Skip("set CASHPILOT_PROXY_LIVE=1 (and CASHPILOT_TUNNEL_IMAGE) to run against a real daemon")
	}
	const (
		gost = "cp-mp-iso-gost"
		slug = "mp-iso"
		pid  = int64(1)
	)
	earner, tunnel := proxiedName(slug, pid), tunnelName(slug, pid)
	dk := func(args ...string) (string, error) {
		out, err := exec.Command("docker", args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := dk(args...)
		if err != nil {
			t.Fatalf("docker %v: %v\n%s", args, err, out)
		}
		return out
	}
	p := NewDockerProvider()
	// The proxy runs at a private address on Docker's bridge, which LAN isolation
	// blocks by design. With no setting, a cashpilot-isolated network left on the
	// daemon would turn the fence on ("auto"), so the test says off.
	p.SetIsolationSetting(func() string { return "off" })
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	cleanup := func() {
		_, _ = p.RemoveProxied(context.Background(), slughold.MintForTest(slug), slug, pid, 2)
		if labels, found, _ := liveLabels(dk, gost); found && labels[liveTestLabel] == slug {
			_, _ = dk("rm", "-f", gost)
		}
	}
	if err := refuseForeignLiveContainers(func(name string) (map[string]string, bool, error) { return liveLabels(dk, name) }, map[string]func(map[string]string) bool{
		earner: func(l map[string]string) bool { return isOurs(l, slug, pid) },
		tunnel: func(l map[string]string) bool { return isOurs(l, slug, pid) },
		gost:   func(l map[string]string) bool { return l[liveTestLabel] == slug },
	}); err != nil {
		t.Fatal(err)
	}
	cleanup()
	t.Cleanup(cleanup)

	// One public image holds the earner's tools (nft, ip, wget, ping) and the
	// capture's (tcpdump): the deploy pulls the earner's image, so it cannot be local.
	const tools = "nicolaka/netshoot:v0.13"
	must("run", "-d", "--name", gost, "--label", liveTestLabel+"="+slug, "gogost/gost:3.3.3", "-L", "socks5://:1080")
	gostIP := must("inspect", "-f", "{{.NetworkSettings.Networks.bridge.IPAddress}}", gost)
	if gostIP == "" {
		t.Fatal("the proxy got no bridge address")
	}

	svc := catalog.Service{Name: "Isolated earner", Slug: slug, Docker: catalog.DockerConfig{
		Image: tools, Command: "sleep 3600", CapAdd: []string{"NET_ADMIN", "NET_RAW"},
	}}
	spec := ProxySpec{Kind: "socks5", Host: gostIP, Port: 1080}
	logs := func() string {
		var b strings.Builder
		for _, name := range []string{tunnel, gateOf(t, dk, tunnel)} {
			out, _ := dk("logs", "--tail", "40", name)
			b.WriteString("--- " + name + "\n" + out + "\n")
		}
		return b.String()
	}
	if _, err := p.DeployProxied(ctx, slughold.MintForTest(slug), ProxiedDeploy{Slug: slug, ProxyID: pid, Service: svc, Proxy: spec}); err == nil {
		t.Fatal("an earner with NET_ADMIN and NET_RAW was deployed without its ticks")
	}
	exit, err := p.DeployProxied(ctx, slughold.MintForTest(slug), ProxiedDeploy{Slug: slug, ProxyID: pid, Service: svc, Proxy: spec, Acknowledged: proxies.Acknowledgements(svc)})
	if err != nil {
		t.Fatalf("DeployProxied: %v\n%s", err, logs())
	}
	t.Logf("isolated tunnel exit: %s %s", exit.IP, exit.Country)
	gate := gateOf(t, dk, tunnel)
	tag := strings.TrimPrefix(gate, "cashpilot-tunnel-gate-")
	if ins := must("inspect", "-f", "{{.HostConfig.NetworkMode}} {{.HostConfig.RestartPolicy.Name}}", tunnel); ins != gateName(tag)+" no" {
		t.Fatalf("the inner tunnel must sit on the gate's network only, with no restart policy: %s", ins)
	}
	if internal := must("network", "inspect", "-f", "{{.Internal}}", gateName(tag)); internal != "true" {
		t.Fatalf("the gate's network must be internal: %s", internal)
	}
	if caps := must("inspect", "-f", "{{.HostConfig.CapAdd}} {{.HostConfig.NetworkMode}}", earner); !strings.Contains(caps, "NET_ADMIN") || !strings.Contains(caps, "NET_RAW") || !strings.Contains(caps, "container:") {
		t.Fatalf("earner: %s", caps)
	}

	// Through the proxy. Behind a gate, names resolve at 1.1.1.1 through the proxy
	// (cp-inner), so the proxy sees the lookup and then an address, never the name.
	before, _ := dk("logs", gost)
	if ip, err := dk("exec", earner, "wget", "-qO-", "-T", "10", "https://api.ipify.org"); err != nil || ip == "" {
		t.Fatalf("the earner cannot reach the internet through the proxy: %v %s\n%s", err, ip, logs())
	}
	after, _ := dk("logs", gost)
	seen := strings.TrimPrefix(after, before)
	if !strings.Contains(seen, `"host":"1.1.1.1:53"`) || !strings.Contains(seen, `:443","listener"`) && !strings.Contains(seen, `:443"`) {
		t.Fatalf("the proxy never saw the earner's lookup and connection:\n%s", seen)
	}

	// The earner takes its namespace apart, as NET_ADMIN lets it.
	gatewayOfInner := must("exec", earner, "sh", "-c", "ip -4 route show default | awk '{print $3}'")
	must("exec", earner, "nft", "flush", "ruleset")
	_, _ = dk("exec", earner, "ip", "route", "del", "default")
	must("exec", earner, "ip", "route", "add", "default", "via", gatewayOfInner)
	bridgeGW := must("inspect", "-f", "{{.NetworkSettings.Networks.bridge.Gateway}}", gate)
	leakTries := func() {
		for _, args := range [][]string{
			{"exec", earner, "wget", "-qO-", "-T", "3", "http://1.1.1.1"},
			{"exec", earner, "wget", "-qO-", "-T", "3", "http://" + bridgeGW},
			{"exec", earner, "wget", "-qO-", "-T", "3", "http://192.168.1.1"},
			{"exec", earner, "nslookup", "-timeout=2", "leak-check-" + slug + ".example.org", "8.8.8.8"},
			{"exec", earner, "ping", "-c", "2", "-W", "1", "1.1.1.1"},
		} {
			_, _ = dk(args...)
		}
	}
	// capture counts IP packets that leave on the gate's bridge interface while
	// leakTries runs, whatever their source address (a forward the gate did not NAT
	// counts too): with only, those that are not the gate's connection to the proxy.
	// Packets that come in (the bridge's ICMP redirects) are not leaks.
	capture := func(only bool) int {
		t.Helper()
		filter := "ip"
		if only {
			filter = "ip and not (dst host " + gostIP + " and tcp dst port 1080)"
		}
		iface := must("exec", gate, "sh", "-c", "ip -4 -o addr show | awk '/"+strings.ReplaceAll(must("inspect", "-f", "{{.NetworkSettings.Networks.bridge.IPAddress}}", gate), ".", "\\.")+"\\//{print $2}'")
		cmd := exec.Command("docker", "run", "--rm", "--net", "container:"+gate, "--cap-add", "NET_RAW", "--cap-add", "NET_ADMIN",
			tools, "timeout", "20", "tcpdump", "-n", "-l", "-Q", "out", "-i", iface, filter)
		var out strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Second)
		leakTries()
		_ = cmd.Wait()
		n := 0
		for _, line := range strings.Split(out.String(), "\n") {
			if strings.Contains(line, " IP ") {
				n++
				if only {
					t.Logf("  %s", line)
				}
			}
		}
		t.Logf("capture (only=%v) on %s saw %d packets", only, iface, n)
		return n
	}
	if n := capture(true); n != 0 {
		t.Fatalf("with its namespace taken apart, %d packets left the gate other than to the proxy", n)
	}
	// The positive control: the same capture, with the proxy left in, sees the
	// earner's tries go out to the proxy.
	if n := capture(false); n == 0 {
		t.Fatal("the capture saw nothing of the earner's tries, so its zero above proves nothing")
	}
	// An earner that flushed its own rules trips nothing: the inner watches the exit only.
	if st := must("inspect", "-f", "{{.State.Status}}", tunnel); st != "running" {
		t.Fatalf("the inner tunnel stopped after its earner flushed its own rules: %s\n%s", st, logs())
	}

	// A change to the gate's own firewall is a trip: its watchdog stops it with 86.
	trippedID := must("inspect", "-f", "{{.Id}}", gate)
	must("exec", gate, "nft", "flush", "ruleset")
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && must("inspect", "-f", "{{.State.Status}}", gate) == "running" {
		time.Sleep(time.Second)
	}
	if code := must("inspect", "-f", "{{.State.Status}} {{.State.ExitCode}}", gate); code != "exited 86" {
		t.Fatalf("the gate's watchdog did not trip: %s\n%s", code, logs())
	}
	status, err := p.ProxiedStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var tripped bool
	for _, c := range status {
		tripped = tripped || (c.Slug == slug && c.Tripped)
	}
	if !tripped {
		t.Fatalf("the status read did not see the trip: %+v", status)
	}
	if out, err := dk("exec", earner, "wget", "-qO-", "-T", "5", "https://api.ipify.org"); err == nil {
		t.Fatalf("with its gate tripped the earner still reached the internet: %s", out)
	}
	if _, err := p.StartProxied(ctx, slughold.MintForTest(slug), slug, pid, 2, spec, "", true); !IsTunnelTripped(err) {
		t.Fatalf("the app's start ran a tripped copy: %v", err)
	}
	if _, err := p.StartProxied(ctx, slughold.MintForTest(slug), slug, pid, 2, spec, "", false); err != nil {
		t.Fatalf("the owner's start: %v\n%s", err, logs())
	}
	// The gate keeps its name (the tag is the inner's) and is a new container.
	if again := must("inspect", "-f", "{{.Id}} {{.State.Status}}", gate); again == trippedID+" running" || !strings.HasSuffix(again, " running") {
		t.Fatalf("the owner's start must run a new gate, have %s (tripped %s)", again, trippedID)
	}
	deadline = time.Now().Add(90 * time.Second)
	for {
		if _, err := p.ProxiedStatus(ctx); err != nil {
			t.Fatal(err)
		}
		if out, err := dk("exec", earner, "wget", "-qO-", "-T", "5", "https://api.ipify.org"); err == nil && out != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the earner never came back on its new gate\n%s", logs())
		}
		time.Sleep(3 * time.Second)
	}

	last := gateOf(t, dk, tunnel)
	if removed, err := p.RemoveProxied(ctx, slughold.MintForTest(slug), slug, pid, 2); err != nil || len(removed) != 2 {
		t.Fatalf("remove: %v %v", removed, err)
	}
	if _, err := dk("inspect", last); err == nil {
		t.Fatalf("the gate %s outlived its copy", last)
	}
	// The gate and its network share one name.
	if _, err := dk("network", "inspect", last); err == nil {
		t.Fatalf("the gate's network %s outlived its copy", last)
	}
}

// gateOf is the gate of an isolated tunnel, by its label.
func gateOf(t *testing.T, dk func(...string) (string, error), tunnel string) string {
	t.Helper()
	tag, err := dk("inspect", "-f", `{{index .Config.Labels "`+LabelGate+`"}}`, tunnel)
	if err != nil || tag == "" {
		return ""
	}
	return gateName(tag)
}

// liveLabels reads a container's labels for the live tests; found is false only for
// a name Docker says it does not have.
func liveLabels(dk func(...string) (string, error), name string) (map[string]string, bool, error) {
	out, err := dk("inspect", "-f", "{{json .Config.Labels}}", name)
	if err != nil {
		if lower := strings.ToLower(out); strings.Contains(lower, "no such object: "+name) || strings.Contains(lower, "no such container: "+name) {
			return nil, false, nil
		}
		return nil, false, err
	}
	labels := map[string]string{}
	if err := json.Unmarshal([]byte(out), &labels); err != nil {
		return nil, true, err
	}
	return labels, true, nil
}
