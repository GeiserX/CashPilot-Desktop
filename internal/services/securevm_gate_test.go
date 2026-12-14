package services

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// The Secure VM gate lives in internal/runtime and this package does not
// change for it. These tests drive the manager's own paths, the automatic
// ones too, against the fake daemon, and show that none of them creates or
// starts repocket on this computer while the VM is installed.

func gateHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

type serviceGate struct {
	docker  *harness.Docker
	m       *Manager
	st      *store.Store
	creds   map[string]string
	proxyID int64
	install string
}

func (g *serviceGate) close(t *testing.T) {
	t.Helper()
	doc := `{"schema":1,"install_id":"` + gateHex(t, 16) + `","owner_uid":` + strconv.Itoa(os.Getuid()) + `,"phase":"ready"}`
	if err := os.WriteFile(g.install, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newServiceGate deploys repocket with two copies through the manager, adds a
// proxy and a stopped proxied copy through it, and stops everything. The
// gate is still open.
func newServiceGate(t *testing.T) *serviceGate {
	t.Helper()
	docker := harness.NewDocker()
	t.Cleanup(docker.Close)
	for key, value := range map[string]string{"DOCKER_HOST": docker.Host(), "DOCKER_TLS_VERIFY": "", "DOCKER_CERT_PATH": "", "DOCKER_API_VERSION": "", "CASHPILOT_TUNNEL_IMAGE": "example/cashpilot-tunnel:1.66.0"} {
		t.Setenv(key, value)
	}
	oldReady := runtime.TunnelReadyTimeout
	runtime.TunnelReadyTimeout = 50 * time.Millisecond
	t.Cleanup(func() { runtime.TunnelReadyTimeout = oldReady })
	g := &serviceGate{docker: docker, install: filepath.Join(t.TempDir(), "install.json")}
	t.Cleanup(runtime.SetSecureVMGateForTest(g.install))
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	g.st = st
	cat, err := catalog.LoadEmbedded(os.DirFS(filepath.Join("..", "..")))
	if err != nil {
		t.Fatal(err)
	}
	g.m = NewManager(runtime.NewDockerProvider(), cat, st)
	key := gateHex(t, 16)
	g.creds = map[string]string{
		"RP_EMAIL":   "someone@example.com",
		"RP_API_KEY": key[:8] + "-" + key[8:12] + "-4" + key[13:16] + "-8" + key[17:20] + "-" + key[20:32],
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	two := 2
	if _, err := g.m.DeployWith(ctx, "repocket", g.creds, DeployOptions{Instances: &two}); err != nil {
		t.Fatalf("seed deploy: %v", err)
	}
	if err := st.SaveCredentials("repocket", g.creds); err != nil {
		t.Fatal(err)
	}
	view, err := g.m.SaveProxy(ctx, 0, map[string]string{"name": "Gate", "kind": "http", "host": "198.51.100.7", "port": "3128"})
	if err != nil {
		t.Fatal(err)
	}
	g.proxyID = view.ID
	if err := st.SaveProxiedCopy(slughold.MintForTest("repocket"), g.proxyID, "repocket", nil); err != nil {
		t.Fatal(err)
	}
	pid := strconv.FormatInt(g.proxyID, 10)
	labels := map[string]string{runtime.LabelManaged: "true", runtime.LabelService: "repocket", runtime.LabelVersion: "1", runtime.LabelRuntime: "existing-docker", runtime.LabelProxy: pid}
	tunnel := map[string]string{runtime.LabelRole: runtime.RoleTunnel}
	for k, v := range labels {
		tunnel[k] = v
	}
	svc, _ := cat.Get("repocket")
	docker.Seed(harness.Container{Name: "cashpilot-repocket-p" + pid, Image: svc.Docker.Image, Labels: labels})
	docker.Seed(harness.Container{Name: "cashpilot-tunnel-repocket-p" + pid, Image: "example/cashpilot-tunnel:1.66.0", Labels: tunnel,
		Mounts: []harness.Mount{{Source: "repocket-run", Target: "/run"}}})
	docker.PutVolumeFile("repocket-run", "ready", []byte(`{"ip":"198.51.100.9","country":"NL"}`+"\n"))
	for _, name := range docker.Names() {
		docker.SetState(name, "exited")
	}
	return g
}

var gateStartCall = regexp.MustCompile(`^POST /containers/([^/?]+)/(start|restart|unpause)$`)

// reached lists the creates, starts, restarts and unpauses of a host copy of
// repocket the daemon saw.
func (g *serviceGate) reached() []string {
	ids := map[string]bool{}
	for _, name := range g.docker.Names() {
		c, _ := g.docker.Container(name)
		if _, ok := allow.IsHostCopy(c.Labels, c.Name, c.Image); ok {
			ids[c.ID] = true
		}
	}
	var out []string
	for _, call := range g.docker.CallsWithQuery() {
		path, query, _ := strings.Cut(call, "?")
		if path == "POST /containers/create" {
			for _, kv := range strings.Split(query, "&") {
				if name, ok := strings.CutPrefix(kv, "name="); ok {
					if _, ok := allow.NameSlug(name); ok {
						out = append(out, call)
					}
				}
			}
			continue
		}
		if m := gateStartCall.FindStringSubmatch(path); m != nil {
			if _, ok := allow.NameSlug(m[1]); ok || ids[m[1]] {
				out = append(out, call)
			}
		}
	}
	return out
}

// refusedByGate is the gate's refusal. The proxied paths here mask secrets
// in the runtime's error text and keep only the text, so for them the gate's
// sentence is what is left of it.
func refusedByGate(err error) bool {
	return errors.Is(err, runtime.ErrInSecureVM) || (err != nil && strings.Contains(err.Error(), "can run only in this computer's Secure VM"))
}

type serviceGateRow struct {
	name   string
	prep   func(g *serviceGate)
	call   func(ctx context.Context, g *serviceGate) error
	silent bool // never returns the refusal
	own    bool // the manager's own checks refuse first, gate open or not
}

func serviceGateRows() []serviceGateRow {
	running := func(names ...string) func(g *serviceGate) {
		return func(g *serviceGate) {
			for _, n := range names {
				g.docker.SetState(n, "running")
			}
		}
	}
	proxied := func(g *serviceGate) string { return "cashpilot-repocket-p" + strconv.FormatInt(g.proxyID, 10) }
	return []serviceGateRow{
		{name: "Deploy with two copies", call: func(ctx context.Context, g *serviceGate) error {
			two := 2
			_, err := g.m.DeployWith(ctx, "repocket", g.creds, DeployOptions{Instances: &two})
			return err
		}},
		{name: "DeployRouted", prep: func(g *serviceGate) {
			// A routed deploy is for a service that does not run here yet.
			if err := g.m.Remove(context.Background(), "repocket", false, false); err != nil {
				panic(err)
			}
		}, call: func(ctx context.Context, g *serviceGate) error {
			_, err := g.m.DeployRouted(ctx, "repocket", g.creds, g.proxyID)
			return err
		}},
		{name: "DeployProxied", call: func(ctx context.Context, g *serviceGate) error {
			_, err := g.m.DeployProxied(ctx, "repocket", g.proxyID)
			return err
		}},
		{name: "StartProxied", call: func(ctx context.Context, g *serviceGate) error {
			return g.m.StartProxied(ctx, "repocket", g.proxyID)
		}},
		{name: "Start", call: func(ctx context.Context, g *serviceGate) error { return g.m.Start(ctx, "repocket") }},
		{name: "Restart", call: func(ctx context.Context, g *serviceGate) error { return g.m.Restart(ctx, "repocket") }},
		{name: "StartCopy", call: func(ctx context.Context, g *serviceGate) error { return g.m.StartCopy(ctx, "repocket", 2) }},
		{name: "ProxyTick starts the down copy", silent: true, call: func(ctx context.Context, g *serviceGate) error {
			_, err := g.m.ProxyTick(ctx)
			return err
		}},
		{name: "RestartStuck", prep: running("cashpilot-repocket"), call: func(ctx context.Context, g *serviceGate) error {
			return g.m.RestartStuck(ctx, "repocket", time.Now().Add(-time.Minute), "stuck")
		}},
		{name: "RestartStuckCopy through a proxy", prep: func(g *serviceGate) {
			running("cashpilot-tunnel-repocket-p"+strconv.FormatInt(g.proxyID, 10), proxied(g))(g)
		}, call: func(ctx context.Context, g *serviceGate) error {
			return g.m.RestartStuckCopy(ctx, "repocket", 1, g.proxyID, time.Now().Add(-time.Minute), "stuck")
		}},
		{name: "StartFailedStarts", silent: true, prep: func(g *serviceGate) {
			g.docker.SetStateError("cashpilot-repocket", "port is already allocated")
		}, call: func(ctx context.Context, g *serviceGate) error {
			g.m.StartFailedStarts(ctx)
			return nil
		}},
		{name: "Restore", own: true, call: func(ctx context.Context, g *serviceGate) error {
			_, err := g.m.Restore(ctx, "repocket", g.creds, nil)
			return err
		}},
	}
}

func runServiceRow(t *testing.T, g *serviceGate, row serviceGateRow) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- row.call(ctx, g) }()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatalf("%s hung", row.name)
		return nil
	}
}

func TestGateRefusesEveryHostStartServices(t *testing.T) {
	for _, row := range serviceGateRows() {
		t.Run(row.name, func(t *testing.T) {
			g := newServiceGate(t)
			if row.prep != nil {
				row.prep(g)
			}
			g.docker.ResetCalls()
			g.close(t)
			err := runServiceRow(t, g, row)
			if reached := g.reached(); len(reached) > 0 {
				t.Fatalf("the gate let these through: %v (error %v)", reached, err)
			}
			switch {
			case row.own:
				if err == nil {
					t.Fatal("no error")
				}
			case !row.silent && !refusedByGate(err):
				t.Fatalf("error %v, want ErrInSecureVM", err)
			}
		})
	}
}

// With no install.json the same paths reach the daemon, so the rows above
// prove the gate and not a path that never starts anything.
func TestGateOpenLetsServicesStartThrough(t *testing.T) {
	for _, row := range serviceGateRows() {
		if row.own {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			g := newServiceGate(t)
			if row.prep != nil {
				row.prep(g)
			}
			g.docker.ResetCalls()
			err := runServiceRow(t, g, row)
			if refusedByGate(err) {
				t.Fatalf("refused with the gate open: %v", err)
			}
			if len(g.reached()) == 0 {
				t.Fatalf("nothing reached the daemon (error %v): %v", err, g.docker.CallsWithQuery())
			}
		})
	}
}
