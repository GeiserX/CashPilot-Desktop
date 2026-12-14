package services

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
	"github.com/zalando/go-keyring"
	"regexp"
	"time"
)

// TestMain mocks the keyring so store.Open (via config.MasterKey) stays fully
// in-memory and never touches the real OS keychain. It also clears
// CASHPILOT_PROXIED_ONLY, so a shell that sets it cannot turn the ordinary-machine
// tests red; the proxied-only tests set it themselves.
func TestMain(m *testing.M) {
	keyring.MockInit()
	os.Unsetenv(ProxiedOnlyEnv)
	os.Exit(m.Run())
}

// fakeProvider is a controllable runtime.Provider used to drive Manager logic
// without a real container runtime.
type fakeProvider struct {
	// deployCalls counts the Deploy calls that actually reached the provider, so a
	// test can prove the manager refused BEFORE pulling an image.
	deployCalls  int
	listResult   []runtime.ContainerInfo
	listErr      error
	deployResult runtime.ContainerInfo
	deployErr    error
	startErr     error
	stopErr      error
	restartErr   error
	removeErr    error
	// stopTimeouts and restartTimeouts record the grace period, in seconds, each
	// Stop and Restart was handed, so a test can prove the catalog's own number
	// reached the provider instead of a default.
	stopTimeouts    []int
	restartTimeouts []int
	// removeOpts records the RemoveOptions each Remove was called with, so a test can
	// prove the manager passed the catalog's critical list and the caller's choice
	// rather than a default.
	removeOpts []runtime.RemoveOptions
	// planCritical records the critical map each PlanRemoval was called with, so a
	// test can tell "the catalog said none" (empty) from "no catalog entry" (nil).
	planCritical []map[string]string
	planErr      error
	planVolumes  []runtime.DataMount
	logsResult   string
	// duringDeploy, when set, runs inside Deploy, so a test can act while a deploy
	// is in flight.
	duringDeploy func()
	logsErr      error
	// deploySpecs records the spec each Deploy was handed, so a test can prove which
	// image and which catalog grants reached the runtime.
	deploySpecs []runtime.DeploySpec
}

func (f *fakeProvider) Status(context.Context) runtime.Status { return runtime.Status{} }

func (f *fakeProvider) Deploy(_ context.Context, _ slughold.HeldSlug, spec runtime.DeploySpec, progress func(string)) (runtime.ContainerInfo, error) {
	f.deployCalls++
	f.deploySpecs = append(f.deploySpecs, spec)
	if f.duringDeploy != nil {
		f.duringDeploy()
	}
	if progress != nil {
		progress("pulling")
	}
	return f.deployResult, f.deployErr
}

func (f *fakeProvider) Start(context.Context, slughold.HeldSlug, string) error { return f.startErr }

func (f *fakeProvider) Stop(_ context.Context, _ slughold.HeldSlug, _ string, stopTimeoutSeconds int) error {
	f.stopTimeouts = append(f.stopTimeouts, stopTimeoutSeconds)
	return f.stopErr
}

func (f *fakeProvider) Restart(_ context.Context, _ slughold.HeldSlug, _ string, stopTimeoutSeconds int) error {
	f.restartTimeouts = append(f.restartTimeouts, stopTimeoutSeconds)
	return f.restartErr
}
func (f *fakeProvider) Remove(_ context.Context, _ slughold.HeldSlug, _ string, opts runtime.RemoveOptions) error {
	f.removeOpts = append(f.removeOpts, opts)
	return f.removeErr
}

func (f *fakeProvider) PlanRemoval(_ context.Context, slug string, critical map[string]string) (runtime.RemovalPlan, error) {
	f.planCritical = append(f.planCritical, critical)
	return runtime.RemovalPlan{Slug: slug, CatalogKnown: critical != nil, Volumes: f.planVolumes}, f.planErr
}

func (f *fakeProvider) Logs(context.Context, string, int) (string, error) {
	return f.logsResult, f.logsErr
}

func (f *fakeProvider) List(context.Context) ([]runtime.ContainerInfo, error) {
	return f.listResult, f.listErr
}

// Flush-left YAML: inside a raw string literal, leading indentation would become
// part of the document, so top-level keys must start at column 0.
const exampleServiceYAML = `name: Example
slug: example
category: bandwidth
status: active
docker:
  image: example/image:1.0.0
  env:
    - key: TOKEN
      label: API Token
      required: true
`

const manualServiceYAML = `name: Manual Service
slug: manual-svc
category: other
status: active
`

func newTestCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	fsys := fstest.MapFS{
		"services/bandwidth/example.yml": {Data: []byte(exampleServiceYAML)},
		"services/manual/manual.yml":     {Data: []byte(manualServiceYAML)},
	}
	cat, err := catalog.LoadEmbedded(fsys)
	if err != nil {
		t.Fatalf("LoadEmbedded error: %v", err)
	}
	return cat
}

// newNativeTestCatalog builds a catalog with an image-only service and a native-only
// service whose binary matches the current host, so native-vs-docker routing can be
// exercised deterministically on any CI arch.
func newNativeTestCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	nativeYAML := fmt.Sprintf(`name: Native Example
slug: native-example
category: bandwidth
status: active
native:
  binaries:
    - os: %s
      arch: %s
      url: "https://example.test/native-example"
      sha256: "%s"
      archive: none
      bin: "nativestub"
  command: ""
`, goruntime.GOOS, goruntime.GOARCH, strings.Repeat("0", 64))
	fsys := fstest.MapFS{
		"services/bandwidth/example.yml": {Data: []byte(exampleServiceYAML)},
		"services/bandwidth/native.yml":  {Data: []byte(nativeYAML)},
	}
	cat, err := catalog.LoadEmbedded(fsys)
	if err != nil {
		t.Fatalf("LoadEmbedded error: %v", err)
	}
	return cat
}

// retiredServicesYAML is one entry per lifecycle state that retires a service. All
// three are deployable-looking: an image, no required credentials, nothing else in
// the way except the status.
func retiredServiceYAML(slug, status string) string {
	return fmt.Sprintf(`name: Retired %s
slug: %s
category: bandwidth
status: %s
docker:
  image: retired/image:1.0.0
`, slug, slug, status)
}

func newRetiredTestCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	fsys := fstest.MapFS{
		"services/bandwidth/example.yml": {Data: []byte(exampleServiceYAML)},
		"services/bandwidth/dead.yml":    {Data: []byte(retiredServiceYAML("gone-dead", "dead"))},
		"services/bandwidth/dropped.yml": {Data: []byte(retiredServiceYAML("gone-dropped", "dropped"))},
		"services/bandwidth/broken.yml":  {Data: []byte(retiredServiceYAML("gone-broken", "Broken"))},
	}
	cat, err := catalog.LoadEmbedded(fsys)
	if err != nil {
		t.Fatalf("LoadEmbedded error: %v", err)
	}
	return cat
}

// THE RULE: a service the catalog retired cannot be deployed.
//
// Retired (dead, dropped, broken) is the same rule that hides the card, and it means
// the programme is gone or the client no longer earns. The UI only offers visible
// services, so reaching Deploy with a retired slug takes a stale selection or a direct
// binding call — and nothing on that path used to look at status at all. The refusal
// has to land BEFORE the provider is asked to pull, which is why the provider's call
// count is what this asserts on rather than the error alone.
//
// It is also what makes a retired entry's unpinned, floating image harmless: the
// catalog stops pinning digests for images nobody will pull, and this keeps that true.
func TestDeployRefusesRetiredServices(t *testing.T) {
	for _, slug := range []string{"gone-dead", "gone-dropped", "gone-broken"} {
		t.Run(slug, func(t *testing.T) {
			st := newTestStore(t)
			fake := &fakeProvider{deployResult: runtime.ContainerInfo{ContainerID: "cid", Status: "running"}}
			m := NewManager(fake, newRetiredTestCatalog(t), st)

			_, err := m.Deploy(context.Background(), slug, map[string]string{})
			if err == nil {
				t.Fatalf("%s deployed even though the catalog retired it", slug)
			}
			if !strings.Contains(err.Error(), "retired") {
				t.Fatalf("expected a retired-status refusal, got %q", err.Error())
			}
			if fake.deployCalls != 0 {
				t.Fatalf("the runtime was asked to deploy %s %d time(s) before the refusal", slug, fake.deployCalls)
			}
			if _, ok, _ := st.GetDeployment(slug); ok {
				t.Fatalf("a deployment row was written for retired %s", slug)
			}
			if err := m.ValidateCredentials(slug, map[string]string{}); err == nil || !strings.Contains(err.Error(), "retired") {
				t.Fatalf("ValidateCredentials accepted retired %s: %v", slug, err)
			}
		})
	}
}

// The guard must not catch anything else: an active service still deploys.
func TestDeployStillAcceptsActiveServices(t *testing.T) {
	st := newTestStore(t)
	fake := &fakeProvider{deployResult: runtime.ContainerInfo{ContainerID: "cid", Status: "running"}}
	m := NewManager(fake, newRetiredTestCatalog(t), st)

	if _, err := m.Deploy(context.Background(), "example", map[string]string{"TOKEN": "abc"}); err != nil {
		t.Fatalf("active service refused: %v", err)
	}
	if fake.deployCalls != 1 {
		t.Fatalf("expected one provider deploy, got %d", fake.deployCalls)
	}
	if err := m.ValidateCredentials("example", map[string]string{"TOKEN": "abc"}); err != nil {
		t.Fatalf("ValidateCredentials refused an active service: %v", err)
	}
}

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open error: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestRefreshReconcilesStaleDeployments(t *testing.T) {
	st := newTestStore(t)
	if err := st.UpsertDeployment(store.Deployment{Slug: "alive", ContainerID: "old", Status: "running", Name: "n", Image: "i", Runtime: "existing-docker"}); err != nil {
		t.Fatalf("seed alive error: %v", err)
	}
	if err := st.UpsertDeployment(store.Deployment{Slug: "stale", ContainerID: "gone", Status: "running", Name: "n", Image: "i", Runtime: "existing-docker"}); err != nil {
		t.Fatalf("seed stale error: %v", err)
	}

	fake := &fakeProvider{listResult: []runtime.ContainerInfo{
		{Slug: "alive", ContainerID: "new", Status: "running", Image: "i"},
		{Slug: "fresh", ContainerID: "fresh-id", Status: "running", Image: "i"},
	}}
	m := NewManager(fake, newTestCatalog(t), st)

	deps, err := m.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh error: %v", err)
	}

	slugs := map[string]bool{}
	for _, d := range deps {
		slugs[d.Slug] = true
	}
	if !slugs["alive"] || !slugs["fresh"] {
		t.Fatalf("expected alive and fresh deployments, got %v", slugs)
	}
	if slugs["stale"] {
		t.Fatal("expected the stale deployment to be reconciled away")
	}
	if _, ok, _ := st.GetDeployment("stale"); ok {
		t.Fatal("stale deployment is still present in the store")
	}
	if dep, ok, _ := st.GetDeployment("alive"); !ok || dep.ContainerID != "new" {
		t.Fatalf("expected the alive deployment refreshed with the new container id, got %+v", dep)
	}
}

// TestRefreshEmptyListKeepsTracked pins the reconcile guard: an error-free empty
// list from the runtime (a different runtime/context is likely active) must NOT
// delete tracked deployments — they stay in the store and in the returned slice.
func TestRefreshEmptyListKeepsTracked(t *testing.T) {
	st := newTestStore(t)
	if err := st.UpsertDeployment(store.Deployment{Slug: "storj", ContainerID: "c1", Status: "running", Name: "n1", Image: "i1", Runtime: "existing-docker"}); err != nil {
		t.Fatalf("seed storj error: %v", err)
	}
	if err := st.UpsertDeployment(store.Deployment{Slug: "mysterium", ContainerID: "c2", Status: "running", Name: "n2", Image: "i2", Runtime: "existing-docker"}); err != nil {
		t.Fatalf("seed mysterium error: %v", err)
	}

	fake := &fakeProvider{listResult: nil} // empty, error-free list
	m := NewManager(fake, newTestCatalog(t), st)

	deps, err := m.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh error: %v", err)
	}

	slugs := map[string]bool{}
	for _, d := range deps {
		slugs[d.Slug] = true
	}
	if !slugs["storj"] || !slugs["mysterium"] {
		t.Fatalf("expected both tracked deployments in the returned slice, got %v", slugs)
	}
	if _, ok, _ := st.GetDeployment("storj"); !ok {
		t.Fatal("expected storj to remain in the store")
	}
	if _, ok, _ := st.GetDeployment("mysterium"); !ok {
		t.Fatal("expected mysterium to remain in the store")
	}
}

func TestRefreshReturnsRuntimeError(t *testing.T) {
	st := newTestStore(t)
	fake := &fakeProvider{listErr: errors.New("runtime down")}
	m := NewManager(fake, newTestCatalog(t), st)
	if _, err := m.Refresh(context.Background()); err == nil {
		t.Fatal("expected an error when runtime List fails")
	}
}

func TestHasNativeRuntime(t *testing.T) {
	st := newTestStore(t)
	m := NewManager(&fakeProvider{}, newTestCatalog(t), st)
	if m.HasNativeRuntime() {
		t.Fatal("expected HasNativeRuntime false before a native provider is registered")
	}
	m.Register(runtime.NativeRuntimeKind, &fakeProvider{})
	if !m.HasNativeRuntime() {
		t.Fatal("expected HasNativeRuntime true after registering the native provider")
	}
}

// NativeServices lists only what the native runtime would run on this machine, and
// nothing while no native runtime is registered: first run reads an empty list as
// "nothing runs without Docker".
func TestNativeServicesListsOnlyWhatRunsNativelyHere(t *testing.T) {
	here := catalog.Service{Name: "Here", Slug: "here", Native: catalog.NativeConfig{Binaries: []catalog.NativeBinary{{OS: goruntime.GOOS, Arch: goruntime.GOARCH}}}}
	elsewhere := catalog.Service{Name: "Elsewhere", Slug: "elsewhere", Native: catalog.NativeConfig{Binaries: []catalog.NativeBinary{{OS: "plan9", Arch: goruntime.GOARCH}}}}
	image := catalog.Service{Name: "Image", Slug: "image"}
	list := []catalog.Service{here, elsewhere, image}

	m := NewManager(&fakeProvider{}, newTestCatalog(t), newTestStore(t))
	if got := m.NativeServices(list); len(got) != 0 {
		t.Fatalf("no native runtime registered, but NativeServices = %v", got)
	}
	m.Register(runtime.NativeRuntimeKind, &fakeProvider{})
	if got := m.NativeServices(list); len(got) != 1 || got[0] != "Here" {
		t.Fatalf("NativeServices = %v, want [Here]", got)
	}
}

func TestDeployValidationErrors(t *testing.T) {
	st := newTestStore(t)
	m := NewManager(&fakeProvider{}, newTestCatalog(t), st)

	cases := []struct {
		name     string
		slug     string
		creds    map[string]string
		contains string
	}{
		{"unknown service", "does-not-exist", nil, "unknown service"},
		{"manual only", "manual-svc", nil, "tracked manually"},
		{"missing required field", "example", nil, "missing required field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := m.Deploy(context.Background(), tc.slug, tc.creds)
			if err == nil {
				t.Fatalf("expected an error for %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.contains) {
				t.Fatalf("expected error containing %q, got %q", tc.contains, err.Error())
			}
		})
	}
}

func TestDeployPersistsDeployment(t *testing.T) {
	st := newTestStore(t)
	fake := &fakeProvider{deployResult: runtime.ContainerInfo{
		ContainerID: "cid-1",
		Name:        "cashpilot-example",
		Image:       "example/image:1.0.0",
		Status:      "running",
	}}
	m := NewManager(fake, newTestCatalog(t), st)

	dep, err := m.Deploy(context.Background(), "example", map[string]string{"TOKEN": "abc"})
	if err != nil {
		t.Fatalf("Deploy error: %v", err)
	}
	if dep.Slug != "example" || dep.ContainerID != "cid-1" || dep.Runtime != "existing-docker" {
		t.Fatalf("unexpected returned deployment: %+v", dep)
	}
	stored, ok, err := st.GetDeployment("example")
	if err != nil || !ok {
		t.Fatalf("expected a stored deployment, ok=%v err=%v", ok, err)
	}
	if stored.ContainerID != "cid-1" || stored.Status != "running" {
		t.Fatalf("unexpected stored deployment: %+v", stored)
	}
}

func TestDeployPropagatesRuntimeError(t *testing.T) {
	st := newTestStore(t)
	// The daemon's reason is what the user reads in the deploy wizard, so the
	// manager must hand it on word for word, not a generic "deploy failed".
	reason := "Bind for 0.0.0.0:28967 failed: port is already allocated"
	fake := &fakeProvider{deployErr: errors.New(reason)}
	m := NewManager(fake, newTestCatalog(t), st)
	_, err := m.Deploy(context.Background(), "example", map[string]string{"TOKEN": "abc"})
	if err == nil {
		t.Fatal("expected an error when runtime Deploy fails")
	}
	if err.Error() != reason {
		t.Fatalf("the deploy error reads %q, want the runtime's own %q", err, reason)
	}
}

func TestLifecycleOperationsUpdateStore(t *testing.T) {
	st := newTestStore(t)
	if err := st.UpsertDeployment(store.Deployment{Slug: "example", ContainerID: "c1", Status: "running", Name: "n", Image: "i", Runtime: "existing-docker"}); err != nil {
		t.Fatalf("seed error: %v", err)
	}
	fake := &fakeProvider{logsResult: "log-line"}
	m := NewManager(fake, newTestCatalog(t), st)
	ctx := context.Background()

	if err := m.Stop(ctx, "example"); err != nil {
		t.Fatalf("Stop error: %v", err)
	}
	if dep, _, _ := st.GetDeployment("example"); dep.Status != "stopped" {
		t.Fatalf("expected status 'stopped', got %q", dep.Status)
	}

	if err := m.Start(ctx, "example"); err != nil {
		t.Fatalf("Start error: %v", err)
	}
	if dep, _, _ := st.GetDeployment("example"); dep.Status != "running" {
		t.Fatalf("expected status 'running' after Start, got %q", dep.Status)
	}

	if err := m.Restart(ctx, "example"); err != nil {
		t.Fatalf("Restart error: %v", err)
	}
	if dep, _, _ := st.GetDeployment("example"); dep.Status != "running" {
		t.Fatalf("expected status 'running' after Restart, got %q", dep.Status)
	}

	logs, err := m.Logs(ctx, "example", 100)
	if err != nil {
		t.Fatalf("Logs error: %v", err)
	}
	if logs != "log-line" {
		t.Fatalf("expected delegated logs, got %q", logs)
	}

	if err := m.Remove(ctx, "example", false, false); err != nil {
		t.Fatalf("Remove error: %v", err)
	}
	if _, ok, _ := st.GetDeployment("example"); ok {
		t.Fatal("expected the deployment to be removed from the store")
	}
}

func TestLifecycleOperationsPropagateErrors(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	m := NewManager(&fakeProvider{
		startErr:   errors.New("x"),
		stopErr:    errors.New("x"),
		restartErr: errors.New("x"),
		removeErr:  errors.New("x"),
	}, newTestCatalog(t), st)

	if err := m.Start(ctx, "s"); err == nil {
		t.Fatal("expected a Start error")
	}
	if err := m.Stop(ctx, "s"); err == nil {
		t.Fatal("expected a Stop error")
	}
	if err := m.Restart(ctx, "s"); err == nil {
		t.Fatal("expected a Restart error")
	}
	if err := m.Remove(ctx, "s", false, false); err == nil {
		t.Fatal("expected a Remove error")
	}
}

// TestResolveProviderFallsBackAndResolves pins the registry: an empty or unknown
// kind resolves to the default provider (existing-docker), while a registered kind
// resolves to its own provider. This is the seam a future native runtime plugs into.
func TestResolveProviderFallsBackAndResolves(t *testing.T) {
	st := newTestStore(t)
	docker := &fakeProvider{}
	m := NewManager(docker, newTestCatalog(t), st)

	if p, kind := m.resolveProvider(""); p != docker || kind != "existing-docker" {
		t.Fatalf("empty kind should resolve to the default provider/kind, got kind=%q", kind)
	}
	if p, kind := m.resolveProvider("native-process"); p != docker || kind != "existing-docker" {
		t.Fatalf("unknown kind should fall back to the default, got kind=%q", kind)
	}
	if p, kind := m.resolveProvider("existing-docker"); p != docker || kind != "existing-docker" {
		t.Fatalf("existing-docker should resolve to the docker provider, got kind=%q", kind)
	}

	native := &fakeProvider{}
	m.providers["native-process"] = native
	if p, kind := m.resolveProvider("native-process"); p != native || kind != "native-process" {
		t.Fatalf("registered kind should resolve to its own provider, got kind=%q", kind)
	}
}

// TestKindForServiceRoutesNativeWhenAvailable pins the native-vs-docker selection: a
// service with a native binary for this host routes native only once the native
// provider is registered; an image-only service always stays on the Docker default.
func TestKindForServiceRoutesNativeWhenAvailable(t *testing.T) {
	st := newTestStore(t)
	m := NewManager(&fakeProvider{}, newNativeTestCatalog(t), st)

	nativeSvc, ok := m.catalog.Get("native-example")
	if !ok {
		t.Fatal("native-example missing from catalog")
	}
	imageSvc, ok := m.catalog.Get("example")
	if !ok {
		t.Fatal("example missing from catalog")
	}

	// No native provider registered yet: everything resolves to the default kind.
	if k := m.kindForService(nativeSvc); k != "" {
		t.Fatalf("with no native provider, want default kind, got %q", k)
	}

	m.Register(nativeRuntimeKind, &fakeProvider{})
	if k := m.kindForService(nativeSvc); k != nativeRuntimeKind {
		t.Fatalf("native-capable service should route to %q, got %q", nativeRuntimeKind, k)
	}
	if k := m.kindForService(imageSvc); k != "" {
		t.Fatalf("image-only service must stay on Docker (default), got %q", k)
	}
}

// TestDeployRoutesNativeServiceToNativeProvider proves a native-capable service is
// deployed by the native provider and its Runtime persisted as "native", while Docker
// routing for image services is untouched.
func TestDeployRoutesNativeServiceToNativeProvider(t *testing.T) {
	st := newTestStore(t)
	docker := &fakeProvider{deployResult: runtime.ContainerInfo{ContainerID: "docker-cid", Status: "running"}}
	native := &fakeProvider{deployResult: runtime.ContainerInfo{
		ContainerID: "12345",
		Name:        "cashpilot-native-example",
		Image:       "https://example.test/native-example",
		Status:      "running",
	}}
	m := NewManager(docker, newNativeTestCatalog(t), st)
	m.Register(nativeRuntimeKind, native)

	dep, err := m.Deploy(context.Background(), "native-example", nil)
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	if dep.Runtime != nativeRuntimeKind {
		t.Fatalf("deploy Runtime = %q, want %q", dep.Runtime, nativeRuntimeKind)
	}
	if dep.ContainerID != "12345" {
		t.Fatalf("expected the native provider to serve the deploy, got ContainerID %q", dep.ContainerID)
	}
	if stored, ok, _ := st.GetDeployment("native-example"); !ok || stored.Runtime != nativeRuntimeKind {
		t.Fatalf("stored runtime = %q ok=%v, want %q", stored.Runtime, ok, nativeRuntimeKind)
	}
}

// TestDeployRecordsResolvedRuntimeKind is the behavior-preservation regression for
// the deploy record: a Docker service is still persisted with Runtime
// "existing-docker" — now derived from the resolved kind rather than a literal.
func TestDeployRecordsResolvedRuntimeKind(t *testing.T) {
	st := newTestStore(t)
	fake := &fakeProvider{deployResult: runtime.ContainerInfo{
		ContainerID: "cid-1",
		Name:        "cashpilot-example",
		Image:       "example/image:1.0.0",
		Status:      "running",
	}}
	m := NewManager(fake, newTestCatalog(t), st)

	dep, err := m.Deploy(context.Background(), "example", map[string]string{"TOKEN": "abc"})
	if err != nil {
		t.Fatalf("Deploy error: %v", err)
	}
	if dep.Runtime != "existing-docker" {
		t.Fatalf("expected resolved runtime kind 'existing-docker', got %q", dep.Runtime)
	}
	if stored, ok, _ := st.GetDeployment("example"); !ok || stored.Runtime != "existing-docker" {
		t.Fatalf("expected stored runtime 'existing-docker', got ok=%v runtime=%q", ok, stored.Runtime)
	}
}

// TestListReturnsSingleProviderUnchanged pins that with only Docker registered the
// union List is exactly the Docker provider's list — identical to the old single
// m.runtime.List call.
func TestListReturnsSingleProviderUnchanged(t *testing.T) {
	st := newTestStore(t)
	want := []runtime.ContainerInfo{
		{Slug: "storj", ContainerID: "c1", Status: "running", Image: "i1"},
		{Slug: "mysterium", ContainerID: "c2", Status: "running", Image: "i2"},
	}
	m := NewManager(&fakeProvider{listResult: want}, newTestCatalog(t), st)

	got, err := m.List(context.Background())
	if err != nil {
		t.Fatalf("List error: %v", err)
	}
	if len(got) != 2 || got[0].Slug != "storj" || got[1].Slug != "mysterium" {
		t.Fatalf("expected the docker provider's list unchanged, got %+v", got)
	}
}

// TestListUnionsAcrossProviders proves List unions every registered provider's
// units once a second runtime kind is present.
func TestListUnionsAcrossProviders(t *testing.T) {
	st := newTestStore(t)
	docker := &fakeProvider{listResult: []runtime.ContainerInfo{{Slug: "storj"}}}
	native := &fakeProvider{listResult: []runtime.ContainerInfo{{Slug: "earnapp"}}}
	m := NewManager(docker, newTestCatalog(t), st)
	m.providers["native-process"] = native

	got, err := m.List(context.Background())
	if err != nil {
		t.Fatalf("List error: %v", err)
	}
	slugs := map[string]bool{}
	for _, c := range got {
		slugs[c.Slug] = true
	}
	if !slugs["storj"] || !slugs["earnapp"] {
		t.Fatalf("expected the union of both providers, got %v", slugs)
	}
}

// TestListNonFatalWhenOneProviderFails pins that a single failing provider does not
// blank the healthy ones: the union still returns the working provider's units.
func TestListNonFatalWhenOneProviderFails(t *testing.T) {
	st := newTestStore(t)
	docker := &fakeProvider{listResult: []runtime.ContainerInfo{{Slug: "storj"}}}
	broken := &fakeProvider{listErr: errors.New("native runtime down")}
	m := NewManager(docker, newTestCatalog(t), st)
	m.providers["native-process"] = broken

	got, err := m.List(context.Background())
	if err != nil {
		t.Fatalf("a single failing provider must be non-fatal, got err: %v", err)
	}
	if len(got) != 1 || got[0].Slug != "storj" {
		t.Fatalf("expected only the healthy provider's units, got %+v", got)
	}
}

// TestListErrorsWhenAllProvidersFail pins that when NO provider lists successfully
// the error surfaces — preserving the old single-provider failure behavior.
func TestListErrorsWhenAllProvidersFail(t *testing.T) {
	st := newTestStore(t)
	m := NewManager(&fakeProvider{listErr: errors.New("docker down")}, newTestCatalog(t), st)
	if _, err := m.List(context.Background()); err == nil {
		t.Fatal("expected an error when the only provider fails")
	}
}

// TestRefreshRecordsResolvedRuntimeKindPerProvider proves Refresh stamps each unit
// with the runtime that actually owns it, not a hardcoded literal.
func TestRefreshRecordsResolvedRuntimeKindPerProvider(t *testing.T) {
	st := newTestStore(t)
	docker := &fakeProvider{listResult: []runtime.ContainerInfo{{Slug: "storj", ContainerID: "d1", Status: "running", Image: "i"}}}
	native := &fakeProvider{listResult: []runtime.ContainerInfo{{Slug: "earnapp", ContainerID: "n1", Status: "running", Image: "i"}}}
	m := NewManager(docker, newTestCatalog(t), st)
	m.providers["native-process"] = native

	if _, err := m.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh error: %v", err)
	}
	if dep, ok, _ := st.GetDeployment("storj"); !ok || dep.Runtime != "existing-docker" {
		t.Fatalf("expected storj recorded under existing-docker, got ok=%v runtime=%q", ok, dep.Runtime)
	}
	if dep, ok, _ := st.GetDeployment("earnapp"); !ok || dep.Runtime != "native-process" {
		t.Fatalf("expected earnapp recorded under native-process, got ok=%v runtime=%q", ok, dep.Runtime)
	}
}

// TestValidateCredentials covers the deploy pre-validation used to validate BEFORE
// persisting (CashPilot-Desktop-ada): it mirrors Deploy's known/deployable/required gates.
func TestValidateCredentials(t *testing.T) {
	m := NewManager(&fakeProvider{}, newTestCatalog(t), newTestStore(t))
	if err := m.ValidateCredentials("does-not-exist", nil); err == nil || !strings.Contains(err.Error(), "unknown service") {
		t.Fatalf("unknown service: got %v", err)
	}
	if err := m.ValidateCredentials("manual-svc", nil); err == nil || !strings.Contains(err.Error(), "tracked manually") {
		t.Fatalf("manual only: got %v", err)
	}
	if err := m.ValidateCredentials("example", nil); err == nil || !strings.Contains(err.Error(), "missing required field") {
		t.Fatalf("missing required: got %v", err)
	}
	if err := m.ValidateCredentials("example", map[string]string{"TOKEN": "x"}); err != nil {
		t.Fatalf("valid creds should pass, got %v", err)
	}
}

// TestRequiredCredentialsMet covers the "Configured" badge check: true only when the
// current required fields are present, so an orphaned blob (wrong keys) reads false.
func TestRequiredCredentialsMet(t *testing.T) {
	m := NewManager(&fakeProvider{}, newTestCatalog(t), newTestStore(t))
	if m.RequiredCredentialsMet("does-not-exist", nil) {
		t.Fatal("unknown service must not be met")
	}
	if m.RequiredCredentialsMet("example", map[string]string{"ORPHAN": "old"}) {
		t.Fatal("an orphaned blob missing the required TOKEN must not read as met")
	}
	if !m.RequiredCredentialsMet("example", map[string]string{"TOKEN": "x"}) {
		t.Fatal("the required TOKEN present must read as met")
	}
}

// A value the catalog constrains with a pattern must match all of it before it is
// deployed, saved or counted as configured. Mysterium's UI_ADDRESS is the live case:
// the value lands on the node's command line, where "127.0.0.1, 10.0.0.1" becomes a
// stray argument and the node refuses to start.
func TestAPatternedValueMustMatchWhollyBeforeDeploy(t *testing.T) {
	const patternedYAML = `name: Patterned
slug: patterned
category: bandwidth
status: active
docker:
  image: example/patterned:1.0.0
  env:
    - key: UI_ADDRESS
      label: WebUI address
      default: "127.0.0.1"
      pattern: '(?:localhost|\d{1,3}(?:\.\d{1,3}){3})(?:,(?:localhost|\d{1,3}(?:\.\d{1,3}){3}))*'
`
	cat, err := catalog.LoadEmbedded(fstest.MapFS{"services/bandwidth/patterned.yml": {Data: []byte(patternedYAML)}})
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	fake := &fakeProvider{deployResult: runtime.ContainerInfo{ContainerID: "cid", Status: "running"}}
	m := NewManager(fake, cat, newTestStore(t))

	for _, bad := range []string{"127.0.0.1, 10.0.0.1", "127.0.0.1 --evil", "x127.0.0.1"} {
		if err := m.ValidateCredentials("patterned", map[string]string{"UI_ADDRESS": bad}); err == nil ||
			!strings.Contains(err.Error(), "WebUI address") {
			t.Errorf("ValidateCredentials accepted %q: %v", bad, err)
		}
		if m.RequiredCredentialsMet("patterned", map[string]string{"UI_ADDRESS": bad}) {
			t.Errorf("%q counted as configured", bad)
		}
		if _, err := m.Deploy(context.Background(), "patterned", map[string]string{"UI_ADDRESS": bad}); err == nil {
			t.Errorf("Deploy accepted %q", bad)
		}
	}
	if fake.deployCalls != 0 {
		t.Fatalf("a refused value still reached the runtime %d times", fake.deployCalls)
	}
	for _, good := range []string{"", "127.0.0.1", "127.0.0.1,172.18.0.1", "localhost"} {
		if err := m.ValidateCredentials("patterned", map[string]string{"UI_ADDRESS": good}); err != nil {
			t.Errorf("ValidateCredentials refused %q: %v", good, err)
		}
	}
}

// A port range must be in order and within 1..65535. Mysterium's UDP_PORTS is the
// live case: the node refuses to start on a reversed --udp.ports, and a pattern can
// only check the shape.
func TestAPortRangeMustBeInOrderBeforeDeploy(t *testing.T) {
	const rangedYAML = `name: Ranged
slug: ranged
category: bandwidth
status: active
docker:
  image: example/ranged:1.0.0
  env:
    - key: UDP_PORTS
      label: UDP port range
      default: "56000:56100"
      pattern: '[0-9]{4,5}:[0-9]{4,5}'
      port_range: true
`
	cat, err := catalog.LoadEmbedded(fstest.MapFS{"services/bandwidth/ranged.yml": {Data: []byte(rangedYAML)}})
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	fake := &fakeProvider{deployResult: runtime.ContainerInfo{ContainerID: "cid", Status: "running"}}
	m := NewManager(fake, cat, newTestStore(t))

	for _, bad := range []string{"56100:56000", "56000:70000", "56000-56100", "56000"} {
		if err := m.ValidateCredentials("ranged", map[string]string{"UDP_PORTS": bad}); err == nil ||
			!strings.Contains(err.Error(), "UDP port range") {
			t.Errorf("ValidateCredentials accepted %q: %v", bad, err)
		}
		if _, err := m.Deploy(context.Background(), "ranged", map[string]string{"UDP_PORTS": bad}); err == nil {
			t.Errorf("Deploy accepted %q", bad)
		}
	}
	if fake.deployCalls != 0 {
		t.Fatalf("a refused value still reached the runtime %d times", fake.deployCalls)
	}
	for _, good := range []string{"", "56000:56100", "41000:41000"} {
		if err := m.ValidateCredentials("ranged", map[string]string{"UDP_PORTS": good}); err != nil {
			t.Errorf("ValidateCredentials refused %q: %v", good, err)
		}
	}
}

// A pattern Go cannot compile refuses the value rather than letting it through
// unchecked: the field exists because the wrong value stops the service.
func TestAPatternThatDoesNotCompileRefusesTheValue(t *testing.T) {
	const brokenYAML = `name: Broken
slug: broken
category: bandwidth
status: active
docker:
  image: example/broken:1.0.0
  env:
    - key: ADDR
      label: Address
      pattern: '(unclosed'
`
	cat, err := catalog.LoadEmbedded(fstest.MapFS{"services/bandwidth/broken.yml": {Data: []byte(brokenYAML)}})
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	m := NewManager(&fakeProvider{}, cat, newTestStore(t))
	if err := m.ValidateCredentials("broken", map[string]string{"ADDR": "127.0.0.1"}); err == nil ||
		!strings.Contains(err.Error(), "Address") {
		t.Fatalf("a value checked against an uncompilable pattern was accepted: %v", err)
	}
}

// A port_range default is never checked on deploy (only typed values are), so a
// reversed default would match its pattern and reach the node's command line.
func TestEveryVendoredPortRangeDefaultIsInOrder(t *testing.T) {
	cat, err := catalog.LoadEmbedded(os.DirFS(filepath.Join("..", "..")))
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	var checked int
	for _, svc := range cat.List() {
		for _, item := range svc.Docker.Env {
			if !item.PortRange {
				continue
			}
			checked++
			if item.Default != "" && !isPortRange(item.Default) {
				t.Errorf("%s %s: default %q is not an in-order port range", svc.Slug, item.Key, item.Default)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no vendored entry declares port_range; this test would pass by checking nothing")
	}
	if isPortRange("56100:56000") {
		t.Fatal("isPortRange accepts a reversed range, so the loop above proves nothing")
	}
}

// A runtime that cannot read a window of logs (the native supervisor, a test fake)
// answers with an error, so the health check judges nothing rather than guessing.
func TestLogsMatchingRefusesARuntimeWithoutAWindow(t *testing.T) {
	m := NewManager(&fakeProvider{}, newTestCatalog(t), newTestStore(t))
	if _, err := m.LogsMatching(context.Background(), "example", time.Hour, regexp.MustCompile("x"), 10); err == nil {
		t.Fatal("LogsMatching answered from a runtime that cannot read a window")
	}
}
