package services

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/noderead"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// defaultRuntimeKind is the runtime-kind key the Docker provider is registered
// under. It is exactly the value config.RuntimeProvider defaults to and the value
// every existing deployment row carries in its Runtime column, so resolving an
// empty or unknown kind to this provider leaves all of today's data and behavior
// unchanged while giving the app a registry that can hold more than one runtime
// (e.g. a future native process runtime) later.
const defaultRuntimeKind = "existing-docker"

// nativeRuntimeKind is the registry key the NativeProcessProvider registers under. A
// service that declares a native binary for THIS host is routed here (see
// kindForService); image-only services stay on the Docker default.
const nativeRuntimeKind = runtime.NativeRuntimeKind

// Manager owns the runtime provider registry and reconciles it against the store.
// providers is keyed by runtime kind; defaultKind is the kind used when a
// deployment or service does not name one — which is every service today, since
// Docker is the only registered runtime.
type Manager struct {
	providers   map[string]runtime.Provider
	defaultKind string
	catalog     *catalog.Catalog
	store       *store.Store

	// copies holds, per slug, the units of copies 2..N as the last Refresh (or a
	// deploy since) saw them. The store keeps one row per service, the first copy's,
	// so this is where the dashboard reads the others from.
	mu     sync.Mutex
	copies map[string][]runtime.ContainerInfo

	// customMu serialises creating, editing and deleting custom services, so two
	// saves cannot pick the same slug.
	customMu sync.Mutex
	// customDeploying counts, per slug, the deploys of a custom service in flight;
	// DeleteCustom refuses a slug in it. Guarded by customMu.
	customDeploying map[string]int

	// proxy is the state of proxied copies between ticks (proxies.go).
	proxy proxyState

	// failedStarts is when StartFailedStarts last tried each container (failed_starts.go).
	failedStarts failedStartState

	// deployLocks holds one lock per slug, taken for the whole of DeployWith,
	// DeployRouted and DeployProxied (lockDeploy): each reads the service's route and
	// deployment, then writes them after a pull or a tunnel start, so two deploys of
	// one service in flight could each decide on what the other is about to change.
	// Remove and RemoveProxied take it too, so a removal never lands between a
	// deploy's record and its start.
	deployLocksMu sync.Mutex
	deployLocks   map[string]*sync.Mutex

	// stops is when the owner last stopped each service, so an automatic restart
	// does not start it again (auto_restart.go).
	stops ownerStops
}

// lockDeploy takes slug's deploy lock and returns its release.
func (m *Manager) lockDeploy(slug string) func() {
	m.deployLocksMu.Lock()
	if m.deployLocks == nil {
		m.deployLocks = map[string]*sync.Mutex{}
	}
	l := m.deployLocks[slug]
	if l == nil {
		l = &sync.Mutex{}
		m.deployLocks[slug] = l
	}
	m.deployLocksMu.Unlock()
	l.Lock()
	return l.Unlock
}

// NewManager builds a Manager whose registry holds the given provider under
// defaultRuntimeKind, which also becomes the default kind. The signature is
// unchanged: callers still pass the single Docker provider, so the app stays
// single-runtime in behavior until a second provider is registered.
func NewManager(provider runtime.Provider, cat *catalog.Catalog, st *store.Store) *Manager {
	return &Manager{
		providers:   map[string]runtime.Provider{defaultRuntimeKind: provider},
		defaultKind: defaultRuntimeKind,
		catalog:     cat,
		store:       st,
	}
}

// Register adds a provider under the given runtime kind. It is the registration point
// the app uses to plug in additional runtimes (e.g. the native process runtime) after
// construction. Call it during Startup before the manager is shared with background
// reconciliation goroutines; it is not synchronized against a running Refresh.
func (m *Manager) Register(kind string, provider runtime.Provider) {
	m.providers[kind] = provider
}

// HasNativeRuntime reports whether a provider is registered under the native
// runtime kind. Native execution has no external dependency (no daemon or socket
// to reach), so a registered native provider is by construction available — the app
// surfaces this alongside Docker's Status so onboarding can proceed on either
// signal. It reflects registration only; it never probes a running process.
func (m *Manager) HasNativeRuntime() bool {
	_, ok := m.providers[nativeRuntimeKind]
	return ok
}

// NativeServices names the services in list that the native runtime would run on
// this machine: those kindForService routes to it. Without Docker these are the
// only ones that can run, so an empty list means nothing can.
func (m *Manager) NativeServices(list []catalog.Service) []string {
	names := []string{}
	for _, svc := range list {
		if m.kindForService(svc) == nativeRuntimeKind {
			names = append(names, svc.Name)
		}
	}
	return names
}

// kindForService picks the runtime kind a service should deploy onto. A service that
// declares a native binary for THIS host (GOOS/GOARCH) is preferred onto the native
// runtime when that provider is registered; every other service — image-only, or with
// no native binary for this platform — resolves to the default Docker runtime. This is
// the minimal, documented native-vs-docker selection for Phase 2: it never routes an
// image service away from Docker, and it is a no-op when the native provider is absent
// (e.g. single-runtime tests), so Docker routing is unchanged there.
func (m *Manager) kindForService(svc catalog.Service) string {
	if _, ok := m.providers[nativeRuntimeKind]; ok {
		if _, has := svc.NativeBinaryFor(goruntime.GOOS, goruntime.GOARCH); has {
			return nativeRuntimeKind
		}
	}
	return ""
}

// resolveProvider returns the provider registered for kind together with the kind
// actually used. An empty or unregistered kind falls back to the default provider
// (existing-docker) — which is every deployment today — so callers can persist the
// returned kind instead of a hardcoded literal and always record the runtime that
// really served the request.
func (m *Manager) resolveProvider(kind string) (runtime.Provider, string) {
	if kind != "" {
		if p, ok := m.providers[kind]; ok {
			return p, kind
		}
	}
	return m.providers[m.defaultKind], m.defaultKind
}

// providerForSlug resolves the provider that owns a deployed service from the
// deployment's recorded runtime kind, defaulting to the Docker provider when the
// deployment is absent or its kind is unset/unknown. With only Docker registered
// this always returns the Docker provider, so lifecycle operations are unchanged.
func (m *Manager) providerForSlug(slug string) runtime.Provider {
	kind := ""
	if dep, ok, err := m.store.GetDeployment(slug); err == nil && ok {
		kind = dep.Runtime
	}
	provider, _ := m.resolveProvider(kind)
	return provider
}

// refuseRetired rejects a service the catalog has retired (dead, dropped or broken).
//
// Retired is the same rule that hides a service from the UI, and the reason is the
// same one: the programme is gone, or the client no longer works, so deploying it
// burns a container and a signup on something that cannot pay. The card is hidden, so
// the only way here is a stale slug — a saved wizard selection, a direct binding call
// — and until now nothing on the deploy path looked at status at all.
//
// It is also what makes a retired entry's floating image harmless: the catalog stops
// pinning a digest for an image nobody will ever pull, and this is the check that
// keeps "nobody will ever pull it" true.
func refuseRetired(svc catalog.Service) error {
	if !catalog.IsRetired(svc.Status) {
		return nil
	}
	return errors.New(i18n.T("go.services.retired", "name", svc.Name, "status", strconv.Quote(svc.Status)))
}

// Deploy deploys slug from the image its deployment already uses: the catalog's, or
// the one the user chose on an earlier deploy. It is DeployImage with the image left
// out, which is what every caller that never shows an Image box should mean.
func (m *Manager) Deploy(ctx context.Context, slug string, credentials map[string]string) (store.Deployment, error) {
	return m.DeployImage(ctx, slug, credentials, nil)
}

// imageRef is a plain image reference: repository[:tag][@sha256:digest], with an
// optional registry host (and port) in front. No scheme, no spaces, nothing Docker
// would read as an option. The web app refuses the same shapes.
var imageRef = regexp.MustCompile(`^` +
	`(?:[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?(?::[0-9]{1,5})?/)?` +
	`[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*` +
	`(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*` +
	`(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?` +
	`(?:@sha256:[a-f0-9]{64})?` +
	`$`)

// ValidateImage refuses a typed image that is not an image reference. "" is valid:
// it means the catalog image.
func ValidateImage(image string) error {
	image = strings.TrimSpace(image)
	if image != "" && (len(image) > 255 || !imageRef.MatchString(image)) {
		return errors.New(i18n.T("go.services.invalidImage", "format", "repository[:tag][@digest]"))
	}
	return nil
}

// customImage is the image this deploy runs instead of the catalog's, or "" for the
// catalog's. A typed image wins; nil (the box left out) keeps the recorded choice.
func customImage(requested *string, recorded string) (string, error) {
	if requested == nil {
		return recorded, nil
	}
	if err := ValidateImage(*requested); err != nil {
		return "", err
	}
	return strings.TrimSpace(*requested), nil
}

// DeployImage deploys slug, running image instead of the catalog's when one is given.
// nil keeps the image the deployment already records, "" goes back to the catalog,
// and anything else must pass ValidateImage before the runtime is touched. The choice
// is recorded with the deployment, so every later redeploy keeps it until cleared.
//
// Only the image changes. Capabilities, devices, ports, the entrypoint and the stop
// timeout still come from the catalog entry, so a different image gains nothing the
// service does not already have.
func (m *Manager) DeployImage(ctx context.Context, slug string, credentials map[string]string, image *string) (store.Deployment, error) {
	return m.DeployWith(ctx, slug, credentials, DeployOptions{Image: image})
}

// DeployOptions are the deploy form's choices beyond the credentials. A nil field
// means the box was left alone, and the deployment keeps what it already records.
type DeployOptions struct {
	// Image: see DeployImage.
	Image *string
	// Instances is how many copies of the service to run; see ScalingLimit.
	Instances *int
	// LeaveRoute is the owner's confirmation that a service routed through a proxy
	// (routes.go) runs from this machine's own IP from now on. Its routed copy is
	// removed first, since both would run the same device.
	LeaveRoute bool
	// Wallet is the owner's wallet choice for a service that keeps its wallet seed in
	// a file (wallet.go). nil keeps the wallet the node has, moving a seed stored
	// before the file existed into it.
	Wallet        *runtime.WalletRequest
	AdminApproval *runtime.AdminStep
	// ExpectedContainer is the only container the deploy may replace (see
	// runtime.DeploySpec.ExpectedContainer); nil replaces whatever runs, as the
	// Deploy button does.
	ExpectedContainer *string
	// FollowTag and SettleSeconds are an app image update (internal/imageupdates):
	// see runtime.DeploySpec. Only the first copy is deployed this way; the update
	// leaves a service with more copies alone.
	FollowTag     bool
	SettleSeconds int
	// ExpectImage is the build the update's check found: see runtime.DeploySpec.
	ExpectImage string
	// CheckedAt, when set, is the moment the update's check began. The deploy is
	// refused when the owner stopped the service since then or it is not running
	// now, and it holds the lock a Stop takes, so a Stop pressed during the update
	// waits for it and is never undone by the check period.
	CheckedAt time.Time
	// ImageUpdate, when set, receives what the update did with the old image.
	ImageUpdate func(*runtime.ImageUpdateResult)
}

// DeployTarget names the container a deploy of slug would replace: its full ID, or
// runtime.NoContainer. It reads no logs.
func (m *Manager) DeployTarget(ctx context.Context, slug string) (string, error) {
	kind, name := "", slug
	if svc, ok := m.catalog.Get(slug); ok {
		kind, name = m.kindForService(svc), svc.Name
	}
	provider, _ := m.resolveProvider(kind)
	reader, ok := provider.(runtime.DeployTargetReader)
	if !ok {
		return "", runtime.ErrNoDeployTarget
	}
	if err := refuseOtherCopies(ctx, provider, slug, name); err != nil {
		return "", err
	}
	if svc, ok := m.catalog.Get(slug); ok {
		dep, found, err := m.store.GetDeployment(slug)
		if err != nil {
			return "", err
		}
		if found {
			if err := refuseRecordedCopies(min(dep.Instances, m.ScalingLimit(svc).Max), name); err != nil {
				return "", err
			}
		}
	}
	return reader.DeployTarget(ctx, slug)
}

// OtherCopiesError is a checked deploy refused because copies 2..N of the service
// exist here. A redeploy replaces them too, or removes them, and a checked deploy
// names only the first copy's container, so it would touch containers nobody
// approved. It is an ErrNoDeployTarget.
type OtherCopiesError struct {
	Name   string
	Copies int
	// Recorded is set when the copies are only in the stored count, not running:
	// a copy that failed to start, or one removed outside CashPilot. A redeploy
	// starts them again.
	Recorded bool
}

func (e *OtherCopiesError) Error() string {
	if e.Recorded {
		return fmt.Sprintf("%s is set to run %d copies on that computer, and a redeploy starts every copy, so your CashPilotClub cannot name every container it would touch. Redeploy it in CashPilotClub Desktop on that computer, or lower it to one copy there", e.Name, e.Copies+1)
	}
	copies := "copies"
	if e.Copies == 1 {
		copies = "copy"
	}
	return fmt.Sprintf("%s has %d more %s on that computer, and a redeploy replaces them too, so your CashPilotClub cannot name every container it would replace. Redeploy it in CashPilotClub Desktop on that computer, or lower it to one copy there", e.Name, e.Copies, copies)
}

func (e *OtherCopiesError) Unwrap() error { return runtime.ErrNoDeployTarget }

// refuseOtherCopies is an OtherCopiesError when copies above 1 of slug exist,
// running or stopped.
func refuseOtherCopies(ctx context.Context, provider runtime.Provider, slug, name string) error {
	copier, ok := provider.(runtime.CopyProvider)
	if !ok {
		return nil
	}
	copies, err := copier.Copies(ctx, slug)
	if err != nil {
		return err
	}
	if len(copies) > 0 {
		return &OtherCopiesError{Name: name, Copies: len(copies)}
	}
	return nil
}

// refuseRecordedCopies is an OtherCopiesError when the deploy would run more than
// one copy: copies 2..N start on every redeploy even when none of them exists yet.
func refuseRecordedCopies(instances int, name string) error {
	if instances > 1 {
		return &OtherCopiesError{Name: name, Copies: instances - 1, Recorded: true}
	}
	return nil
}

// DeployWith deploys slug with the given options. The first copy is deployed exactly
// as a single-copy service always was; copies 2..N follow it, and copies above N that
// are still running are removed, highest first.
func (m *Manager) DeployWith(ctx context.Context, slug string, credentials map[string]string, opts DeployOptions) (store.Deployment, error) {
	deployment, _, err := m.DeployWallet(ctx, slug, credentials, opts)
	return deployment, err
}

// DeployWallet is DeployWith that also returns what the deploy did with the service's
// wallet seed file: nil for a service with none. A new wallet's phrase is in it, for
// the caller to show once and drop; it is stored nowhere.
// If the first copy starts and a later step fails, it returns the deployment with
// the error and no wallet result.
func (m *Manager) DeployWallet(ctx context.Context, slug string, credentials map[string]string, opts DeployOptions) (store.Deployment, *runtime.WalletResult, error) {
	if !opts.CheckedAt.IsZero() {
		// Before the deploy lock, as RestartStuck takes them.
		defer m.stops.lock(slug)()
		running := false
		if !m.stops.since(slug, opts.CheckedAt) {
			var err error
			if running, err = m.runningRead(ctx, slug); err != nil {
				// Not known to be stopped: the reason is the runtime's.
				return store.Deployment{}, nil, wrapText(i18n.T("go.services.update.unread", "slug", slug, "error", err.Error()), err)
			}
		}
		if !running {
			return store.Deployment{}, nil, errors.New(i18n.T("go.services.update.stopped", "slug", slug))
		}
	}
	defer m.lockDeploy(slug)()
	svc, ok := m.catalog.Get(slug)
	if !ok {
		return store.Deployment{}, nil, errors.New(i18n.T("go.services.unknownService", "slug", slug))
	}
	if svc.ManualOnly {
		return store.Deployment{}, nil, errors.New(i18n.T("go.services.manual", "name", svc.Name))
	}
	if err := refuseRetired(svc); err != nil {
		return store.Deployment{}, nil, err
	}
	if svc.Custom {
		// A custom service runs its saved definition: the image and the variables are
		// changed by editing it, never in the deploy form, so neither the Image box nor
		// typed credentials reach the container.
		if opts.Image != nil && strings.TrimSpace(*opts.Image) != "" {
			return store.Deployment{}, nil, errors.New(i18n.T("go.services.customImageInForm"))
		}
		empty := ""
		opts.Image = &empty
		credentials = nil
		revealed, release, err := m.holdCustom(slug)
		if err != nil {
			return store.Deployment{}, nil, err
		}
		defer release()
		svc = revealed
	}
	if err := validateRequired(svc, credentials); err != nil {
		return store.Deployment{}, nil, err
	}
	// The wallet seed leaves the credentials here, before anything is touched: it
	// reaches the runtime only as the wallet request, which writes it into its file.
	wallet, credentials, err := m.walletFor(svc, slug, credentials, opts.Wallet)
	if err != nil {
		m.store.RecordEvent(slug, "deploy_refused", err.Error())
		return store.Deployment{}, nil, err
	}
	if err := m.refuseHeld(slug, "deployed"); err != nil {
		m.store.RecordEvent(slug, "deploy_refused", err.Error())
		return store.Deployment{}, nil, err
	}
	leaving, routed, err := m.directAllowed(svc, slug, opts.LeaveRoute)
	if err != nil {
		m.store.RecordEvent(slug, "deploy_refused", err.Error())
		return store.Deployment{}, nil, err
	}
	recorded, recordedCopies := "", 1
	dep, found, err := m.store.GetDeployment(slug)
	if err != nil && opts.ExpectedContainer != nil {
		// A checked deploy must know how many copies are recorded (see
		// refuseRecordedCopies), so it does not guess one.
		return store.Deployment{}, nil, err
	}
	if err == nil && found {
		recorded = dep.CustomImage
		recordedCopies = max(dep.Instances, 1)
	}
	custom, err := customImage(opts.Image, recorded)
	if err != nil {
		return store.Deployment{}, nil, err
	}
	instances := recordedCopies
	if opts.Instances != nil {
		instances = *opts.Instances
	}
	if instances < 1 || instances > MaxInstances {
		return store.Deployment{}, nil, errors.New(i18n.T("go.services.instancesRange", "max", MaxInstances))
	}
	limit := m.ScalingLimit(svc)
	if instances > limit.Max {
		if opts.Instances != nil {
			return store.Deployment{}, nil, errors.New(limit.Reason)
		}
		// The recorded count is no longer allowed (the catalog changed since). A
		// redeploy that did not ask for a count runs what is allowed, and the
		// scale-down below removes the excess, instead of refusing a deploy the
		// locked box gives the user no way to fix.
		instances = limit.Max
	}

	// Route the service to its runtime: native when it declares a native binary for
	// this host and the native provider is registered, else the default Docker
	// runtime. Record whatever kind actually served the deploy so the persisted
	// Runtime is derived rather than a hardcoded literal.
	kind := m.kindForService(svc)
	if custom != "" && svc.Docker.FenceGated {
		// It holds NET_ADMIN in its own namespace, so it runs only the image the
		// catalog pins (web app/main.py _fence_gated_spec).
		return store.Deployment{}, nil, errors.New(i18n.T("go.services.pinnedNetAdmin", "name", svc.Name))
	}
	if custom != "" && svc.Docker.GPU != nil {
		// The GPU grant trusts the reviewed image the catalog pins, not whatever runs
		// under its name (web app/orchestrator.py gpu_grant_for_deploy).
		return store.Deployment{}, nil, errors.New(i18n.T("go.services.pinnedGPU", "name", svc.Name))
	}
	if custom != "" {
		// The chosen image replaces the catalog's and every per-architecture
		// override with it: it is the user's answer for this machine. An image only
		// runs on Docker, so it also keeps the service off the native runtime.
		svc.Docker.Image = custom
		svc.Docker.ImageByArch = nil
		kind = ""
	}
	provider, runtimeKind := m.resolveProvider(kind)
	if opts.ExpectedContainer != nil {
		// Only a runtime that compares it may take a checked deploy: any other would
		// replace whatever runs.
		reader, ok := provider.(runtime.DeployTargetReader)
		if !ok {
			return store.Deployment{}, nil, runtime.ErrNoDeployTarget
		}
		if err := refuseOtherCopies(ctx, provider, slug, svc.Name); err != nil {
			return store.Deployment{}, nil, err
		}
		if err := refuseRecordedCopies(instances, svc.Name); err != nil {
			return store.Deployment{}, nil, err
		}
		// Compared first under this lock, as the CashPilot worker does, so a stale
		// request is refused before an image pull or a wallet step. The runtime
		// compares again right before it replaces anything.
		actual, err := reader.DeployTarget(ctx, slug)
		if err != nil {
			return store.Deployment{}, nil, err
		}
		if actual != *opts.ExpectedContainer {
			return store.Deployment{}, nil, &runtime.DeployTargetChanged{Actual: actual}
		}
	}
	if runtimeKind != nativeRuntimeKind {
		if err := checkPublished(svc, credentials); err != nil {
			return store.Deployment{}, nil, refusedDeploy(svc, err)
		}
	}
	// Copies are read only when copies are involved, so a plain deploy asks the
	// runtime nothing it did not ask before. A service limited to one copy is always
	// read: a scale-down whose removal failed has already stored the lower count, and
	// its leftover copies (a GPU entry's would share the one GPU) go on this deploy.
	copier, _ := provider.(runtime.CopyProvider)
	if instances > 1 && copier == nil {
		return store.Deployment{}, nil, errors.New(i18n.T("go.services.onceOnRuntime", "name", svc.Name, "runtime", runtimeKind))
	}
	var running []int
	if copier != nil && (opts.Instances != nil || recordedCopies > 1 || limit.Max == 1) {
		if running, err = copier.Copies(ctx, slug); err != nil {
			return store.Deployment{}, nil, err
		}
	}

	if routed {
		// The routed copy runs the same device ids, so it goes before the service
		// runs from this machine's own IP; a copy that cannot go stops the switch.
		if err := m.removeProxied(ctx, slug, leaving); err != nil {
			return store.Deployment{}, nil, fmt.Errorf("%s: %w", i18n.T("go.services.proxiedNotRemoved", "name", svc.Name, "proxy", leaving), err)
		}
	}
	m.store.RecordEvent(slug, "pull_start", deploySource(ctx, provider, svc, runtimeKind))
	// Every container this deploy makes carries its generation, and the row is
	// recorded with it before copy 2 is made: a removal of an older generation
	// never takes them, whenever it lands (RemoveOnEngine).
	generation := store.NewGeneration()
	info, err := provider.Deploy(ctx, runtime.DeploySpec{Slug: slug, Service: svc, Env: credentials, Wallet: wallet, AdminApproval: opts.AdminApproval, ExpectedContainer: opts.ExpectedContainer, FollowTag: opts.FollowTag, SettleSeconds: opts.SettleSeconds, ExpectImage: opts.ExpectImage, Generation: generation}, func(message string) {
		m.store.RecordEvent(slug, "runtime_progress", message)
	})
	if err != nil {
		m.store.RecordEvent(slug, "deploy_error", err.Error())
		if routed {
			// The routed copy is already gone: say so, not only that this deploy failed.
			err = m.routeLeftError(svc, slug, leaving, err)
		}
		return store.Deployment{}, nil, err
	}
	if opts.ImageUpdate != nil && info.ImageUpdate != nil {
		opts.ImageUpdate(info.ImageUpdate)
	}

	deployment := store.Deployment{
		Slug:        slug,
		ContainerID: info.ContainerID,
		Name:        info.Name,
		Image:       info.Image,
		Status:      info.Status,
		Runtime:     runtimeKind,
		CPUPercent:  info.CPUPercent,
		MemoryMB:    info.MemoryMB,
		Generation:  generation,
	}
	if err := m.store.RecordDeployment(deployment); err != nil {
		return deployment, nil, err
	}
	m.ClearRemovedMark(slug)
	if err := m.store.SetCustomImage(slug, custom); err != nil {
		return deployment, nil, err
	}
	deployment.CustomImage = custom
	// The count is recorded before the extra copies start: if one fails, the next
	// redeploy still knows how many this machine should run and tries again.
	if err := m.store.SetInstances(slug, instances); err != nil {
		return deployment, nil, err
	}
	deployment.Instances = instances
	m.afterWallet(slug, svc, info.Wallet)
	if info.Wallet != nil {
		deployment.WalletAddress = info.Wallet.Address
	}
	m.store.RecordEvent(slug, "deployed", info.ContainerID)
	if routed {
		// It runs from this machine's own IP now, as the owner confirmed.
		if err := m.store.DeleteRoute(slug); err != nil {
			m.store.RecordEvent(slug, "route_error", err.Error())
		}
		m.store.RecordEvent(slug, "route_left", fmt.Sprintf("proxy %d", leaving))
	}

	var copies []runtime.ContainerInfo
	for n := 2; n <= instances; n++ {
		copyInfo, err := provider.Deploy(ctx, runtime.DeploySpec{Slug: slug, Service: svc, Env: credentials, Instance: n, Generation: generation}, func(message string) {
			m.store.RecordEvent(slug, "runtime_progress", message)
		})
		if err != nil {
			m.store.RecordEvent(slug, "deploy_error", fmt.Sprintf("copy %d: %v", n, err))
			m.setCopies(slug, copies)
			err = fmt.Errorf("%s: %w", i18n.T("go.services.copyFailed", "copy", n, "name", svc.Name), err)
			if n < instances {
				err = wrapText(i18n.T("go.services.skippedRest", "error", err), err)
			}
			return deployment, nil, err
		}
		copies = append(copies, copyInfo)
	}
	// A copy's own volume Docker kept when the copy went: the copy is gone, so
	// this answer is the last thing that names it.
	var volumesLeft []error
	for i := len(running) - 1; i >= 0; i-- {
		if n := running[i]; n > instances {
			// A copy scaled away takes its own volume_per_copy volumes with it: they
			// hold only that copy's device id. Copy 1's are never among them.
			var left *runtime.VolumesLeftError
			if err := copier.RemoveCopy(ctx, slug, n, m.stopTimeout(slug), svc.Docker.OwnCopyVolumes(n)); errors.As(err, &left) {
				// The copy is gone; only its volume stayed. Recorded, and the
				// scale-down goes on, as the web worker's remove_instance does,
				// and the deploy answers with it at the end.
				m.store.RecordEvent(slug, "remove_error", fmt.Sprintf("copy %d: %v", n, err))
				volumesLeft = append(volumesLeft, err)
			} else if err != nil {
				m.store.RecordEvent(slug, "remove_error", fmt.Sprintf("copy %d: %v", n, err))
				m.setCopies(slug, copies)
				err = fmt.Errorf("%s: %w", i18n.T("go.services.copyNotRemoved", "copy", n, "name", svc.Name), err)
				return deployment, nil, withVolumesLeft(err, volumesLeft)
			}
			m.store.RecordEvent(slug, "removed", fmt.Sprintf("copy %d", n))
		}
	}
	m.setCopies(slug, copies)
	return deployment, info.Wallet, errors.Join(volumesLeft...)
}

func (m *Manager) Stop(ctx context.Context, slug string) error {
	// Before the stop, under the lock an automatic restart takes: a restart in
	// flight finishes first, and one that comes after sees this Stop.
	defer m.stops.lock(slug)()
	m.stops.record(slug)
	if id, ok := m.Route(slug); ok {
		return m.StopProxied(ctx, slug, id)
	}
	if err := m.providerForSlug(slug).Stop(ctx, slug, m.stopTimeout(slug)); err != nil {
		m.store.RecordEvent(slug, "stop_error", err.Error())
		return err
	}
	m.setStatus(slug, "stopped")
	m.store.RecordEvent(slug, "stopped", "")
	return nil
}

// afterStatusRead runs between setStatus's read of the row and its write; a
// seam for tests.
var afterStatusRead = func(string) {}

// setStatus writes status into slug's row once a stop, a start or a restart
// left the container in it. It holds no lock another Desktop process honours,
// so it reads the row with its revision and writes it back only at that
// revision (store.UpsertDeploymentAt). A deploy or a removal that lands
// between the read and the write wins: the deploy's row stays as the deploy
// wrote it, and a removed row stays gone, with its removal mark. The dropped
// write is recorded as a status_kept event, and the next refresh writes what
// the engine shows. With no row there is nothing to write.
func (m *Manager) setStatus(slug, status string) {
	dep, rev, ok, err := m.store.GetDeploymentWithRevision(slug)
	if err != nil || !ok {
		return
	}
	afterStatusRead(slug)
	dep.Status = status
	if wrote, err := m.store.UpsertDeploymentAt(dep, rev); err == nil && !wrote {
		m.store.RecordEvent(slug, "status_kept", fmt.Sprintf("%s not written: the service was deployed or removed since its row was read, so the row stays as that left it", status))
	}
}

func (m *Manager) Start(ctx context.Context, slug string) error {
	if id, ok := m.Route(slug); ok {
		return m.StartProxied(ctx, slug, id)
	}
	// A restore holds the deploy lock from before its hold is on disk until its data
	// read back, so a start never lands on the container it is still writing.
	defer m.lockDeploy(slug)()
	if err := m.startAllowed(slug); err != nil {
		m.store.RecordEvent(slug, "start_error", err.Error())
		return err
	}
	if err := m.providerForSlug(slug).Start(ctx, slug); err != nil {
		err = m.namedAdminApproval(slug, err)
		m.store.RecordEvent(slug, "start_error", err.Error())
		return err
	}
	m.setStatus(slug, "running")
	m.store.RecordEvent(slug, "started", "")
	return nil
}

func (m *Manager) Restart(ctx context.Context, slug string) error {
	if id, ok := m.Route(slug); ok {
		if err := m.StopProxied(ctx, slug, id); err != nil {
			return err
		}
		return m.StartProxied(ctx, slug, id)
	}
	defer m.lockDeploy(slug)() // as Start: never while a restore writes the service
	if err := m.startAllowed(slug); err != nil {
		m.store.RecordEvent(slug, "restart_error", err.Error())
		return err
	}
	if err := m.providerForSlug(slug).Restart(ctx, slug, m.stopTimeout(slug)); err != nil {
		err = m.namedAdminApproval(slug, err)
		m.store.RecordEvent(slug, "restart_error", err.Error())
		return err
	}
	m.setStatus(slug, "running")
	m.store.RecordEvent(slug, "restarted", "")
	return nil
}

// stopTimeout is the grace period this service's catalog entry asks for, in seconds,
// or 0 when the service has left the catalog and nothing can say.
//
// The catalog is read on EVERY stop, restart and remove, not just on deploy, for the
// same reason the web worker does it: the entry is the current answer. Storj asks for
// 300 seconds because a storage node has to flush before it goes, and a node deployed
// last month, before that number existed or when it was lower, has to get those 300
// seconds too. Reading only what the container was built with would have left every
// already-running node on the old value until somebody redeployed it.
func (m *Manager) stopTimeout(slug string) int {
	svc, ok := m.catalog.Get(slug)
	if !ok {
		return 0
	}
	return runtime.StopTimeoutSeconds(svc)
}

// criticalTargets is what the catalog says about this service's unrecoverable data.
// nil means the service is no longer in the catalog, so nothing can be said — which
// the runtime treats as "assume every volume matters" rather than as permission.
func (m *Manager) criticalTargets(slug string) map[string]string {
	svc, ok := m.catalog.Get(slug)
	if !ok {
		return nil
	}
	return runtime.CriticalTargets(svc)
}

// PlanRemoval reports what removing a service would delete, so the confirmation the
// user is shown can name the data instead of saying "and its volumes".
func (m *Manager) PlanRemoval(ctx context.Context, slug string) (runtime.RemovalPlan, error) {
	return m.providerForSlug(slug).PlanRemoval(ctx, slug, m.criticalTargets(slug))
}

// Remove removes the service. deleteData decides whether the data it stored goes with
// it; allowCritical is the separate yes needed for the volumes whose loss cannot be
// undone. Both default to false, so the ordinary "remove this service" leaves every
// node identity and keystore on disk for a later redeploy to pick up.
//
// It holds the service's deploy lock, as DeployWith and DeployRouted do: a routed
// deploy saves its copy record before the copy starts, and a removal in between
// would take the record and leave the new copy running with none.
func (m *Manager) Remove(ctx context.Context, slug string, deleteData, allowCritical bool) error {
	return m.remove(ctx, slug, deleteData, allowCritical, "", nil)
}

// ErrDeploymentSuperseded is a removal of a deployment row that is gone, or
// replaced by a later deploy of the slug, or given a proxied copy, since the
// caller read it. The removal leaves the row and the proxied records as they
// are. Containers of the generations it read may already be gone by then;
// what a later deploy made never is (RemoveOnEngine).
var ErrDeploymentSuperseded = errors.New("the deployment was removed, or deployed again, since it was read")

// RemoveOnEngine is Remove with the data kept, of the deployment row whose
// Generation is gen, on the Docker engine ref names: its address, the socket
// file a list read there and the ID it gave.
//
// Under the service's deploy lock it reads the row again, with its revision
// and every generation the row has had (store.DeploymentSnapshot). With no
// row, or a row of another generation, it returns ErrDeploymentSuperseded and
// touches nothing: no container, no event, no removal mark. Otherwise it
// removes as Remove does, but takes only what it owns. The deploy lock holds
// only within this process, and another Desktop process can deploy the
// service again at any point of the removal; what that deploy makes must
// stay, so ownership never depends on when it lands:
//
//   - The service's own container goes by the ID the row names, not by its
//     name, so a container a later deploy made under the same name is never
//     the one removed. A row with no ID goes by name, and only while the
//     removal owns what holds the name, by the rule below: a newer deploy's
//     copy 1 there stays running, and the removal stops with
//     ErrDeploymentSuperseded (runtime.ErrNotOwned).
//   - Copies 2 and up go by the IDs a list right after the row read gave, and
//     each only while its generation label (runtime.LabelGeneration) is one
//     the snapshot holds. A deploy labels its containers with the generation
//     it records its row with, and records the row before it makes copy 2,
//     so a deploy that records after the snapshot has a generation the
//     snapshot does not hold, and its copies stay whenever they are made.
//   - Proxied copies, earner and tunnel, go by the same label rule. A tunnel's
//     gate goes with the tunnel, by the tag the tunnel names.
//   - A container with no generation label, made by an older Desktop, is taken
//     only while the row still names gen, read right before it goes.
//   - The row goes only while the slug's revision is the snapshot's, with the
//     proxied copies' records of the snapshot's generations, the slug's
//     generations and the removal mark, in one transaction
//     (store.RemoveDeploymentGenerationAt). A proxied
//     copy added beside gen after the snapshot moves the revision when it
//     records, so the row and its record stay with it.
//
// The revision is read again before each step too, so a removal that a change
// of the row overtook stops there with ErrDeploymentSuperseded: a shortcut,
// not what keeps a later deploy's containers. A new row stays, with no event
// and no mark. An empty gen reads no row and deletes the row whatever it is,
// as Remove does.
//
// With an address in ref, the removal runs on one session on the engine
// Desktop resolves (runtime.OpenEngine), opened after the row read: every
// Docker request it sends, the proxied copies' gates included, rides the one
// connection the engine was checked on. The engine Desktop resolves at
// another address, another engine at ref's address, or another socket file
// there with no ID to check, fail with runtime.ErrEngineChanged before
// anything but _ping and /info is sent, and the row stays. So does a
// connection the engine closes in the middle (enginesession.ErrLost). Only a
// service on the Docker provider with its own container goes this way: a
// routed service, or one on another runtime, is refused with
// ErrNotOnEngine, and its row stays. A ref with no address goes as the
// Remove button does, on a client of whatever engine Desktop resolves.
func (m *Manager) RemoveOnEngine(ctx context.Context, slug string, ref allow.EngineRef, gen string) error {
	if ref.Addr == "" {
		return m.remove(ctx, slug, false, false, gen, nil)
	}
	return m.remove(ctx, slug, false, false, gen, &ref)
}

// ErrNotOnEngine is a removal on one engine (RemoveOnEngine) of a service
// that has no container of its own on the Docker provider: a routed service,
// or one on another runtime. The row stays.
var ErrNotOnEngine = fmt.Errorf("the service has no container of its own on a Docker engine: %w", runtime.ErrEngineChanged)

// engineRemover is what a removal sends to one engine: the Docker provider
// bound to a session's client (runtime.Bound).
type engineRemover interface {
	Remove(ctx context.Context, slug string, opts runtime.RemoveOptions) error
	copyLister
	copyIDLister
	proxiedRemover
}

// recheckRevision is whether a removal of one generation reads the revision
// again before each step; a seam for tests, which turn it off to show the
// label rule alone keeps a later deploy's containers.
var recheckRevision = true

// rowMoved reports whether slug's revision is no longer rev: the row was
// deployed again, removed, or given a proxied copy since rev was read.
func (m *Manager) rowMoved(slug string, rev int64) bool {
	if !recheckRevision {
		return false
	}
	now, err := m.store.DeploymentRevision(slug)
	return err == nil && now != rev
}

// ownedBy is what a removal of generation gen takes: a container labelled
// with one of gens, the generations the row had when the removal read it, and
// a container with no generation label while the row is still gen.
func (m *Manager) ownedBy(slug, gen string, gens map[string]bool) runtime.Owns {
	return func(labels map[string]string) bool {
		if g := labels[runtime.LabelGeneration]; g != "" {
			return gens[g]
		}
		dep, ok, err := m.store.GetDeployment(slug)
		return err == nil && ok && dep.Generation == gen
	}
}

// remove is Remove, and RemoveOnEngine when gen is set. With on, the
// removal goes on one session on the engine on names (RemoveOnEngine).
func (m *Manager) remove(ctx context.Context, slug string, deleteData, allowCritical bool, gen string, on *allow.EngineRef) error {
	defer m.lockDeploy(slug)()
	// volumesLeft are copies' own volumes Docker refused to delete: the removal
	// finishes, then reports them, so the owner knows what stayed on disk.
	var volumesLeft []error
	containerID := ""
	// With gen: what the removal owns (ownedBy), and the revision the row and
	// the proxied records go at.
	var owns runtime.Owns
	var rev int64
	var gens map[string]bool
	superseded := fmt.Errorf("%s: %w", slug, ErrDeploymentSuperseded)
	if gen != "" {
		dep, r, g, ok, err := m.store.DeploymentSnapshot(slug)
		if err != nil {
			return err
		}
		if !ok || dep.Generation != gen {
			return superseded
		}
		containerID, rev, gens = dep.ContainerID, r, g
		owns = m.ownedBy(slug, gen, gens)
	}
	var bound engineRemover
	if on != nil {
		b, done, err := m.onEngine(ctx, slug, *on)
		if err != nil {
			m.store.RecordEvent(slug, "remove_error", err.Error())
			return err
		}
		defer done()
		bound = b
	}
	if id, ok := m.Route(slug); ok {
		// No container of its own: its copy is the service. Its volumes stay, as a
		// proxied copy's do (docs/proxies.md): the plan the UI asks with reads the
		// service's own container, finds none, and so never offers to delete data.
		// The route stays recorded, so a later deploy from this machine's IP still asks.
		if err := m.removeProxied(ctx, slug, id); err != nil {
			m.store.RecordEvent(slug, "remove_error", err.Error())
			return err
		}
		m.store.RecordEvent(slug, "removed", fmt.Sprintf("routed copy through proxy %d", id))
		return m.markRemoved(slug)
	}
	opts := runtime.RemoveOptions{
		DeleteData:    deleteData,
		AllowCritical: allowCritical,
		Critical:      m.criticalTargets(slug),
		StopTimeout:   m.stopTimeout(slug),
		ContainerID:   containerID,
		// Copy 1 by name, for a row with no ID, only while the removal owns it.
		Owns: owns,
	}
	provider := m.providerForSlug(slug)
	// remover, copier and removeProxied send the removal's steps: to the
	// provider, or on a removal on one engine to the provider bound to it.
	var remover interface {
		Remove(ctx context.Context, slug string, opts runtime.RemoveOptions) error
	} = provider
	var copier copyLister
	if cp, ok := provider.(runtime.CopyProvider); ok {
		copier = cp
	}
	removeProxied := func(ctx context.Context, slug string) error { return m.removeAllProxied(ctx, slug, owns) }
	byID, _ := copier.(copyIDLister)
	if bound != nil {
		remover, copier, byID = bound, bound, bound
		removeProxied = func(ctx context.Context, slug string) error {
			return removeProxiedOf(ctx, m.store, bound, slug, owns)
		}
	}
	// A removal of generation gen takes copies 2 and up by the IDs they have
	// now, read right after the row, and only those it owns: a deploy of the
	// slug in another process, later in the removal, can put new copies under
	// the same names, and those stay.
	pinned := gen != "" && byID != nil
	var copyIDs []runtime.CopyID
	if pinned {
		ids, err := byID.CopyIDs(ctx, slug)
		if err != nil {
			m.store.RecordEvent(slug, "remove_error", err.Error())
			return err
		}
		copyIDs = ids
	}
	// A delete the critical-data check refuses must cost nothing, so it is asked
	// before the proxied copies go. A plan that cannot be read stops the delete
	// here too, approved or not: provider.Remove reads it again and would fail
	// after the copies were already gone.
	if deleteData {
		plan, err := provider.PlanRemoval(ctx, slug, opts.Critical)
		if err == nil {
			err = runtime.RefuseCriticalLoss(slug, plan, opts)
		}
		if err != nil {
			m.store.RecordEvent(slug, "remove_error", err.Error())
			return err
		}
	}
	// Proxied copies go first, earners before their tunnels, so no tunnel is left
	// running for a service the app no longer shows. Their own volumes stay, even
	// with deleteData: the plan above names the service's volumes only, and a copy
	// added again keeps its identity (docs/proxies.md).
	if gen != "" && m.rowMoved(slug, rev) {
		return superseded
	}
	if err := removeProxied(ctx, slug); err != nil {
		m.store.RecordEvent(slug, "remove_error", "proxied copies: "+err.Error())
		return err
	}
	// Copies 2..N first, then the service itself. A copy that fails to go leaves the
	// first copy and the deployment row in place, so the service stays on the
	// dashboard and Remove can be retried; the other order would leave running
	// copies with no row to show them under. A copy's only volumes are its own
	// volume_per_copy ones, which can never be critical, so the critical-data
	// refusal below can never be what stops the first copy after them.
	if copier != nil {
		copies := copyIDs
		if !pinned {
			ns, err := copier.Copies(ctx, slug)
			if err != nil {
				m.store.RecordEvent(slug, "remove_error", err.Error())
				return err
			}
			for _, n := range ns {
				copies = append(copies, runtime.CopyID{N: n})
			}
		}
		if gen != "" && m.rowMoved(slug, rev) {
			return withVolumesLeft(superseded, volumesLeft)
		}
		for _, c := range copies {
			n := c.N
			if pinned && !owns(map[string]string{runtime.LabelGeneration: c.Generation}) {
				// A later deploy's copy, or one from an older Desktop while the
				// row names another generation now.
				continue
			}
			var left *runtime.VolumesLeftError
			volumes := m.copyVolumesToDelete(slug, n, deleteData)
			var err error
			if pinned {
				err = byID.RemoveCopyByID(ctx, slug, n, c.ID, opts.StopTimeout, volumes)
			} else {
				err = copier.RemoveCopy(ctx, slug, n, opts.StopTimeout, volumes)
			}
			if errors.As(err, &left) {
				// The copy is gone and the removal goes on, but the owner asked for
				// the data to go, so the volume left on disk is reported at the end.
				m.store.RecordEvent(slug, "remove_error", fmt.Sprintf("copy %d: %v", n, err))
				volumesLeft = append(volumesLeft, err)
				continue
			}
			if err != nil {
				m.store.RecordEvent(slug, "remove_error", fmt.Sprintf("copy %d: %v", n, err))
				return withVolumesLeft(err, volumesLeft)
			}
		}
	}
	// The engine Desktop uses answered that it holds no container of the
	// service and nothing set aside: the container is gone already, for
	// example removed with the docker CLI. Remove is how the user says it is
	// gone for good, so the row goes too. Without this the row stays for
	// ever, and on Linux it keeps the Secure VM's install refused
	// (securevm_linuxdeps.go). An engine that cannot be reached is no answer:
	// that error still stops here and keeps the row.
	gone := false
	if gen != "" && m.rowMoved(slug, rev) {
		return withVolumesLeft(superseded, volumesLeft)
	}
	if err := remover.Remove(ctx, slug, opts); err != nil {
		if errors.Is(err, runtime.ErrNotOwned) {
			// A newer deploy's copy 1 holds the name: it stays, with its row.
			return withVolumesLeft(superseded, volumesLeft)
		}
		if !cerrdefs.IsNotFound(err) {
			m.store.RecordEvent(slug, "remove_error", err.Error())
			return withVolumesLeft(err, volumesLeft)
		}
		gone = true
	}
	m.setCopies(slug, nil)
	if gen == "" {
		if err := m.store.DeleteDeployment(slug); err != nil {
			return withVolumesLeft(err, volumesLeft)
		}
	} else if deleted, err := m.store.RemoveDeploymentGenerationAt(slug, gen, rev, gens); err != nil {
		m.store.RecordEvent(slug, "remove_error", err.Error())
		return withVolumesLeft(err, volumesLeft)
	} else if !deleted {
		return withVolumesLeft(superseded, volumesLeft)
	}
	detail := "container removed, stored data kept"
	switch {
	case gone:
		detail = "the container was already gone; the row is cleared, stored data kept"
	case deleteData:
		detail = "container and stored data removed"
	}
	m.store.RecordEvent(slug, "removed", detail)
	left := errors.Join(volumesLeft...)
	if gen != "" {
		// RemoveDeploymentGenerationAt wrote the mark with the delete.
		return left
	}
	if err := m.markRemoved(slug); err != nil {
		// Still name the volumes that stayed on disk.
		return errors.Join(err, left)
	}
	return left
}

// withVolumesLeft joins err with the copy volumes a removal left on disk: those
// copies are gone, so a retry can never name their volumes again.
func withVolumesLeft(err error, volumesLeft []error) error {
	return errors.Join(append([]error{err}, volumesLeft...)...)
}

// copyVolumesToDelete are the volumes removing the service takes with copy n: its
// own volume_per_copy volumes when the owner deletes the data, and none otherwise,
// so they stay as copy 1's do and a later deploy picks them up again.
func (m *Manager) copyVolumesToDelete(slug string, n int, deleteData bool) []string {
	if !deleteData {
		return nil
	}
	svc, ok := m.catalog.Get(slug)
	if !ok {
		return nil
	}
	return svc.Docker.OwnCopyVolumes(n)
}

// copyLister is the part of runtime.CopyProvider a removal uses.
type copyLister interface {
	Copies(ctx context.Context, slug string) ([]int, error)
	RemoveCopy(ctx context.Context, slug string, n, stopTimeoutSeconds int, volumes []string) error
}

// copyIDLister is the part of a copy provider a removal of one generation
// uses: copies 2 and up with their containers' IDs, each removed by its ID.
type copyIDLister interface {
	CopyIDs(ctx context.Context, slug string) ([]runtime.CopyID, error)
	RemoveCopyByID(ctx context.Context, slug string, n int, id string, stopTimeoutSeconds int, volumes []string) error
}

// onEngine opens the session of a removal on the engine ref names, and binds
// the Docker provider to it. A routed service, or one whose row names
// another runtime, is refused before anything is opened (ErrNotOnEngine).
// done closes the session.
func (m *Manager) onEngine(ctx context.Context, slug string, ref allow.EngineRef) (engineRemover, func(), error) {
	if _, ok := m.Route(slug); ok {
		return nil, nil, fmt.Errorf("%s is routed through a proxy: %w", slug, ErrNotOnEngine)
	}
	docker, ok := m.providerForSlug(slug).(*runtime.DockerProvider)
	if !ok {
		return nil, nil, fmt.Errorf("%s: %w", slug, ErrNotOnEngine)
	}
	s, err := runtime.OpenEngine(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	return docker.On(s.Client()), func() { _ = s.Close() }, nil
}

// markRemoved records the removal for the reminders: the saved credentials stay,
// and without the mark they would keep the service in use (store.MarkRemoved).
// The service is already gone, so a failure is reported, not hidden.
func (m *Manager) markRemoved(slug string) error {
	if err := m.store.MarkRemoved(slug); err != nil {
		m.store.RecordEvent(slug, "remove_mark_error", err.Error())
		name := slug
		if svc, ok := m.catalog.Get(slug); ok && svc.Name != "" {
			name = svc.Name
		}
		return wrapText(i18n.T("go.services.removeMarkFailed", "name", name, "error", err), err)
	}
	return nil
}

// ClearRemovedMark forgets a removal once the user adds slug again. What added it
// already happened, so a failure is recorded as an event and never undoes it.
func (m *Manager) ClearRemovedMark(slug string) {
	if err := m.store.ClearRemoved(slug); err != nil {
		m.store.RecordEvent(slug, "remove_mark_error", err.Error())
	}
}

func (m *Manager) Logs(ctx context.Context, slug string, lines int) (string, error) {
	if id, ok := m.Route(slug); ok {
		return m.RouteLogs(ctx, slug, id, lines)
	}
	return m.providerForSlug(slug).Logs(ctx, slug, lines)
}

// ExecRunning runs a catalog command in every running container of slug, through a
// runtime that has containers to run it in (Docker); any other runtime answers with
// an error, so nothing is read. It is noderead.Runner for the collectors.
func (m *Manager) ExecRunning(ctx context.Context, slug string, cmd []string, timeout time.Duration) ([]noderead.Output, error) {
	runner, ok := m.providerForSlug(slug).(noderead.Runner)
	if !ok {
		return nil, fmt.Errorf("this runtime cannot run a command inside %s", slug)
	}
	return runner.ExecRunning(ctx, slug, cmd, timeout)
}

// lastRunReader is a provider that can read one run's log on its own (the Docker one).
type lastRunReader interface {
	LastRunLogs(ctx context.Context, slug string, lines int) (string, error)
}

// LastRunLogs returns the log of the service's last finished run only (see
// runtime.DockerProvider.LastRunLogs); any other runtime answers with an error, so
// no refusal is judged from a log that may mix runs.
func (m *Manager) LastRunLogs(ctx context.Context, slug string, lines int) (string, error) {
	provider, ok := m.providerForSlug(slug).(lastRunReader)
	if !ok {
		return "", fmt.Errorf("this runtime cannot read one run's log")
	}
	return provider.LastRunLogs(ctx, slug, lines)
}

// logsMatcher is a provider that can filter a window of logs (the Docker one).
type logsMatcher interface {
	LogsMatching(ctx context.Context, slug string, since time.Duration, match *regexp.Regexp, lines int) (string, error)
}

// LogsMatching returns the matching log lines of the last `since`, from a runtime
// that can read a window; any other runtime answers with an error, so nothing is judged.
func (m *Manager) LogsMatching(ctx context.Context, slug string, since time.Duration, match *regexp.Regexp, lines int) (string, error) {
	provider, ok := m.providerForSlug(slug).(logsMatcher)
	if !ok {
		return "", fmt.Errorf("this runtime cannot read a window of logs")
	}
	return provider.LogsMatching(ctx, slug, since, match, lines)
}

// SignalVars is what a health signal's ${VAR} placeholders are filled from: the
// catalog defaults, overlaid by the values saved for this service.
func (m *Manager) SignalVars(slug string) map[string]string {
	vars := map[string]string{}
	if svc, ok := m.catalog.Get(slug); ok {
		for _, item := range svc.Docker.Env {
			vars[item.Key] = item.Default
		}
	}
	if saved, err := m.store.GetCredentials(slug); err == nil {
		for k, v := range saved {
			if v != "" {
				vars[k] = v
			}
		}
	}
	return vars
}

// providerListing pairs a runtime kind with the units its provider reported, so a
// caller (Refresh) can record each unit under the runtime that actually owns it.
type providerListing struct {
	kind  string
	infos []runtime.ContainerInfo
}

// collectListings lists every registered provider in sorted kind order. A provider
// that fails to list is non-fatal: its error is collected and returned, but the
// other providers' units are still gathered, so one backend being down (e.g. Docker
// offline) cannot blank a healthy one. listed reports whether at least one provider
// listed successfully, letting callers surface an error only when ALL providers
// failed — which, with a single provider registered, reproduces the previous
// single-runtime behavior exactly (Docker's list on success, Docker's error on
// failure). Sorted iteration keeps the union order deterministic.
func (m *Manager) collectListings(ctx context.Context) (listings []providerListing, listed bool, err error) {
	kinds := make([]string, 0, len(m.providers))
	for kind := range m.providers {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)

	var errs []error
	for _, kind := range kinds {
		infos, listErr := m.providers[kind].List(ctx)
		if listErr != nil {
			errs = append(errs, fmt.Errorf("%s: %w", kind, listErr))
			continue
		}
		listed = true
		listings = append(listings, providerListing{kind: kind, infos: infos})
	}
	if len(errs) > 0 {
		err = errors.Join(errs...)
	}
	return listings, listed, err
}

// List returns every managed unit across all registered providers as a single flat
// slice — the monitoring/health view used by the app's health sampler. An error is
// returned only when no provider listed successfully; a partial failure yields the
// healthy providers' units (the failing provider's error is non-fatal). With just
// Docker registered this returns Docker's list unchanged, or Docker's error.
func (m *Manager) List(ctx context.Context) ([]runtime.ContainerInfo, error) {
	listings, listed, err := m.collectListings(ctx)
	if !listed && err != nil {
		return nil, err
	}
	var union []runtime.ContainerInfo
	for _, listing := range listings {
		union = append(union, listing.infos...)
	}
	return union, nil
}

// Refresh writes each row from what the providers list, and drops the rows
// of services they list nothing of. It holds no deploy lock, and another
// Desktop process may deploy or remove meanwhile, so it reads every slug's
// revision before it lists, and writes or drops a row only while its slug's
// revision is still that one (store.UpsertDeploymentAt,
// store.DeleteDeploymentAt). A deploy, a removal, a sweep's removal or a
// removal mark after the listing moves the revision, so the listing, older
// than the change, never overwrites it, never drops a row the deploy made and
// never brings back a row the removal took. The next refresh lists after the
// change and writes what it finds, another container too.
func (m *Manager) Refresh(ctx context.Context) ([]store.Deployment, error) {
	revisions, err := m.store.DeploymentRevisions()
	if err != nil {
		return nil, err
	}
	listings, listed, err := m.collectListings(ctx)
	if !listed && err != nil {
		return nil, err
	}

	total := 0
	active := make(map[string]bool)
	copies := make(map[string][]runtime.ContainerInfo)
	for _, listing := range listings {
		for _, info := range listing.infos {
			total++
			// Copies 2..N share their service's slug; the row is the first copy's.
			if info.Instance > 1 {
				copies[info.Slug] = append(copies[info.Slug], info)
				continue
			}
			dep := store.Deployment{
				Slug:        info.Slug,
				ContainerID: info.ContainerID,
				Name:        info.Name,
				Image:       info.Image,
				Status:      info.Status,
				Runtime:     listing.kind,
				CPUPercent:  info.CPUPercent,
				MemoryMB:    info.MemoryMB,
			}
			if dep.Slug != "" {
				active[dep.Slug] = true
				_, _ = m.store.UpsertDeploymentAt(dep, revisions[dep.Slug])
			}
		}
	}
	// Only reconcile away stale records when at least one provider actually
	// returned containers. An empty (but error-free) result usually means a
	// different runtime/context is active, not that every managed container
	// vanished — deleting on that would wipe the dashboard and reset CreatedAt.
	for slug := range copies {
		sort.Slice(copies[slug], func(i, j int) bool { return copies[slug][i].Instance < copies[slug][j].Instance })
	}
	m.mu.Lock()
	m.copies = copies
	m.mu.Unlock()
	if total > 0 {
		for _, dep := range m.store.ListDeployments() {
			if !active[dep.Slug] {
				if deleted, err := m.store.DeleteDeploymentAt(dep.Slug, revisions[dep.Slug]); err == nil && deleted {
					m.store.RecordEvent(dep.Slug, "missing_from_runtime", "removed stale deployment record")
				}
			}
		}
	}
	return m.store.ListDeployments(), nil
}

// deploySource returns the human-facing source recorded in the pull_start event: the
// pinned native binary URL when deploying natively, otherwise the Docker image that is
// really about to be pulled.
//
// "Really" is the point. A catalog entry can name a different image per architecture —
// traffmonetizer publishes its ARM builds as separate tags — so on an ARM machine the
// pull is for cli_v2:arm64v8 while docker.image still reads cli_v2@sha256:... Recording
// the entry's default made the history say a deploy pulled something it never pulled,
// which is exactly the line somebody reads when an image turns out to be the problem.
// Only the provider can resolve it, because the architecture that decides is the
// DAEMON's, not this process's.
func deploySource(ctx context.Context, provider runtime.Provider, svc catalog.Service, runtimeKind string) string {
	if runtimeKind == nativeRuntimeKind {
		if bin, ok := svc.NativeBinaryFor(goruntime.GOOS, goruntime.GOARCH); ok {
			return bin.URL
		}
		return svc.Docker.Image
	}
	if resolver, ok := provider.(runtime.ImageResolver); ok {
		if image := resolver.ResolveImage(ctx, svc); image != "" {
			return image
		}
	}
	return svc.Docker.Image
}

// validateRequired checks that every required credential is supplied, across both the
// Docker and native env declarations, so a native-only service's required fields are
// enforced too. A required key missing from either declaration (with no default) fails.
func validateRequired(svc catalog.Service, credentials map[string]string) error {
	for _, list := range [][]catalog.EnvVar{svc.Docker.Env, svc.Native.Env} {
		for _, item := range list {
			// A wallet seed is never a credential here: the deploy's wallet choice
			// makes, takes or keeps it in its file (wallet.go).
			if item.SeedFile != nil {
				continue
			}
			label := item.Label
			if label == "" {
				label = item.Key
			}
			value := credentials[item.Key]
			if item.Required && strings.TrimSpace(value) == "" && strings.TrimSpace(item.Default) == "" {
				return errors.New(i18n.T("go.services.missingField", "field", label))
			}
			// A value the catalog constrains must match all of the pattern (and a port
			// range must be well ordered) before it is deployed or saved. Only what the
			// user supplied is checked; an empty value falls back to the default, which
			// the catalog itself vouches for.
			if !item.AcceptsValue(value) {
				return errors.New(i18n.T("go.services.invalidField", "field", label))
			}
		}
	}
	return nil
}

// checkPublished refuses what ui_port and udp_port_range would publish from the env
// when it cannot be published (a range the pattern lets through but wider than the
// cap), before the deploy rather than in the runtime. Only a Docker deploy publishes
// anything, so the caller asks it only for one: the native node ignores the range.
func checkPublished(svc catalog.Service, credentials map[string]string) error {
	env := map[string]string{}
	for _, item := range svc.Docker.Env {
		env[item.Key] = item.Default
		if value := credentials[item.Key]; value != "" {
			env[item.Key] = value
		}
	}
	if err := svc.Docker.CheckPublishedValues(env); err != nil {
		return unpublishableError{err}
	}
	return nil
}

// unpublishableError is a value ui_port or udp_port_range cannot publish.
type unpublishableError struct{ err error }

func (e unpublishableError) Error() string { return "invalid value for field: " + e.err.Error() }
func (e unpublishableError) Unwrap() error { return e.err }

// refusedDeploy adds to a value that cannot be published that the deploy stopped
// before anything was touched. A node created under a wider cap (Mysterium's UDP
// range was capped at 1,000 ports, now 300) keeps running with its range, and its
// redeploy is refused until the range is narrowed (web app/main.py
// _fence_gated_spec). Any other error, nil included, is returned as is.
func refusedDeploy(svc catalog.Service, err error) error {
	var unpublishable unpublishableError
	if errors.As(err, &unpublishable) {
		return wrapText(i18n.T("go.services.nothingDeployed", "error", err, "name", svc.Name), err)
	}
	return err
}

// isPortRange reports whether value is "start:end" with 1 <= start <= end <= 65535.
func isPortRange(value string) bool { return catalog.IsPortRange(value) }

// ValidateCredentials reports whether the given credentials would let the service
// deploy — mirroring Deploy's pre-checks (known, deployable, required fields present) —
// so a caller can validate BEFORE persisting anything.
func (m *Manager) ValidateCredentials(slug string, credentials map[string]string) error {
	svc, ok := m.catalog.Get(slug)
	if !ok {
		return errors.New(i18n.T("go.services.unknownService", "slug", slug))
	}
	if svc.ManualOnly {
		return errors.New(i18n.T("go.services.manual", "name", svc.Name))
	}
	if err := refuseRetired(svc); err != nil {
		return err
	}
	if err := validateRequired(svc, credentials); err != nil {
		return err
	}
	if m.kindForService(svc) == nativeRuntimeKind {
		return nil
	}
	return checkPublished(svc, credentials)
}

// ValidateDeploy is ValidateCredentials for a deploy: a value that cannot be
// published also says that nothing was deployed and the running service was not
// touched, which a caller that only saves the credentials must not claim.
func (m *Manager) ValidateDeploy(slug string, credentials map[string]string) error {
	err := m.ValidateCredentials(slug, credentials)
	if svc, ok := m.catalog.Get(slug); ok {
		return refusedDeploy(svc, err)
	}
	return err
}

// RequiredCredentialsMet reports whether every required field for the service is present
// in the given credentials. Unlike ValidateCredentials it does not reject a manually
// tracked service, so the settings "Configured" badge can reflect whether the stored
// blob actually satisfies the current schema — not merely that it is non-empty, which an
// orphaned pre-migration blob (wrong keys) would also be.
func (m *Manager) RequiredCredentialsMet(slug string, credentials map[string]string) bool {
	svc, ok := m.catalog.Get(slug)
	if !ok {
		return false
	}
	return validateRequired(svc, credentials) == nil
}

// textError is a translated message that still unwraps to the error it explains,
// so errors.Is keeps matching the cause.
type textError struct {
	text  string
	cause error
}

func (e *textError) Error() string { return e.text }
func (e *textError) Unwrap() error { return e.cause }

func wrapText(text string, cause error) error { return &textError{text: text, cause: cause} }

// ImageChecker is a runtime that can say whether a service's tag has a newer build
// (runtime.DockerProvider).
type ImageChecker interface {
	CheckImage(ctx context.Context, slug string, svc catalog.Service) (runtime.ImageCheck, error)
}

// CheckImage pulls the tag slug's image follows and compares it with what runs.
// ok is false when slug runs on a runtime with images to follow: the native one.
func (m *Manager) CheckImage(ctx context.Context, slug string) (check runtime.ImageCheck, ok bool, err error) {
	svc, found := m.catalog.Get(slug)
	if !found {
		return runtime.ImageCheck{}, false, errors.New(i18n.T("go.services.unknownService", "slug", slug))
	}
	if svc.Custom {
		revealed, release, err := m.holdCustom(slug)
		if err != nil {
			return runtime.ImageCheck{}, false, err
		}
		defer release()
		svc = revealed
	}
	// A service that runs an image the user chose is left out by the caller.
	provider, runtimeKind := m.resolveProvider(m.kindForService(svc))
	checker, can := provider.(ImageChecker)
	if !can || runtimeKind == nativeRuntimeKind {
		return runtime.ImageCheck{}, false, nil
	}
	check, err = checker.CheckImage(ctx, slug, svc)
	return check, err == nil, err
}
