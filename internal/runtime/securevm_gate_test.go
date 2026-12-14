package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// randomHex is n random bytes in hex: install ids and test keys are made at
// run time, never written in the source.
func randomHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// writeGateInstall writes install.json as root does, for owner in phase.
func writeGateInstall(t *testing.T, path string, owner int, phase string) string {
	t.Helper()
	id := randomHex(t, 16)
	doc := `{"schema":1,"install_id":"` + id + `","owner_uid":` + strconv.Itoa(owner) + `,"phase":"` + phase + `"}`
	if err := os.WriteFile(path, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	return id
}

// repocketService is the catalog's repocket, and settings for it made at run
// time.
func repocketService(t *testing.T) (catalog.Service, map[string]string) {
	t.Helper()
	cat, err := catalog.LoadEmbedded(os.DirFS(filepath.Join("..", "..")))
	if err != nil {
		t.Fatal(err)
	}
	svc, ok := cat.Get("repocket")
	if !ok {
		t.Fatal("no repocket in the catalog")
	}
	key := randomHex(t, 16)
	env := map[string]string{
		"RP_EMAIL":   "someone@example.com",
		"RP_API_KEY": key[:8] + "-" + key[8:12] + "-4" + key[13:16] + "-8" + key[17:20] + "-" + key[20:32],
	}
	return svc, env
}

// gateFixture is the fake daemon with repocket deployed by Desktop (two
// copies, a proxied copy and its tunnel), all stopped, and three containers
// another program made: one from Desktop's compose file, one named like a
// copy with no labels, and a custom service on repocket's image. The gate
// reads install.json at install.
type gateFixture struct {
	docker  *harness.Docker
	p       *DockerProvider
	svc     catalog.Service
	env     map[string]string
	install string
	seeded  map[string]string // name -> ID of the three foreign containers
}

const (
	gateProxyID = int64(1)
	gateOwnIP   = "192.0.2.1"
)

func gateProxy() ProxySpec { return ProxySpec{Kind: "http", Host: "proxy.example", Port: 3128} }

func newGateFixture(t *testing.T) *gateFixture {
	t.Helper()
	docker := startHarnessDocker(t)
	withTestTunnel(t)
	f := &gateFixture{docker: docker, install: filepath.Join(t.TempDir(), "install.json"), seeded: map[string]string{}}
	t.Cleanup(SetSecureVMGateForTest(f.install))
	f.svc, f.env = repocketService(t)
	f.p = NewDockerProvider()
	f.p.SetIsolationSetting(func() string { return "on" })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, n := range []int{1, 2} {
		if _, err := f.p.Deploy(ctx, slughold.MintForTest("repocket"), DeploySpec{Slug: "repocket", Service: f.svc, Env: f.env, Instance: n}, nil); err != nil {
			t.Fatalf("seed deploy of copy %d: %v", n, err)
		}
	}
	// A proxied copy and its tunnel, as a proxied deploy leaves them. The
	// tunnel's /run is a volume, so its ready file can be read back.
	earner := containerLabels("repocket", 1)
	earner[LabelProxy] = "1"
	docker.Seed(harness.Container{Name: proxiedName("repocket", gateProxyID), Image: f.svc.Docker.Image, Labels: earner})
	tunnel := sidecarCreate(tunnelName("repocket", gateProxyID), "repocket", ptr(gateProxyID), "example/cashpilot-tunnel:1.66.0", "").Config.Labels
	docker.Seed(harness.Container{Name: tunnelName("repocket", gateProxyID), Image: "example/cashpilot-tunnel:1.66.0", Labels: tunnel,
		Mounts: []harness.Mount{{Source: "repocket-p1-run", Target: "/run"}}})
	docker.PutVolumeFile("repocket-p1-run", "ready", []byte(`{"ip":"198.51.100.9","country":"NL"}`+"\n"))

	digest := "sha256:" + randomHex(t, 32)
	f.seeded["compose"] = docker.Seed(harness.Container{Name: "pawns-from-compose", Image: "busybox:1",
		Labels: map[string]string{LabelManaged: "true", LabelService: "repocket", LabelVersion: "1", labelDeployedBy: "compose"}})
	f.seeded["unlabelled"] = docker.Seed(harness.Container{Name: "cashpilot-repocket-2-old", Image: "busybox:1"})
	f.seeded["custom"] = docker.Seed(harness.Container{Name: "cashpilot-custom-x", Image: "repocket/repocket@" + digest,
		Labels: map[string]string{LabelManaged: "true", LabelService: "custom-x", LabelCustom: "true", LabelRuntime: desktopRuntime}})
	for _, name := range docker.Names() {
		docker.SetState(name, "exited")
	}
	docker.ResetCalls()
	return f
}

func ptr[T any](v T) *T { return &v }

// close writes install.json for this user, ready.
func (f *gateFixture) close(t *testing.T) { writeGateInstall(t, f.install, os.Getuid(), "ready") }

// repocketReached lists the creates, starts, restarts and unpauses of a host
// copy of repocket that reached the fake daemon since the last ResetCalls.
func (f *gateFixture) repocketReached() []string {
	ids := map[string]bool{}
	for _, name := range f.docker.Names() {
		c, _ := f.docker.Container(name)
		if _, ok := allow.IsHostCopy(c.Labels, c.Name, c.Image); ok {
			ids[c.ID] = true
		}
	}
	var out []string
	for _, call := range f.docker.CallsWithQuery() {
		method, rest, _ := strings.Cut(call, " ")
		if method != "POST" {
			continue
		}
		path, query, _ := strings.Cut(rest, "?")
		if path == "/containers/create" {
			name := ""
			for _, kv := range strings.Split(query, "&") {
				if v, ok := strings.CutPrefix(kv, "name="); ok {
					name = v
				}
			}
			if _, ok := allow.NameSlug(name); ok {
				out = append(out, call)
			}
			continue
		}
		m := gatedStart.FindStringSubmatch(path)
		if m == nil {
			continue
		}
		if _, ok := allow.NameSlug(m[2]); ok || ids[m[2]] {
			out = append(out, call)
		}
	}
	return out
}

// gateRow is one host path that may start repocket.
type gateRow struct {
	name string
	// prep readies the fixture, with the gate still open.
	prep func(t *testing.T, f *gateFixture)
	call func(ctx context.Context, f *gateFixture) error
	// silent paths never return an error; the calls show the refusal.
	silent bool
	// own: Desktop's own checks refuse repocket here before any Docker
	// write, with the gate open too, so only "nothing reached" is shown.
	own bool
}

func gateRows() []gateRow {
	stopTimeout := func(f *gateFixture) int { return StopTimeoutSeconds(f.svc) }
	return []gateRow{
		{name: "Deploy", call: func(ctx context.Context, f *gateFixture) error {
			_, err := f.p.Deploy(ctx, slughold.MintForTest("repocket"), DeploySpec{Slug: "repocket", Service: f.svc, Env: f.env}, nil)
			return err
		}},
		{name: "Deploy copy 2", call: func(ctx context.Context, f *gateFixture) error {
			_, err := f.p.Deploy(ctx, slughold.MintForTest("repocket"), DeploySpec{Slug: "repocket", Service: f.svc, Env: f.env, Instance: 2}, nil)
			return err
		}},
		{name: "Deploy puts back a running copy", prep: func(t *testing.T, f *gateFixture) {
			f.docker.SetState("cashpilot-repocket", "running")
		}, call: func(ctx context.Context, f *gateFixture) error {
			_, err := f.p.Deploy(ctx, slughold.MintForTest("repocket"), DeploySpec{Slug: "repocket", Service: f.svc, Env: f.env}, nil)
			return err
		}},
		{name: "DeployProxied", call: func(ctx context.Context, f *gateFixture) error {
			_, err := f.p.DeployProxied(ctx, slughold.MintForTest("repocket"), ProxiedDeploy{Slug: "repocket", ProxyID: 2, Service: f.svc, Env: f.env, Proxy: gateProxy(), OwnIP: gateOwnIP})
			return err
		}},
		{name: "StartProxied", call: func(ctx context.Context, f *gateFixture) error {
			_, err := f.p.StartProxied(ctx, slughold.MintForTest("repocket"), "repocket", gateProxyID, stopTimeout(f), gateProxy(), gateOwnIP, false)
			return err
		}},
		{name: "RestartProxied", prep: func(t *testing.T, f *gateFixture) {
			f.docker.SetState(tunnelName("repocket", gateProxyID), "running")
			f.docker.SetState(proxiedName("repocket", gateProxyID), "running")
		}, call: func(ctx context.Context, f *gateFixture) error {
			return f.p.RestartProxied(ctx, slughold.MintForTest("repocket"), "repocket", gateProxyID, stopTimeout(f))
		}},
		{name: "Start", call: func(ctx context.Context, f *gateFixture) error {
			return f.p.Start(ctx, slughold.MintForTest("repocket"), "repocket")
		}},
		{name: "Restart", call: func(ctx context.Context, f *gateFixture) error {
			return f.p.Restart(ctx, slughold.MintForTest("repocket"), "repocket", stopTimeout(f))
		}},
		{name: "StartCopy", call: func(ctx context.Context, f *gateFixture) error {
			return f.p.StartCopy(ctx, slughold.MintForTest("repocket"), "repocket", 2)
		}},
		{name: "RestartCopy", call: func(ctx context.Context, f *gateFixture) error {
			return f.p.RestartCopy(ctx, slughold.MintForTest("repocket"), "repocket", 2, stopTimeout(f))
		}},
		{name: "RestoreState", own: true, call: func(ctx context.Context, f *gateFixture) error {
			_, err := f.p.RestoreState(ctx, slughold.MintForTest("repocket"), RestoreRequest{Spec: DeploySpec{Slug: "repocket", Service: f.svc, Env: f.env}})
			return err
		}},
		{name: "RecoverSetAside", silent: true, prep: func(t *testing.T, f *gateFixture) {
			f.p.SetSettlingDir(t.TempDir())
			f.docker.Rename("cashpilot-repocket", "cashpilot-repocket-replaced")
			if err := f.p.settling.mark("cashpilot-repocket"); err != nil {
				t.Fatal(err)
			}
		}, call: func(ctx context.Context, f *gateFixture) error {
			f.p.RecoverSetAside(ctx)
			return nil
		}},
		{name: "fence-gated start", silent: true, prep: func(t *testing.T, f *gateFixture) {
			// Deployed as fence-gated nodes are: no restart policy, so the
			// reconcile starts them once the fence is applied.
			f.docker.SetRestartPolicy("cashpilot-repocket", "no")
			f.docker.SetRestartPolicy("cashpilot-repocket-2", "no")
			f.p.SetFenceGated(func(slug string) bool { return slug == "repocket" })
			f.p.SetGatedStoppedFile(filepath.Join(t.TempDir(), "stopped"))
		}, call: func(ctx context.Context, f *gateFixture) error {
			f.p.ReconcileFence(ctx)
			return nil
		}},
		{name: "LAN fence reattach", silent: true, prep: func(t *testing.T, f *gateFixture) {
			f.docker.SetNetworkID("cashpilot-repocket", FenceNetwork, "net-gone")
			f.docker.SetStateError("cashpilot-repocket", "network net-gone not found")
		}, call: func(ctx context.Context, f *gateFixture) error {
			_, err := f.p.EnableFence(ctx)
			return err
		}},
		{name: "unpause", call: func(ctx context.Context, f *gateFixture) error {
			cli, err := NewDockerClient()
			if err != nil {
				return err
			}
			defer cli.Close()
			_, err = cli.ContainerUnpause(ctx, "cashpilot-repocket", client.ContainerUnpauseOptions{})
			return err
		}},
	}
}

// runRow runs one row under a 5 s context, and fails the test when it hangs.
func runRow(t *testing.T, f *gateFixture, row gateRow) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- row.call(ctx, f) }()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatalf("%s hung: the gate deadlocked", row.name)
		return nil
	}
}

func TestGateRefusesEveryHostStart(t *testing.T) {
	for _, row := range gateRows() {
		t.Run(row.name, func(t *testing.T) {
			f := newGateFixture(t)
			if row.prep != nil {
				row.prep(t, f)
			}
			f.docker.ResetCalls()
			f.close(t)
			err := runRow(t, f, row)
			if reached := f.repocketReached(); len(reached) > 0 {
				t.Fatalf("the gate let these through: %v (error %v)", reached, err)
			}
			switch {
			case row.own:
				if err == nil {
					t.Fatal("no error")
				}
			case !row.silent && !errors.Is(err, ErrInSecureVM):
				t.Fatalf("error %v, want ErrInSecureVM", err)
			}
		})
	}
}

// The same paths reach the daemon with no install.json, after Undo
// (phase removed) and for another user's VM. Without this a path that never
// reached a start would pass the test above.
func TestGateOpenLetsEveryHostStartThrough(t *testing.T) {
	opens := map[string]func(t *testing.T, path string){
		"no install.json": func(*testing.T, string) {},
		"phase removed":   func(t *testing.T, path string) { writeGateInstall(t, path, os.Getuid(), "removed") },
		"another user":    func(t *testing.T, path string) { writeGateInstall(t, path, os.Getuid()+1, "ready") },
	}
	for open, write := range opens {
		for _, row := range gateRows() {
			if row.own {
				continue
			}
			t.Run(open+"/"+row.name, func(t *testing.T) {
				f := newGateFixture(t)
				if row.prep != nil {
					row.prep(t, f)
				}
				f.docker.ResetCalls()
				write(t, f.install)
				err := runRow(t, f, row)
				if errors.Is(err, ErrInSecureVM) {
					t.Fatalf("refused with the gate open: %v", err)
				}
				if len(f.repocketReached()) == 0 {
					t.Fatalf("nothing reached the daemon (error %v); calls %v", err, f.docker.CallsWithQuery())
				}
			})
		}
	}
}

// The three containers another program made are refused at a start by ID:
// by their label, their name and their image. The refusal costs exactly one
// inspect, through the same client, and never a start.
func TestGateRefusesForeignHostCopiesByID(t *testing.T) {
	f := newGateFixture(t)
	f.close(t)
	cli, err := NewDockerClient()
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	for which, id := range f.seeded {
		f.docker.ResetCalls()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := cli.ContainerStart(ctx, id, client.ContainerStartOptions{})
		cancel()
		if !errors.Is(err, ErrInSecureVM) {
			t.Errorf("%s: start = %v, want ErrInSecureVM", which, err)
		}
		var inspects, starts int
		for _, call := range f.docker.Calls() {
			switch call {
			case "GET /containers/" + id + "/json":
				inspects++
			case "POST /containers/" + id + "/start":
				starts++
			}
		}
		if inspects != 1 || starts != 0 {
			t.Errorf("%s: %d inspects and %d starts, want 1 and 0: %v", which, inspects, starts, f.docker.Calls())
		}
	}
	// A start by a host copy's name is refused with no inspect at all.
	f.docker.ResetCalls()
	if _, err := cli.ContainerStart(context.Background(), "cashpilot-repocket-2-old", client.ContainerStartOptions{}); !errors.Is(err, ErrInSecureVM) {
		t.Errorf("start by name = %v, want ErrInSecureVM", err)
	}
	for _, call := range f.docker.Calls() {
		if strings.HasPrefix(call, "GET /containers/") || strings.HasPrefix(call, "POST /containers/") {
			t.Errorf("a start refused by its name still called %s", call)
		}
	}
	// A refusal reads in the user's words, with no "error during connect".
	_, err = cli.ContainerStart(context.Background(), f.seeded["custom"], client.ContainerStartOptions{})
	refusal, ok := SecureVMRefusal(err)
	if !ok || refusal.Error() != i18n.T("go.runtime.inSecureVM", "name", "cashpilot-custom-x") {
		t.Fatalf("refusal %v", err)
	}
}

// What the gate leaves alone while it is closed: an earner that is not on the
// allowlist, an exec in a container, a restart-policy update, and every read.
func TestGateLetsOtherWorkThrough(t *testing.T) {
	f := newGateFixture(t)
	f.close(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	honeygain := catalog.Service{Name: "Honeygain", Slug: "honeygain", Docker: catalog.DockerConfig{Image: "honeygain/honeygain:0.8"}}
	if _, err := f.p.Deploy(ctx, slughold.MintForTest("honeygain"), DeploySpec{Slug: "honeygain", Service: honeygain}, nil); err != nil {
		t.Fatalf("honeygain deploy: %v", err)
	}
	if c, _ := f.docker.Container("cashpilot-honeygain"); c.State != "running" {
		t.Fatalf("honeygain is %q", c.State)
	}
	f.docker.SetState("cashpilot-honeygain", "exited")
	if err := f.p.Start(ctx, slughold.MintForTest("honeygain"), "honeygain"); err != nil {
		t.Fatalf("honeygain start: %v", err)
	}
	cli, err := NewDockerClient()
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	f.docker.ResetCalls()
	_, err = cli.ExecStart(ctx, "exec123", client.ExecStartOptions{})
	if errors.Is(err, ErrInSecureVM) {
		t.Fatalf("exec start refused: %v", err)
	}
	_, err = cli.ContainerUpdate(ctx, "cashpilot-repocket", client.ContainerUpdateOptions{})
	if errors.Is(err, ErrInSecureVM) {
		t.Fatalf("update refused: %v", err)
	}
	calls := strings.Join(f.docker.Calls(), "\n")
	for _, want := range []string{"POST /exec/exec123/start", "POST /containers/cashpilot-repocket/update"} {
		if !strings.Contains(calls, want) {
			t.Errorf("%s never reached the daemon: %s", want, calls)
		}
	}
}

// What install.json says decides the gate: an unreadable file refuses, as
// does any phase but removed for this user.
func TestGateReadsInstallJSON(t *testing.T) {
	cases := map[string]struct {
		write  func(t *testing.T, path string)
		closed bool
	}{
		"unparsable":   {func(t *testing.T, path string) { _ = os.WriteFile(path, []byte("{"), 0o644) }, true},
		"installing":   {func(t *testing.T, path string) { writeGateInstall(t, path, os.Getuid(), "installing") }, true},
		"removing":     {func(t *testing.T, path string) { writeGateInstall(t, path, os.Getuid(), "removing") }, true},
		"another user": {func(t *testing.T, path string) { writeGateInstall(t, path, os.Getuid()+1, "installing") }, false},
		"removed":      {func(t *testing.T, path string) { writeGateInstall(t, path, os.Getuid(), "removed") }, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newGateFixture(t)
			c.write(t, f.install)
			err := f.p.Start(context.Background(), slughold.MintForTest("repocket"), "repocket")
			if got := errors.Is(err, ErrInSecureVM); got != c.closed {
				t.Fatalf("start = %v, want refused %v", err, c.closed)
			}
		})
	}
}

// The gate calls the install hook once per new install_id it reads while
// closed, so the first Desktop process to see an install sweeps once.
func TestGateReportsANewInstallOnce(t *testing.T) {
	f := newGateFixture(t)
	seen := make(chan string, 4)
	SetSecureVMInstallSeen(func(id string) { seen <- id })
	t.Cleanup(func() { SetSecureVMInstallSeen(nil) })
	id := writeGateInstall(t, f.install, os.Getuid(), "ready")
	for range 3 {
		_ = f.p.Start(context.Background(), slughold.MintForTest("repocket"), "repocket")
	}
	select {
	case got := <-seen:
		if got != id {
			t.Fatalf("hook got %s, want %s", got, id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the hook never ran")
	}
	select {
	case got := <-seen:
		t.Fatalf("the hook ran again for %s", got)
	case <-time.After(200 * time.Millisecond):
	}
}

// An install.json that names no owner_uid still closes the gate, but it
// cannot be trusted, so it never starts the sweep.
func TestGateWithNoOwnerNeverReportsTheInstall(t *testing.T) {
	f := newGateFixture(t)
	seen := make(chan string, 4)
	SetSecureVMInstallSeen(func(id string) { seen <- id })
	t.Cleanup(func() { SetSecureVMInstallSeen(nil) })
	id := randomHex(t, 16)
	if err := os.WriteFile(f.install, []byte(`{"schema":1,"install_id":"`+id+`","phase":"ready"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.p.Start(context.Background(), slughold.MintForTest("repocket"), "repocket"); !errors.Is(err, ErrInSecureVM) {
		t.Fatalf("start = %v, want refused", err)
	}
	select {
	case got := <-seen:
		t.Fatalf("the hook ran for %s", got)
	case <-time.After(200 * time.Millisecond):
	}
}

// allow.Ours is runtime's IsDesktopContainer, and the label names agree.
func TestAllowOursIsDesktopContainer(t *testing.T) {
	if allow.LabelManaged != LabelManaged || allow.LabelService != LabelService || allow.LabelRuntime != LabelRuntime || allow.DesktopRuntime != desktopRuntime {
		t.Fatal("the allow package's labels differ from runtime's")
	}
	for _, labels := range []map[string]string{
		nil,
		{LabelManaged: "true"},
		{LabelManaged: "true", LabelRuntime: desktopRuntime},
		{LabelManaged: "false", LabelRuntime: desktopRuntime},
		{LabelRuntime: desktopRuntime},
		{LabelManaged: "true", LabelRuntime: "worker"},
	} {
		if allow.Ours(labels) != IsDesktopContainer(labels) {
			t.Errorf("%v: allow.Ours %v, IsDesktopContainer %v", labels, allow.Ours(labels), IsDesktopContainer(labels))
		}
	}
}

// The gate is off outside Linux, and its test seam works only in tests.
func TestGateIsOnOnlyOnLinux(t *testing.T) {
	want := map[string]bool{"linux": true}[goruntime.GOOS]
	if secureVMGateOn != want {
		t.Fatalf("gate on = %v on %s", secureVMGateOn, goruntime.GOOS)
	}
}

// A start of a container the gate cannot inspect is refused: it might be an
// earner. With the gate open the same start goes through.
func TestGateRefusesWhenInspectFails(t *testing.T) {
	f := newGateFixture(t)
	id := f.docker.Seed(harness.Container{Name: "something-else", Image: "busybox:1"})
	f.docker.FailInspect("something-else")
	cli, err := NewDockerClient()
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	f.close(t)
	if _, err := cli.ContainerStart(context.Background(), id, client.ContainerStartOptions{}); !errors.Is(err, ErrInSecureVM) {
		t.Fatalf("start = %v, want ErrInSecureVM", err)
	}
	f.docker.ClearFailures()
	if _, err := cli.ContainerStart(context.Background(), id, client.ContainerStartOptions{}); err != nil {
		t.Fatalf("start once inspect works = %v", err)
	}
}

// The hook's own rules, on requests it is handed: only a POST to a create,
// start, restart or unpause is gated; reads never read install.json, so the
// inspect behind a start can never meet the gate. An unnamed create passes:
// its start meets the inspect.
func TestGateCheckRules(t *testing.T) {
	install := filepath.Join(t.TempDir(), "install.json")
	t.Cleanup(SetSecureVMGateForTest(install))
	writeGateInstall(t, install, os.Getuid(), "ready")
	g := &gate{} // no client: every inspect it would make fails closed
	cases := []struct {
		method, target string
		refused        bool
	}{
		{"POST", "/v1.51/containers/create?name=cashpilot-repocket", true},
		{"POST", "/v1.51/containers/create?name=cashpilot-honeygain", false},
		{"POST", "/v1.51/containers/create", false},
		{"POST", "/base/v1.51/containers/create?name=%2Fcashpilot-repocket-2", true},
		{"POST", "/v1.51/containers/cashpilot-repocket/start", true},
		{"POST", "/v1.51/containers/cashpilot-tunnel-repocket-p1/restart", true},
		{"POST", "/v1.51/containers/abc123/unpause", true},
		{"POST", "/containers/abc123/start", true},
		{"GET", "/v1.51/containers/cashpilot-repocket/start", false},
		{"HEAD", "/v1.51/containers/create?name=cashpilot-repocket", false},
		{"GET", "/v1.51/containers/cashpilot-repocket/json", false},
		{"POST", "/v1.51/containers/abc123/update", false},
		{"POST", "/v1.51/containers/abc123/stop", false},
		{"POST", "/v1.51/exec/abc123/start", false},
		{"POST", "/v1.51/containers/abc123/exec", false},
	}
	for _, c := range cases {
		req := httptestRequest(t, c.method, c.target)
		err := g.check(req)
		if got := errors.Is(err, ErrInSecureVM); got != c.refused {
			t.Errorf("%s %s: %v, want refused %v", c.method, c.target, err, c.refused)
		}
	}
	// Off, as on macOS and Windows, a closed install.json refuses nothing.
	on := secureVMGate.Load()
	secureVMGate.Store(&gateConfig{on: false, path: on.path, uid: on.uid})
	err := g.check(httptestRequest(t, "POST", "/v1.51/containers/create?name=cashpilot-repocket"))
	secureVMGate.Store(on)
	if err != nil {
		t.Fatalf("an off gate refused: %v", err)
	}
	// Open, nothing is refused and nothing is inspected.
	writeGateInstall(t, install, os.Getuid(), "removed")
	if err := g.check(httptestRequest(t, "POST", "/v1.51/containers/abc123/start")); err != nil {
		t.Fatalf("open gate refused: %v", err)
	}
}

func httptestRequest(t *testing.T, method, target string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, "http://docker"+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}
