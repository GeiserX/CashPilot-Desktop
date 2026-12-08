package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/config"
	"github.com/GeiserX/CashPilot-Desktop/internal/dockerhost"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

func linuxDepsApp(t *testing.T) *App {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cat, err := catalog.LoadEmbedded(serviceFiles)
	if err != nil {
		t.Fatal(err)
	}
	// The services read the catalog's required fields for credsConfigured.
	return &App{store: st, catalog: cat, services: services.NewManager(runtime.NewDockerProvider(), cat, st), ctx: context.Background()}
}

// On Linux the Security page lists the allowlist only, in the catalog's
// names, with whether each runs on this computer. No guest block or terms
// filter applies there.
func TestLinuxListsTheAllowlist(t *testing.T) {
	a := linuxDepsApp(t)
	if err := a.store.UpsertDeployment(store.Deployment{Slug: "repocket"}); err != nil {
		t.Fatal(err)
	}
	if err := a.store.UpsertDeployment(store.Deployment{Slug: "honeygain"}); err != nil {
		t.Fatal(err)
	}
	apps := a.secureVMAppsLinux()
	var slugs []string
	for _, s := range apps {
		slugs = append(slugs, s.Slug)
		svc, _ := a.catalog.Get(s.Slug)
		if s.Name != svc.Name || s.Refused != "" || s.OnHost != (s.Slug == "repocket") {
			t.Errorf("%+v", s)
		}
	}
	if !slices.Equal(slugs, allow.Slugs) {
		t.Fatalf("lists %q, want %q", slugs, allow.Slugs)
	}
	// The engine reads the same list.
	specs := a.linuxVMDeps().Apps()
	at := slices.IndexFunc(specs, func(s linuxvm.AppSpec) bool { return s.Slug == "repocket" })
	if len(specs) != len(allow.Slugs) || at < 0 || !specs[at].OnHost || specs[0].OnHost {
		t.Fatalf("the engine's apps %+v", specs)
	}
}

// lockingEngine is an engine whose Place reports whether the slug's deploy
// lock was held while it ran.
type lockingEngine struct {
	securevm.Engine
	a      *App
	held   bool
	placed []string
	err    error
}

func (e *lockingEngine) Place(_ context.Context, slug string, where securevm.Placement, _ securevm.Progress) error {
	lock := e.a.deployCredentialsLock(slug)
	e.held = !lock.deploy.TryLock()
	if !e.held {
		lock.deploy.Unlock()
	}
	e.placed = append(e.placed, slug+" "+string(where))
	return e.err
}

// Place on Linux holds the slug's deploy lock, so a deploy of the earner
// here and its placement never run at once. The engine's answer comes back
// as it is, MayStillRun included, and nothing here is stopped or started.
func TestLinuxPlaceTakesTheDeployLock(t *testing.T) {
	a := linuxDepsApp(t)
	may := securevm.MayStillRun{Err: errors.New("the deploy may still finish")}
	e := &lockingEngine{a: a, err: may}
	for _, where := range []securevm.Placement{securevm.VM, securevm.Host} {
		err := a.placeInLinuxVM(e, "iproyal", where)
		var got securevm.MayStillRun
		if !errors.As(err, &got) || err.Error() != may.Error() {
			t.Fatalf("Place %s = %v, want the engine's MayStillRun", where, err)
		}
		if !e.held {
			t.Fatalf("Place %s ran without the deploy lock", where)
		}
	}
	// The lock is free again afterwards.
	lock := a.deployCredentialsLock("iproyal")
	if !lock.deploy.TryLock() {
		t.Fatal("the deploy lock stayed held")
	}
	lock.deploy.Unlock()
}

// The engine's settings come from the store, and count as saved only when
// they would deploy; its records go to the store opened at Startup, even
// when the engine was made before it.
func TestLinuxDepsReadTheApp(t *testing.T) {
	a := &App{ctx: context.Background()}
	d := a.linuxVMDeps()
	if _, _, err := d.Settings("iproyal"); err == nil {
		t.Fatal("settings read with no store")
	}
	if _, err := d.Placements.ListSecureVMPlacements(); err == nil {
		t.Fatal("records read with no store")
	}
	if _, ok := d.Service("iproyal"); ok {
		t.Fatal("a service with no catalog")
	}
	ready := linuxDepsApp(t)
	a.store, a.catalog, a.services = ready.store, ready.catalog, ready.services
	if _, ok := d.Service("iproyal"); !ok {
		t.Fatal("no iproyal once the catalog is there")
	}
	if _, configured, err := d.Settings("iproyal"); err != nil || configured {
		t.Fatalf("no saved settings: configured %v, %v", configured, err)
	}
	if err := a.store.SaveCredentials("iproyal", map[string]string{"IPROYALPAWNS_EMAIL": "earner@example.org"}); err != nil {
		t.Fatal(err)
	}
	if _, configured, _ := d.Settings("iproyal"); configured {
		t.Fatal("settings without the password count as saved")
	}
	values := map[string]string{"IPROYALPAWNS_EMAIL": "earner@example.org", "IPROYALPAWNS_PASSWORD": "pw-" + strconv.Itoa(4242)}
	if err := a.store.SaveCredentials("iproyal", values); err != nil {
		t.Fatal(err)
	}
	stored, configured, err := d.Settings("iproyal")
	if err != nil || !configured || stored["IPROYALPAWNS_PASSWORD"] != values["IPROYALPAWNS_PASSWORD"] {
		t.Fatalf("saved settings: configured %v, %v", configured, err)
	}
	rec := store.SecureVMPlacement{Slug: "iproyal", State: store.PlacementPlaced, InstallID: "x"}
	if err := d.Placements.UpsertSecureVMPlacement(rec); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := a.store.GetSecureVMPlacement("iproyal"); err != nil || !ok || got.State != store.PlacementPlaced {
		t.Fatalf("the record is not in the store: %+v %v %v", got, ok, err)
	}
	if d.HostnamePrefix() != "" {
		t.Fatal("a prefix with no config")
	}
	// The prefix is the user's, read when the engine asks.
	t.Setenv("CASHPILOT_DESKTOP_DATA_DIR", t.TempDir())
	cfgm, err := config.NewManager()
	if err != nil {
		t.Fatal(err)
	}
	a.cfg = cfgm
	cfg := cfgm.Config()
	cfg.HostnamePrefix = "Desk Top"
	if err := cfgm.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if got := d.HostnamePrefix(); got != "Desk Top" {
		t.Fatalf("prefix %q, want the user's", got)
	}
	// {hostname} is this computer's, as Desktop gives it on the host.
	for name, deps := range map[string]linuxvm.Deps{"app": d, "no app": (*App)(nil).linuxVMDeps()} {
		if deps.LocalHostname == nil || deps.LocalHostname() != runtime.DeviceHostname() {
			t.Fatalf("%s: LocalHostname is not this computer's", name)
		}
	}
}

// The window's status read starts the sweep of a new install through the
// engine's InstallSeen, and shows its lines once it ran.
func TestLinuxDepsInstallSeenRunsTheSweep(t *testing.T) {
	a := &App{ctx: context.Background()}
	d := a.linuxVMDeps()
	if lines := d.InstallSeen(sweepID); lines != nil {
		t.Fatalf("lines with no sweeper: %q", lines)
	}
	l := newSweepLab(t)
	l.copies = []allow.HostCopy{oursHere}
	a.secureVMSweeper = l.s
	if lines := d.InstallSeen(sweepID); lines != nil {
		t.Fatalf("lines before the sweep ran: %q", lines)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok, _ := l.st.GetSecureVMSweep(sweepID); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("InstallSeen never started the sweep")
		}
		time.Sleep(10 * time.Millisecond)
	}
	want := []string{i18n.T("go.linuxvm.sweptOurs", "names", "cashpilot-repocket")}
	if lines := d.InstallSeen(sweepID); !slices.Equal(lines, want) {
		t.Fatalf("lines %q, want %q", lines, want)
	}
}

// Desktop's own deployment of an allowlisted earner that no engine lists
// sits on an engine that stopped, and that engine starts it again. The list
// that Install and Place read then fails and names it. A deployment the
// list shows, or one of an earner that never goes in the VM, does not.
func TestLinuxHostCopiesCountAStoppedEngine(t *testing.T) {
	docker := linuxDepsDocker(t)
	a := linuxDepsApp(t)
	if err := a.store.UpsertDeployment(store.Deployment{Slug: "honeygain"}); err != nil {
		t.Fatal(err)
	}
	d := a.linuxVMDeps()
	if scan, err := d.HostCopies(context.Background()); err != nil || len(scan.Copies) != 0 {
		t.Fatalf("control: %+v, %v", scan, err)
	}
	if err := a.store.UpsertDeployment(store.Deployment{Slug: "repocket"}); err != nil {
		t.Fatal(err)
	}
	svc, _ := a.catalog.Get("repocket")
	want := i18n.T("go.linuxvm.deployedEngineDown", "names", svc.Name)
	if _, err := d.HostCopies(context.Background()); err == nil || err.Error() != want {
		t.Fatalf("a deployment no engine lists: %v, want %q", err, want)
	}
	docker.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running",
		Labels: map[string]string{"cashpilot.managed": "true", "cashpilot.runtime": "existing-docker", "cashpilot.service": "repocket"}})
	scan, err := d.HostCopies(context.Background())
	if err != nil || len(scan.Copies) != 1 || scan.Copies[0].Slug != "repocket" {
		t.Fatalf("a listed deployment: %+v, %v", scan, err)
	}
}

// A deployment row whose container is gone for good, for example removed
// with the docker CLI, keeps Install and Place refused until the user
// presses Remove on the dashboard. Remove clears the row once the engine
// Desktop uses answers that it holds no such container. While that engine
// cannot be reached, Remove fails and the row and the refusal stay. The
// engine drops after the copy lists, at the provider's own inspect, so the
// error the gone check reads is a real unreachable engine, not NotFound.
func TestLinuxStaleDeploymentRowHasAWayOut(t *testing.T) {
	docker := linuxDepsDocker(t)
	a := linuxDepsApp(t)
	if err := a.store.UpsertDeployment(store.Deployment{Slug: "repocket", Name: "cashpilot-repocket"}); err != nil {
		t.Fatal(err)
	}
	d := a.linuxVMDeps()
	svc, _ := a.catalog.Get("repocket")
	want := i18n.T("go.linuxvm.deployedEngineDown", "names", svc.Name)
	if _, err := d.HostCopies(context.Background()); err == nil || err.Error() != want {
		t.Fatalf("a row with no container: %v, want %q", err, want)
	}
	// The first list arms the cut-off; the engine goes away after the second
	// list (Copies), before the provider inspects cashpilot-repocket.
	docker.BeforeCall("GET /containers/json", func() { docker.SetDownAfter("GET /containers/json") })
	err := a.services.Remove(context.Background(), "repocket", false, false)
	if err == nil {
		t.Fatal("Remove cleared the row while the engine could not be reached")
	}
	if !strings.Contains(err.Error(), "containers/cashpilot-repocket/json") {
		t.Fatalf("Remove failed before the provider's inspect: %v", err)
	}
	if deps, _ := a.store.Deployments(); len(deps) != 1 {
		t.Fatalf("rows %+v", deps)
	}
	docker.SetDown(false)
	if err := a.services.Remove(context.Background(), "repocket", false, false); err != nil {
		t.Fatalf("Remove of a container already gone: %v", err)
	}
	if deps, _ := a.store.Deployments(); len(deps) != 0 {
		t.Fatalf("the row stayed: %+v", deps)
	}
	if scan, err := d.HostCopies(context.Background()); err != nil || len(scan.Copies) != 0 {
		t.Fatalf("after Remove: %+v, %v", scan, err)
	}
}

// The engine's host-copy list is the real lister: a copy from Desktop's
// exported compose file, with no runtime label, counts as a host copy of
// its earner, which Place refuses (TestPlaceRefusesHostCopy).
func TestLinuxDepsSeeComposeHostCopy(t *testing.T) {
	docker := linuxDepsDocker(t)
	docker.Seed(harness.Container{Name: "proxybase-1", Image: "busybox:1", State: "exited",
		Labels: map[string]string{"cashpilot.managed": "true", "cashpilot.service": "proxybase", "cashpilot.deployed-by": "compose"}})
	docker.Seed(harness.Container{Name: "web", Image: "nginx:1", State: "running"})
	scan, err := linuxDepsApp(t).linuxVMDeps().HostCopies(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Copies) != 1 || scan.Copies[0].Slug != "proxybase" || scan.Copies[0].Ours || scan.Copies[0].Name != "proxybase-1" {
		t.Fatalf("copies %+v", scan.Copies)
	}
}

// linuxDepsDocker points every engine Desktop can open at one fake daemon,
// DOCKER_HOST's, which lists every container as Docker does.
func linuxDepsDocker(t *testing.T) *harness.Docker {
	t.Helper()
	// The Linux host-copy list reads unix sockets, as the runtime's own
	// host-copy tests do (hostcopies_test.go is !windows).
	if goos() == "windows" {
		t.Skip("the Linux host-copy list reads unix sockets")
	}
	home, err := os.MkdirTemp("/tmp", "cplx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	for _, key := range []string{"DOCKER_CONTEXT", "DOCKER_CONFIG", "COLIMA_HOME", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH", "DOCKER_API_VERSION"} {
		t.Setenv(key, "")
	}
	t.Setenv("XDG_RUNTIME_DIR", home)
	savedDefault, savedPodman := dockerhost.DefaultSocket, dockerhost.PodmanSocket
	dockerhost.DefaultSocket, dockerhost.PodmanSocket = filepath.Join(home, "no-default.sock"), filepath.Join(home, "no-podman.sock")
	t.Cleanup(func() { dockerhost.DefaultSocket, dockerhost.PodmanSocket = savedDefault, savedPodman })
	docker := harness.NewDocker()
	t.Cleanup(docker.Close)
	docker.SetListAll(true)
	t.Setenv("DOCKER_HOST", docker.Host())
	return docker
}

// undoPlanEngine answers UndoPlan.
type undoPlanEngine struct {
	securevm.Engine
	plan securevm.UndoPlan
}

func (e undoPlanEngine) UndoPlan(context.Context) (securevm.UndoPlan, error) { return e.plan, nil }

func TestSecureVMUndoPlanBinding(t *testing.T) {
	a := &App{ctx: context.Background()}
	want := securevm.UndoPlan{Earners: []string{"Repocket"}, Kept: []string{"x: sudo y"}}
	useSecureVMEngine(t, undoPlanEngine{plan: want})
	got, err := a.SecureVMUndoPlan()
	if err != nil || !slices.Equal(got.Earners, want.Earners) || !slices.Equal(got.Kept, want.Kept) {
		t.Fatalf("plan %+v, %v", got, err)
	}
	// An engine with no preview (macOS, Windows) gives an empty plan.
	useSecureVMEngine(t, &placeEngineStub{})
	if got, err := a.SecureVMUndoPlan(); err != nil || len(got.Earners)+len(got.Kept) != 0 || got.Earners == nil || got.Kept == nil {
		t.Fatalf("plan %+v, %v", got, err)
	}
}

type placeEngineStub struct{ securevm.Engine }

// SecureVMPlace on Linux holds the slug's deploy lock while the engine
// places the earner, in both directions, so a deploy here never runs at the
// same time. Its Linux branch runs here on every OS.
func TestLinuxSecureVMPlaceTakesTheDeployLock(t *testing.T) {
	a := linuxDepsApp(t)
	e := &lockingEngine{a: a}
	useSecureVMEngine(t, e)
	for _, where := range []string{"vm", "host"} {
		e.held = false
		if err := a.secureVMPlace("linux", "iproyal", where); err != nil {
			t.Fatalf("Place %s: %v", where, err)
		}
		if !e.held {
			t.Fatalf("Place %s ran without the deploy lock", where)
		}
	}
	if !slices.Equal(e.placed, []string{"iproyal vm", "iproyal host"}) {
		t.Fatalf("the engine was asked %q", e.placed)
	}
}
