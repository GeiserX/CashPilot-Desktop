package e2e

import (
	"slices"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// A Storj node is created with the catalog's stop grace as the container's own stop
// timeout, and with the catalog's entrypoint wrapper that gives the node the same
// grace inside the image's supervisord. Checked on what the daemon was sent.
func TestStorjIsCreatedWithItsStopGrace(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()

	svc, ok := e.Catalog.Get("storj")
	if !ok {
		t.Fatal("storj is missing from the catalog")
	}
	if len(svc.Docker.Entrypoint) == 0 || svc.Docker.StopTimeout != 300 {
		t.Fatalf("the vendored storj entry lost its grace: entrypoint=%v stop_timeout=%d", svc.Docker.Entrypoint, svc.Docker.StopTimeout)
	}

	creds := map[string]string{
		"WALLET":       "0x0000000000000000000000000000000000000000",
		"EMAIL":        "someone@example.test",
		"ADDRESS":      "node.example.test:28967",
		"STORAGE":      "1TB",
		"IDENTITY_DIR": t.TempDir(),
		"STORAGE_DIR":  t.TempDir(),
	}
	if _, err := e.Manager.Deploy(ctx, "storj", creds); err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	container, ok := e.Docker.Container("cashpilot-storj")
	if !ok {
		t.Fatal("the daemon has no cashpilot-storj container")
	}
	if container.StopTimeout == nil || *container.StopTimeout != 300 {
		t.Errorf("container stop timeout = %v, want the catalog's 300", container.StopTimeout)
	}
	if !slices.Equal(container.Entrypoint, svc.Docker.Entrypoint) {
		t.Errorf("entrypoint = %v, want the catalog's %v", container.Entrypoint, svc.Docker.Entrypoint)
	}
}

// An entry without an entrypoint keeps the image's, and still gets the runtime's
// default grace rather than the daemon's 10 seconds.
func TestAnEarnerWithoutAWrapperKeepsTheImagesEntrypoint(t *testing.T) {
	e := newEnv(t)
	if _, err := e.Manager.Deploy(e.ctx(), "honeygain", honeygainCreds); err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	container, ok := e.Docker.Container("cashpilot-honeygain")
	if !ok {
		t.Fatal("the daemon has no cashpilot-honeygain container")
	}
	if container.Entrypoint != nil {
		t.Errorf("entrypoint = %v, want the image's own (none sent)", container.Entrypoint)
	}
	if container.StopTimeout == nil || *container.StopTimeout != 30 {
		t.Errorf("container stop timeout = %v, want the runtime's default 30", container.StopTimeout)
	}
}

// Mysterium runs in its own namespace on the fenced network, under runc. UI_ADDRESS
// left blank publishes the WebUI on loopback only, and UDP_PORTS left blank
// publishes the default range 1:1 and hands it to the node.
func TestMysteriumDeploysBehindTheFenceWithItsDefaults(t *testing.T) {
	e := newEnv(t)
	if _, err := e.Manager.Deploy(e.ctx(), "mysterium", map[string]string{}); err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	container, ok := e.Docker.Container("cashpilot-mysterium")
	if !ok {
		t.Fatal("the daemon has no cashpilot-mysterium container")
	}
	if container.NetworkMode != runtime.FenceNetwork {
		t.Errorf("network mode = %q, want %s", container.NetworkMode, runtime.FenceNetwork)
	}
	if container.Runtime != "runc" {
		t.Errorf("runtime = %q, want runc", container.Runtime)
	}
	if ui := container.PortBindings["4449/tcp"]; len(ui) != 1 || ui[0].HostIP != "127.0.0.1" || ui[0].HostPort != "4449" {
		t.Errorf("4449/tcp bindings = %+v, want 127.0.0.1:4449 only", ui)
	}
	udp := 0
	for port, b := range container.PortBindings {
		if strings.HasSuffix(port, "/udp") {
			udp++
			if len(b) != 1 || b[0].HostPort+"/udp" != port {
				t.Errorf("%s bindings = %+v, want the same port on the host", port, b)
			}
		}
	}
	if udp != 30 {
		t.Errorf("published %d UDP ports, want the 30 of 23000:23029", udp)
	}
	if !slices.Contains(container.Cmd, "--udp.ports=23000:23029") {
		t.Errorf("command = %v, want --udp.ports=23000:23029 from the default", container.Cmd)
	}
}

// With LAN isolation off the node would sit on Docker's default bridge, where
// nothing keeps its NET_ADMIN namespace off the LAN. The deploy is refused and
// nothing is created.
func TestMysteriumIsRefusedWithIsolationOff(t *testing.T) {
	e := newEnv(t)
	provider := runtime.NewDockerProvider()
	provider.SetIsolationSetting(func() string { return "off" })
	svc, _ := e.Catalog.Get("mysterium")
	_, err := provider.Deploy(e.ctx(), slughold.MintForTest("mysterium"), runtime.DeploySpec{Slug: "mysterium", Service: svc}, nil)
	if err == nil || !strings.Contains(err.Error(), "only behind the LAN fence") {
		t.Fatalf("err = %v, want a refusal naming the fence", err)
	}
	if _, ok := e.Docker.Container("cashpilot-mysterium"); ok {
		t.Fatal("a container was created for a refused deploy")
	}
}

// Turning isolation off takes the fence's drops away, so the node is stopped first,
// and it cannot be started again until isolation is back on. Ordinary earners keep
// running.
func TestTurningIsolationOffStopsMysteriumAndKeepsItStopped(t *testing.T) {
	e := newEnv(t)
	setting := "auto"
	provider := runtime.NewDockerProvider()
	provider.SetIsolationSetting(func() string { return setting })
	for _, slug := range []string{"mysterium", "honeygain"} {
		svc, _ := e.Catalog.Get(slug)
		creds := map[string]string{}
		if slug == "honeygain" {
			creds = honeygainCreds
		}
		if _, err := provider.Deploy(e.ctx(), slughold.MintForTest(slug), runtime.DeploySpec{Slug: slug, Service: svc, Env: creds}, nil); err != nil {
			t.Fatalf("deploy %s: %v", slug, err)
		}
	}
	if c, _ := e.Docker.Container("cashpilot-mysterium"); c.Labels[runtime.LabelFenceGated] != "true" {
		t.Fatalf("labels = %v, want the fence-gated label", c.Labels)
	}

	setting = "off"
	provider.ReconcileFence(e.ctx())
	if c, _ := e.Docker.Container("cashpilot-mysterium"); c.State == "running" {
		t.Fatal("mysterium is still running with isolation off")
	}
	if c, _ := e.Docker.Container("cashpilot-honeygain"); c.State != "running" {
		t.Fatalf("honeygain state = %q, want it left running", c.State)
	}
	for name, err := range map[string]error{
		"Start":   provider.Start(e.ctx(), slughold.MintForTest("mysterium"), "mysterium"),
		"Restart": provider.Restart(e.ctx(), slughold.MintForTest("mysterium"), "mysterium", 5),
	} {
		if err == nil || !strings.Contains(err.Error(), "only behind the LAN fence") {
			t.Errorf("%s with isolation off: err = %v, want a refusal", name, err)
		}
	}
	if c, _ := e.Docker.Container("cashpilot-mysterium"); c.State == "running" {
		t.Fatal("mysterium was started with isolation off")
	}

	setting = "on"
	if err := provider.Start(e.ctx(), slughold.MintForTest("mysterium"), "mysterium"); err != nil {
		t.Fatalf("Start with isolation on: %v", err)
	}
	if c, _ := e.Docker.Container("cashpilot-mysterium"); c.State != "running" {
		t.Fatalf("state = %q, want running", c.State)
	}
}
