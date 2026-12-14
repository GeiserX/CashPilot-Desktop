package runtime

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/shirou/gopsutil/v4/process"
)

// NativeRuntimeKind is the runtime-kind key the NativeProcessProvider registers
// under in the services manager. A service that declares a native binary for the
// host is routed onto this runtime; image-only services stay on Docker.
const NativeRuntimeKind = "native"

const (
	// nativeLogCap bounds ONE generation of a service's native log file. The writer
	// keeps at most the current generation plus one rotated ".1" generation, so a
	// runaway process can use at most ~2*nativeLogCap on disk. This mirrors the
	// Docker path's maxLogBytes/maxPullLogLine hardening (bound what a service can
	// force us to store) at 1 MiB per generation.
	nativeLogCap = 1 << 20

	// maxDownloadBytes caps a single native-binary artifact download so a hostile or
	// misconfigured URL cannot exhaust memory/disk. Real headless earners are tens of
	// MB; 512 MiB is generous while still bounded.
	maxDownloadBytes = 512 << 20

	// maxExtractedBytes bounds the total bytes written while extracting one archive,
	// guarding against a decompression bomb inflating far past the (already-bounded)
	// compressed download.
	maxExtractedBytes = 1 << 30

	// defaultNativeStopTimeout is how long Stop waits after a graceful SIGTERM before
	// escalating to SIGKILL.
	defaultNativeStopTimeout = 15 * time.Second

	// defaultNativeCPUStatInterval is the window over which a native process's CPU% is
	// sampled (gopsutil Percent takes two samples this far apart → current load, not the
	// lifetime average CPUPercent gives). Shorter than the Docker path's 1s because List
	// samples processes sequentially, so this bounds the latency it adds per earner.
	defaultNativeCPUStatInterval = 200 * time.Millisecond
)

// errStopRequested is returned by startOnce when a Stop raced the (re)launch, so the
// supervisor exits instead of resurrecting a process the caller just asked to stop.
var errStopRequested = errors.New("native process stop requested")

// NativeProcessProvider runs catalog services as supervised native child processes,
// with no container runtime. It downloads each service's SHA-256-pinned binary over
// HTTPS, verifies it (fail-closed on mismatch or a missing/invalid checksum),
// extracts it under <appDir>/native/<slug>/, and launches it with an argv built from
// the service's native.command via the same shell-safe tokenizeCommand/substitute
// path Docker uses. stdout+stderr are captured to a bounded rotating log; a
// supervisor goroutine restarts a crashed process with bounded backoff (the native
// equivalent of Docker's restart policy). A JSON registry at
// <appDir>/native/state.json records each managed process (pid, binary, args, source
// url/sha, startedAt, desired state) so List/Start/Stop/Remove survive an app restart.
//
// It implements runtime.Provider. ContainerInfo fields are repurposed for a process:
// ContainerID is the pid, Image is the source binary URL, Status is running/stopped,
// and CPU/memory come from gopsutil best-effort.
type NativeProcessProvider struct {
	baseDir   string
	statePath string

	// slugs is the Locker the supervisor's respawn takes (SetSlugLocks).
	slugs slugLocks

	// httpClient downloads binaries; overridable in tests. The HTTPS scheme is
	// enforced before any request regardless of the client.
	httpClient *http.Client

	// goos/goarch select the per-OS/arch binary; default to the build's
	// runtime.GOOS/GOARCH, overridable so tests can exercise selection deterministically.
	goos   string
	goarch string

	// Supervisor tuning. backoffMin/backoffMax bound the crash-restart backoff;
	// maxRestarts caps respawns (0 = unlimited, the production default) so tests can
	// assert bounded behavior. stopTimeout is the graceful-shutdown grace period.
	backoffMin  time.Duration
	backoffMax  time.Duration
	maxRestarts int
	stopTimeout time.Duration

	// statFn samples a pid's CPU%/memory and liveness; defaults to gopsutilStats, a seam
	// for tests. logCap bounds each log generation.
	statFn func(pid int) (cpuPercent, memoryMB float64, alive bool)

	// cpuStatInterval is the two-sample window gopsutilStats uses for CPU%. A field (not a
	// const) so tests can shrink it — List samples sequentially, so a real window would
	// otherwise slow the suite. Defaults to defaultNativeCPUStatInterval.
	cpuStatInterval time.Duration

	// identityFn samples a live pid's identity — its executable path and creation time
	// (ms since epoch) — so a pid persisted in state.json can be confirmed as still
	// OUR process rather than an unrelated same-UID process the OS reassigned the pid
	// to after ours exited. Defaults to gopsutil; a seam for tests.
	identityFn func(pid int) (exePath string, createTimeMs int64, ok bool)

	// onEvent, when set, records a supervisor lifecycle event (slug, event, detail). It is
	// wired to store.RecordEvent so a native earner's AUTONOMOUS crash ("process_error") and
	// respawn ("restarted") feed the same HealthScores the Docker path does — otherwise a
	// crash-looping native earner would silently show 0 restarts / 0 crashes. nil = no-op.
	// Set once via SetEventRecorder before the first Deploy; read only from supervise goroutines.
	onEvent func(slug, event, detail string)

	logCap int64

	// ensureFirewall and removeFirewall keep a binary's firewall_block rule, and
	// firewallReady reads it; they default to ensureFirewallBlockWith,
	// removeFirewallBlock and firewallReady and are seams for tests, which must never
	// run PowerShell or raise an admin prompt. ensureFirewall may raise the prompt
	// only when mayElevate is set by the approved deploy.
	ensureFirewall func(slug, program string, nets []string, mayElevate bool) error
	removeFirewall func(slug, program string, mayElevate bool) error
	firewallExists func(slug, program string) (bool, error)
	firewallReady  func(slug, program string, nets []string) (ready, found bool, err error)

	// maxDownload bounds a single artifact download and maxExtract bounds one archive's
	// total extracted bytes. They default to maxDownloadBytes/maxExtractedBytes and are
	// fields (not consts) so tests can exercise the caps without multi-hundred-MB
	// fixtures.
	maxDownload int64
	maxExtract  int64

	// terminate asks a process to exit on its own. It defaults to sendSIGTERM and is a
	// seam for tests. An error means the request was not delivered, so a stop kills the
	// process at once instead of waiting out a grace period no signal started.
	terminate func(*os.Process) error

	mu    sync.Mutex // guards procs
	procs map[string]*managedProcess

	regMu sync.Mutex // guards the on-disk registry (state.json)
}

// NewNativeProcessProvider builds a provider rooted at <appDir>/native with
// production defaults.
func NewNativeProcessProvider(appDir string) *NativeProcessProvider {
	base := filepath.Join(appDir, "native")
	p := &NativeProcessProvider{
		baseDir:         base,
		statePath:       filepath.Join(base, "state.json"),
		httpClient:      &http.Client{Timeout: 10 * time.Minute, CheckRedirect: httpsOnlyRedirect},
		goos:            goruntime.GOOS,
		goarch:          goruntime.GOARCH,
		backoffMin:      1 * time.Second,
		backoffMax:      1 * time.Minute,
		maxRestarts:     0,
		stopTimeout:     defaultNativeStopTimeout,
		cpuStatInterval: defaultNativeCPUStatInterval,
		identityFn:      gopsutilIdentity,
		logCap:          nativeLogCap,
		maxDownload:     maxDownloadBytes,
		maxExtract:      maxExtractedBytes,
		procs:           make(map[string]*managedProcess),
		ensureFirewall:  ensureFirewallBlockWith,
		removeFirewall:  removeFirewallBlock,
		firewallExists:  firewallBlockExists,
		firewallReady:   firewallReady,
		terminate:       sendSIGTERM,
	}
	// statFn is a bound method so it can read p.cpuStatInterval; still a field so tests can
	// swap in a stub sampler.
	p.statFn = p.gopsutilStats
	return p
}

// SetEventRecorder wires a lifecycle-event sink (typically store.RecordEvent) so the
// supervisor's autonomous crashes and respawns are recorded into the same event stream
// HealthScores aggregates. Call once at wiring time, before the first Deploy — it is read
// (without locking) only from supervise goroutines, which are created later by Deploy.
func (p *NativeProcessProvider) SetEventRecorder(fn func(slug, event, detail string)) {
	p.onEvent = fn
}

// emit records a supervisor lifecycle event if a recorder is wired (no-op otherwise).
func (p *NativeProcessProvider) emit(slug, event, detail string) {
	if p.onEvent != nil {
		p.onEvent(slug, event, detail)
	}
}

// exitDetail describes how a supervised process exited, for the event detail. A non-nil
// wait error carries the exit status (or signal); nil means a clean exit(0) — unusual for
// an earner, which is meant to run indefinitely, so it is still treated as a crash.
func exitDetail(waitErr error) string {
	if waitErr == nil {
		return "exited cleanly (status 0)"
	}
	var ee *exec.ExitError
	if errors.As(waitErr, &ee) {
		return "exited: " + ee.String()
	}
	return "exited: " + waitErr.Error()
}

// managedProcess is a native child process the provider owns and supervises within
// the current app session.
type managedProcess struct {
	slug    string
	binPath string
	args    []string
	env     []string // service env only (host env is appended at exec time)
	res     catalog.ResourceLimits
	log     *rotatingLogWriter

	mu       sync.Mutex // guards cmd/stopping/recorded
	cmd      *exec.Cmd
	stopping bool
	// recorded is the process this supervisor's registry entry names: the
	// one it last wrote, or, when its first write failed, the one the entry
	// still named. An entry that names another is a process another change
	// started, which this supervisor must not replace.
	recorded procIdentity

	stopOnce sync.Once
	stopCh   chan struct{} // closed on deliberate stop (wakes the backoff sleep)
	doneCh   chan struct{} // closed when the supervisor goroutine exits
}

// procIdentity is a process as the registry names it: its pid and its
// creation time. A pid alone is reused, on Windows often.
type procIdentity struct {
	pid     int
	created int64
}

func identityOf(e *nativeRegistryEntry) procIdentity {
	if e == nil {
		return procIdentity{}
	}
	return procIdentity{pid: e.PID, created: e.CreateTime}
}

func (mp *managedProcess) recordedIdentity() procIdentity {
	mp.mu.Lock()
	defer mp.mu.Unlock()
	return mp.recorded
}

func (mp *managedProcess) setRecorded(id procIdentity) {
	mp.mu.Lock()
	mp.recorded = id
	mp.mu.Unlock()
}

func (mp *managedProcess) requestStop() { mp.stopOnce.Do(func() { close(mp.stopCh) }) }

func (mp *managedProcess) isStopping() bool {
	select {
	case <-mp.stopCh:
		return true
	default:
		return false
	}
}

func (mp *managedProcess) getCmd() *exec.Cmd {
	mp.mu.Lock()
	defer mp.mu.Unlock()
	return mp.cmd
}

func (mp *managedProcess) setCmd(c *exec.Cmd) {
	mp.mu.Lock()
	mp.cmd = c
	mp.mu.Unlock()
}

// beginStop atomically marks the process as stopping and returns the currently
// running cmd (if any). Because it and startOnce share mp.mu, a Stop can never miss a
// process the supervisor is in the middle of launching: either beginStop wins (and
// startOnce then returns errStopRequested) or startOnce wins (and beginStop returns
// the freshly-started cmd to signal). This closes the respawn race.
func (mp *managedProcess) beginStop() *exec.Cmd {
	mp.mu.Lock()
	defer mp.mu.Unlock()
	mp.stopping = true
	return mp.cmd
}

// Status reports the native runtime as always available: unlike Docker it has no
// external dependency (no daemon/socket), so it can always run a native process.
func (p *NativeProcessProvider) Status(ctx context.Context) Status {
	return Status{
		Available: true,
		Kind:      NativeRuntimeKind,
		Message:   i18n.T("go.runtime.native.ready"),
		Tools:     map[string]string{},
	}
}

// Deploy downloads+verifies+extracts the service's native binary for this host and
// launches it as a supervised process. It mirrors DockerProvider.Deploy's shape
// (progress callbacks, redeploy replaces a prior instance) but targets a native
// process instead of a container.
func (p *NativeProcessProvider) Deploy(ctx context.Context, h slughold.HeldSlug, spec DeploySpec, progress func(string)) (ContainerInfo, error) {
	if err := slughold.Verify(h, spec.Slug); err != nil {
		return ContainerInfo{}, err
	}
	svc := spec.Service
	bin, ok := svc.NativeBinaryFor(p.goos, p.goarch)
	if !ok {
		return ContainerInfo{}, errors.New(i18n.T("go.runtime.native.noBinary", "name", svc.Name, "os", p.goos, "arch", p.goarch))
	}
	if spec.ExpectedContainer != nil {
		// See DeployTarget: a running program cannot be named, so a checked deploy
		// only creates one.
		has, err := p.hasProgram(spec.Slug)
		if err != nil {
			return ContainerInfo{}, err
		}
		if has {
			return ContainerInfo{}, fmt.Errorf("%s: %w", i18n.T("go.runtime.native.noContainer", "name", svc.Name), ErrNoDeployTarget)
		}
		if *spec.ExpectedContainer != NoContainer {
			return ContainerInfo{}, &DeployTargetChanged{Actual: NoContainer}
		}
	}

	slugDir := filepath.Join(p.baseDir, spec.Slug)
	binPath, err := p.ensureBinary(ctx, slugDir, bin, progress)
	if err != nil {
		return ContainerInfo{}, err
	}

	env := buildNativeEnv(svc, spec.Env)
	// The binary's own args go first, so a global flag only this OS needs still comes
	// before the subcommand in the shared command.
	args := append(buildCommandArgs(bin.Args, env), buildCommandArgs(svc.Native.Command, env)...)

	// Check the approval before stopping a running instance.
	reg, err := p.readRegistry()
	if err != nil {
		return ContainerInfo{}, err
	}
	prev := reg.Entries[spec.Slug]
	oldProgram := obsoleteFirewallProgram(prev, binPath, bin.FirewallBlock)
	step, err := p.firewallAdminStep(spec.Slug, binPath, bin.FirewallBlock, oldProgram)
	if err != nil {
		return ContainerInfo{}, err
	}
	mayElevate := step.approvedBy(spec.AdminApproval)
	if step.Needed && !mayElevate {
		return ContainerInfo{}, &AdminApprovalNeeded{Slug: spec.Slug, Name: svc.Name}
	}

	if err := p.stopInternal(spec.Slug, false, p.graceFor(StopTimeoutSeconds(spec.Service))); err != nil {
		return ContainerInfo{}, err
	}
	// A rule the previous deploy made and this one no longer wants is deleted now:
	// once the entry is overwritten, nothing would know it exists.
	if oldProgram != "" {
		if err := p.removeFirewall(spec.Slug, oldProgram, mayElevate && step.RemoveRuleName != ""); err != nil {
			return ContainerInfo{}, NameAdminApproval(err, svc.Name)
		}
	}

	if progress != nil {
		progress(i18n.T("go.runtime.native.starting"))
	}
	mp, err := p.launchProcess(spec.Slug, binPath, args, envSlice(env), svc.Docker.Resources, mayElevate && step.RuleName != "", registryDesc{URL: bin.URL, SHA256: bin.SHA256, Archive: bin.Archive, FirewallBlock: bin.FirewallBlock})
	if err != nil {
		return ContainerInfo{}, NameAdminApproval(err, svc.Name)
	}

	pid := 0
	if cmd := mp.getCmd(); cmd != nil && cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	return ContainerInfo{
		Slug:        spec.Slug,
		ContainerID: strconv.Itoa(pid),
		Name:        containerName(spec.Slug),
		Image:       bin.URL,
		Status:      "running",
	}, nil
}

// Start (re)launches a previously-deployed service from the registry. It is a no-op
// if the service is already running (as our child or as a live orphan pid).
func (p *NativeProcessProvider) Start(ctx context.Context, h slughold.HeldSlug, slug string) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	p.mu.Lock()
	mp := p.procs[slug]
	p.mu.Unlock()
	if mp != nil && p.procAlive(mp) {
		return nil
	}

	reg, err := p.readRegistry()
	if err != nil {
		return err
	}
	e, ok := reg.Entries[slug]
	if !ok {
		return errors.New(i18n.T("go.runtime.native.notDeployed", "slug", strconv.Quote(slug)))
	}
	if e.BinPath == "" || !fileExists(e.BinPath) {
		return errors.New(i18n.T("go.runtime.native.binaryMissing", "slug", strconv.Quote(slug)))
	}
	// Already running as a live orphan we still recognise (identity match) -> no-op. A
	// recycled pid fails the identity check and falls through to a fresh launch.
	if p.entryIsOurs(e) {
		return nil
	}
	_, err = p.launchProcess(slug, e.BinPath, e.Args, e.Env, catalog.ResourceLimits{}, false, registryDesc{URL: e.URL, SHA256: e.SHA256, Archive: e.Archive, FirewallBlock: e.FirewallBlock})
	return err
}

// Stop stops the service: a managed child is signalled gracefully then killed after
// the grace period; an orphan pid recorded by a previous session is signalled by pid.
// It marks the registry entry as desired=stopped so List reports it stopped.
func (p *NativeProcessProvider) Stop(ctx context.Context, h slughold.HeldSlug, slug string, stopTimeoutSeconds int) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	if p.stopManaged(slug, p.graceFor(stopTimeoutSeconds)) {
		return p.mutateRegistry(func(reg *nativeRegistry) { markStopped(reg, slug) })
	}
	reg, err := p.readRegistry()
	if err != nil {
		return err
	}
	e, ok := reg.Entries[slug]
	if !ok {
		return errors.New(i18n.T("go.runtime.native.notRunning", "slug", strconv.Quote(slug)))
	}
	// Only signal a recorded pid when the live process still matches the identity we
	// persisted for it. If it doesn't (a recycled pid) we skip the signal — never
	// touching an unrelated same-UID process — and just mark the stale entry stopped.
	if e.PID > 0 && p.entryIsOurs(e) {
		p.signalPID(e.PID, false)
	}
	return p.mutateRegistry(func(reg *nativeRegistry) { markStopped(reg, slug) })
}

// Restart stops then starts the service.
func (p *NativeProcessProvider) Restart(ctx context.Context, h slughold.HeldSlug, slug string, stopTimeoutSeconds int) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	if err := p.Stop(ctx, h, slug, stopTimeoutSeconds); err != nil {
		return err
	}
	return p.Start(ctx, h, slug)
}

// PlanRemoval reports what removing a native service would delete. A native service
// keeps only its downloaded binary and its logs in the per-slug directory, both of
// which are re-created on the next deploy, so there is nothing here that a user could
// lose: the plan is empty and Remove has nothing to ask about.
func (p *NativeProcessProvider) PlanRemoval(ctx context.Context, slug string, critical map[string]string) (RemovalPlan, error) {
	return RemovalPlan{Slug: slug, Name: slug, CatalogKnown: critical != nil}, nil
}

// Remove stops the service, deletes its per-slug directory (binary + logs), and drops
// its registry entry — the native analogue of removing a container. Only
// opts.StopTimeout is read: the directory holds nothing but the binary and the logs,
// which the next deploy re-creates, so there is no stored data to decide about.
func (p *NativeProcessProvider) Remove(ctx context.Context, h slughold.HeldSlug, slug string, opts RemoveOptions) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	reg, err := p.readRegistry()
	if err != nil {
		return err
	}
	e := reg.Entries[slug]
	if err := p.stopInternal(slug, true, p.graceFor(opts.StopTimeout)); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(p.baseDir, slug)); err != nil {
		return err
	}
	// A firewall rule that could not be deleted keeps the registry entry, so the
	// next Remove tries again instead of forgetting the rule exists.
	if e != nil && len(e.FirewallBlock) > 0 {
		if err := p.removeFirewall(slug, e.BinPath, true); err != nil {
			return err
		}
	}
	return p.mutateRegistry(func(reg *nativeRegistry) { delete(reg.Entries, slug) })
}

// Logs returns the tail of the service's captured stdout+stderr, reading the rotated
// previous generation then the current one, bounded so a huge log cannot be loaded in
// full. An absent log yields an empty string (not an error).
func (p *NativeProcessProvider) Logs(ctx context.Context, slug string, lines int) (string, error) {
	return readLogTail(filepath.Join(p.baseDir, slug, "log"), lines)
}

// listStatSemaphoreCap bounds how many statFn samples List runs concurrently. Each
// sample blocks for cpuStatInterval (default 200ms), so an unbounded per-entry
// goroutine fan-out is fine at earner-catalog scale, but this cap keeps a very large
// deployment from spawning hundreds of simultaneous gopsutil/proc samples at once.
const listStatSemaphoreCap = 8

// List reports every registry entry as a ContainerInfo, checking each recorded pid's
// liveness (and best-effort CPU/memory) via gopsutil. A process that isn't reachable
// reports zeros and status "stopped"; it never panics on a dead/reused pid.
//
// Alive entries are sampled CONCURRENTLY (mirroring DockerProvider.statsForContainers):
// each goroutine owns its own out[i] slot, so no locking/shared map is needed, and a
// buffered semaphore bounds how many statFn calls run at once. A serial loop would
// make this O(N * cpuStatInterval); with the fan-out the added latency stays ~one
// interval regardless of N. Stopped entries are written synchronously (no sampling
// needed), and the result stays sorted by slug just like the previous serial loop.
func (p *NativeProcessProvider) List(ctx context.Context) ([]ContainerInfo, error) {
	reg, err := p.readRegistry()
	if err != nil {
		return nil, err
	}
	slugs := make([]string, 0, len(reg.Entries))
	for slug := range reg.Entries {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)

	out := make([]ContainerInfo, len(slugs))
	sem := make(chan struct{}, listStatSemaphoreCap)
	var wg sync.WaitGroup
	for i, slug := range slugs {
		e := reg.Entries[slug]
		// A recorded pid counts as running only when the live process still matches the
		// identity we persisted for it — a recycled pid (reassigned to an unrelated
		// process after ours exited) is reported stopped, never as our service.
		alive := p.entryIsOurs(e)
		status := "stopped"
		if alive {
			status = "running"
		}
		info := ContainerInfo{
			Slug:        e.Slug,
			ContainerID: strconv.Itoa(e.PID),
			Name:        containerName(e.Slug),
			Image:       e.URL,
			Status:      status,
		}
		if !alive {
			out[i] = info
			continue
		}
		wg.Add(1)
		go func(i, pid int, info ContainerInfo) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			cpu, mem, ok := p.statFn(pid)
			info.CPUPercent = cpu
			info.MemoryMB = mem
			// A native program has no network counters of its own, so its
			// NetRxBytes/NetTxBytes stay nil: its traffic is unknown.
			info.CPUKnown, info.MemoryKnown = ok, ok
			out[i] = info
		}(i, e.PID, info)
	}
	wg.Wait()
	return out, nil
}

// registryDesc carries the source-artifact identity persisted with a launched
// process so List can report it and Start can relaunch it.
type registryDesc struct {
	URL           string
	SHA256        string
	Archive       string
	FirewallBlock []string
}

// launchProcess starts one process, registers it in the procs map and the on-disk
// registry, and spins up its supervisor. The first start is synchronous so Deploy/Start
// fail fast if the binary cannot exec; the supervisor thereafter owns Wait + respawn.
func (p *NativeProcessProvider) launchProcess(slug, binPath string, args, svcEnv []string, res catalog.ResourceLimits, mayElevate bool, desc registryDesc) (*managedProcess, error) {
	// Fail closed: a binary that declares firewall_block never runs without its rule.
	// The supervisor's respawns skip this, since the rule outlives the process. The
	// admin prompt shows only after the person approved it in the app.
	if len(desc.FirewallBlock) > 0 {
		if err := p.ensureFirewall(slug, binPath, desc.FirewallBlock, mayElevate); err != nil {
			return nil, err
		}
	}
	mp := &managedProcess{
		slug:    slug,
		binPath: binPath,
		args:    args,
		env:     svcEnv,
		res:     res,
		log:     newRotatingLogWriter(filepath.Join(p.baseDir, slug, "log"), p.logCap),
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
	}
	if err := p.startOnce(mp); err != nil {
		_ = mp.log.Close()
		return nil, err
	}
	p.mu.Lock()
	p.procs[slug] = mp
	p.mu.Unlock()

	if err := p.persistRunning(mp, desc); err != nil {
		// A child the registry does not name would outlive the app untracked, and
		// over an entry that says stopped its supervisor would retire at the first
		// crash. It goes before it has a supervisor, and the launch fails.
		p.mu.Lock()
		if p.procs[slug] == mp {
			delete(p.procs, slug)
		}
		p.mu.Unlock()
		mp.requestStop()
		if cmd := mp.beginStop(); cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		_ = mp.log.Close()
		return nil, err
	}
	go p.supervise(mp)
	return mp, nil
}

// startOnce execs the process. It refuses (errStopRequested) if a Stop already marked
// the process stopping, closing the launch/stop race under mp.mu.
func (p *NativeProcessProvider) startOnce(mp *managedProcess) error {
	mp.mu.Lock()
	defer mp.mu.Unlock()
	if mp.stopping {
		return errStopRequested
	}
	// argv only, no shell: args come from buildCommandArgs (tokenize-then-substitute),
	// so a credential value's own metacharacters can never split into extra arguments.
	cmd := exec.Command(mp.binPath, mp.args...)
	cmd.Env = append(os.Environ(), mp.env...)
	cmd.Stdout = mp.log
	cmd.Stderr = mp.log
	if err := cmd.Start(); err != nil {
		return err
	}
	// Resource limits that need the pid (Linux oom_score_adj / cgroup, Windows Job Object)
	// are applied post-Start and best-effort — a limit failure must never kill an earner
	// that is already running.
	applyNativeResourceLimits(cmd, mp.res)
	mp.cmd = cmd
	return nil
}

// supervise waits for the managed process and restarts it with bounded exponential
// backoff when it exits unexpectedly (the native "restart policy"). It stops cleanly
// on a deliberate Stop and gives up after maxRestarts (0 = unlimited). A process that
// stays up longer than backoffMax resets the backoff, so an occasional crash after
// long uptime doesn't inherit a crash-loop's long delay.
func (p *NativeProcessProvider) supervise(mp *managedProcess) {
	defer close(mp.doneCh)
	backoff := p.backoffMin
	restarts := 0
	var lastErr error // the last failed respawn's, named when the supervisor gives up
	for {
		cmd := mp.getCmd()
		runStart := time.Now()
		var waitErr error
		if cmd != nil {
			waitErr = cmd.Wait()
		}
		if mp.isStopping() {
			return
		}
		if cmd != nil {
			// A process we own exited without a deliberate Stop → an unexpected exit
			// (crash). Recorded with an "_error" suffix so HealthScores counts it as a
			// crash, giving native earners the same crash accounting as the Docker path.
			p.emit(mp.slug, "process_error", exitDetail(waitErr))
		}
		restarts++
		if p.maxRestarts > 0 && restarts > p.maxRestarts {
			// The supervisor is giving up — the earner is now down until user action.
			detail := fmt.Sprintf("gave up after %d restarts", p.maxRestarts)
			if lastErr != nil {
				detail += ": " + lastErr.Error()
			}
			p.emit(mp.slug, "restart_error", detail)
			return
		}
		if cmd != nil && time.Since(runStart) >= p.backoffMax {
			backoff = p.backoffMin
		}
		select {
		case <-mp.stopCh:
			return
		case <-time.After(backoff):
		}
		if next := backoff * 2; next <= p.backoffMax {
			backoff = next
		} else {
			backoff = p.backoffMax
		}
		respawned, err := p.respawn(mp)
		if err != nil {
			if mp.isStopping() {
				return
			}
			lastErr = err
			// Exec failed (e.g. transient). Clear cmd so the next iteration treats it
			// as another crash, backs off further, and retries — still bounded.
			mp.setCmd(nil)
			continue
		}
		if !respawned {
			p.retire(mp)
			return
		}
		// The earner is running again after an unexpected exit — a native respawn,
		// recorded as "restarted" (the same event Manager.Restart uses) so it lands in
		// the restart tally that feeds HealthScores and the health badge.
		p.emit(mp.slug, "restarted", "native supervisor respawn")
	}
}

// respawn starts mp again after an exit nobody asked for, under its service's
// lock: the lock every change of the service takes, in this Desktop process
// and in another one on the same data folder. The registry is read again
// there first. Another process's Stop of this service signals the child and
// records it stopped under that lock, and the child's exit is no crash then:
// respawn starts nothing, and reports false. The wait for the lock ends when
// this process stops the child itself (stopCh).
func (p *NativeProcessProvider) respawn(mp *managedProcess) (bool, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-mp.stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	// The respawn makes no runtime call that could hang, but it still takes
	// the lock the bounded way every change the app makes on its own does.
	_, h, release, err := p.slugs.get().LockWithin(ctx, mp.slug, heldChangeBound)
	if err != nil {
		return false, err
	}
	defer release()
	return p.respawnHeld(h, mp)
}

// respawnHeld is respawn under mp's service's lock, which h holds. It starts
// nothing unless mp still owns the service: this provider still supervises
// mp, and the registry wants it running as the process mp last recorded
// (pid and creation time). A
// Restart, Deploy or Start since the exit, in this process or another one,
// has its own process running and recorded; starting another would run two.
func (p *NativeProcessProvider) respawnHeld(h slughold.HeldSlug, mp *managedProcess) (bool, error) {
	if err := slughold.Verify(h, mp.slug); err != nil {
		return false, err
	}
	p.mu.Lock()
	current := p.procs[mp.slug] == mp
	p.mu.Unlock()
	if !current {
		return false, nil
	}
	reg, err := p.readRegistry()
	if err != nil {
		// Not known to be removed or stopped: supervise retries after its
		// backoff, and retires mp only on a registry it could read.
		return false, err
	}
	e, ok := reg.Entries[mp.slug]
	if !ok || e.Desired == "stopped" || identityOf(e) != mp.recordedIdentity() {
		return false, nil
	}
	// With no creation time on record (sampling it failed), the pid alone is
	// all there is. mp's own child has exited, so a live process under that
	// pid is someone else's, and an unknown time never vouches for it.
	if e.CreateTime == 0 && e.PID > 0 {
		if _, _, alive := p.statFn(e.PID); alive {
			return false, nil
		}
	}
	if err := p.startOnce(mp); err != nil {
		return false, err
	}
	if err := p.updatePID(mp); err != nil {
		// As launchProcess: a child the registry does not name would outlive
		// the app untracked. It goes, and the respawn counts as a failed one.
		if cmd := mp.getCmd(); cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		return false, err
	}
	return true, nil
}

// retire ends mp's supervision when its service was stopped or removed
// elsewhere: its log is closed, and it leaves the processes this provider
// owns, so a later Start launches a fresh one.
func (p *NativeProcessProvider) retire(mp *managedProcess) {
	p.mu.Lock()
	if p.procs[mp.slug] == mp {
		delete(p.procs, mp.slug)
	}
	p.mu.Unlock()
	_ = mp.log.Close()
}

// SetSlugLocks makes the supervisor's respawns take the services' locks of l.
// services.Manager.Register calls it with its own Locker.
func (p *NativeProcessProvider) SetSlugLocks(l *slughold.Locker) {
	p.slugs.l.Store(l)
}

// graceFor is how long a native child gets between SIGTERM and SIGKILL: the grace
// period the service's own catalog entry asks for, or this provider's default when the
// entry is silent or could not be read (seconds <= 0).
func (p *NativeProcessProvider) graceFor(seconds int) time.Duration {
	if seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return p.stopTimeout
}

// stopManaged stops and reaps a managed child owned by this session, returning true if
// one existed. It waits for the supervisor to exit (so no respawn survives) and closes
// the log. Returns false when there is no in-memory child for the slug (orphan case).
func (p *NativeProcessProvider) stopManaged(slug string, grace time.Duration) bool {
	p.mu.Lock()
	mp := p.procs[slug]
	if mp != nil {
		delete(p.procs, slug)
	}
	p.mu.Unlock()
	if mp == nil {
		return false
	}
	mp.requestStop()
	gracefulKill(mp.beginStop(), grace, mp.doneCh, p.terminate)
	<-mp.doneCh
	_ = mp.log.Close()
	return true
}

// stopInternal is the idempotent stop used by Deploy (before a redeploy) and Remove.
// It stops a managed child if present, otherwise signals a recorded orphan pid. force
// escalates straight to kill (used by Remove). A registry it cannot read is an
// error: an orphan it names may still run.
func (p *NativeProcessProvider) stopInternal(slug string, force bool, grace time.Duration) error {
	if p.stopManaged(slug, grace) {
		return nil
	}
	reg, err := p.readRegistry()
	if err != nil {
		return err
	}
	// Signal a recorded orphan pid only when it still matches our persisted identity;
	// a recycled pid is left untouched (see Stop).
	if e, ok := reg.Entries[slug]; ok && e.PID > 0 && p.entryIsOurs(e) {
		p.signalPID(e.PID, force)
	}
	return nil
}

// procAlive reports whether a managed child's process is currently alive.
func (p *NativeProcessProvider) procAlive(mp *managedProcess) bool {
	cmd := mp.getCmd()
	if cmd == nil || cmd.Process == nil {
		return false
	}
	_, _, alive := p.statFn(cmd.Process.Pid)
	return alive
}

// entryIsOurs reports whether the pid recorded for a registry entry still belongs to
// the process we launched, guarding against pid reuse: after our process exits the OS
// can reassign its pid number to an unrelated (same-UID) process, and acting on that
// pid — reporting it "running", or signalling it on Stop/Remove — would touch a
// stranger. An entry that carries a recorded identity (exe path + creation time) must
// match the live process exactly. An entry with no recorded identity (a legacy
// registry written before identity was persisted, or a test-seeded orphan) falls back
// to bare liveness so upgrading the app does not strand an existing deployment.
func (p *NativeProcessProvider) entryIsOurs(e *nativeRegistryEntry) bool {
	if e == nil || e.PID <= 0 {
		return false
	}
	if e.ExePath == "" && e.CreateTime == 0 {
		_, _, alive := p.statFn(e.PID)
		return alive
	}
	exe, ct, ok := p.identityFn(e.PID)
	return ok && exe == e.ExePath && ct == e.CreateTime
}

// processIdentity captures the identity (executable path + creation time in ms) of a
// pid we just launched so a later run can tell our process from a recycled pid. Best
// effort: zero values on a failed sample, in which case entryIsOurs falls back to bare
// liveness for that entry.
func (p *NativeProcessProvider) processIdentity(pid int) (string, int64) {
	if pid <= 0 {
		return "", 0
	}
	exe, ct, ok := p.identityFn(pid)
	if !ok {
		return "", 0
	}
	return exe, ct
}

// signalPID stops a process by pid (an orphan from a previous session we don't own as
// a child). Graceful SIGTERM then, after the grace period, SIGKILL; force skips
// straight to kill, and so does a SIGTERM that could not be delivered (always on
// Windows). A SIGTERM that finds the process already gone sends nothing more: without
// a pidfd (macOS) a Kill would go to the bare pid number, which may by then belong to
// another process. os.FindProcess never fails on Unix, so this never panics.
func (p *NativeProcessProvider) signalPID(pid int, force bool) {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	if force {
		_ = proc.Kill()
		return
	}
	if err := p.terminate(proc); errors.Is(err, os.ErrProcessDone) {
		return
	} else if err != nil {
		_ = proc.Kill()
		return
	}
	deadline := time.Now().Add(p.stopTimeout)
	for time.Now().Before(deadline) {
		if _, _, alive := p.statFn(pid); !alive {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = proc.Kill()
}

// sendSIGTERM is the production terminate: it asks a process to exit. Windows has
// no SIGTERM, and os.Process.Signal there returns an error at once for anything but
// Kill, so on Windows this always fails and a stop kills the process at once.
func sendSIGTERM(proc *os.Process) error { return proc.Signal(syscall.SIGTERM) }

// gracefulKill asks cmd's process to terminate, waits up to timeout for the
// supervisor to reap it (done closes), then escalates to SIGKILL. When terminate
// returns an error the request never reached the process, so waiting would only
// delay the stop by the whole grace period: it kills at once instead. That is every
// stop on Windows, where there is no SIGTERM to send.
func gracefulKill(cmd *exec.Cmd, timeout time.Duration, done <-chan struct{}, terminate func(*os.Process) error) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if err := terminate(cmd.Process); err != nil {
		_ = cmd.Process.Kill()
		return
	}
	select {
	case <-done:
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
	}
}

// buildNativeEnv resolves a native service's environment from its native.env defaults
// overlaid with the caller's credentials, then substitutes ${VAR} references — the
// native counterpart of buildEnv for the Docker path.
func buildNativeEnv(svc catalog.Service, overrides map[string]string) map[string]string {
	env := make(map[string]string)
	for _, item := range svc.Native.Env {
		if item.Default != "" {
			env[item.Key] = item.Default
		}
	}
	// A wallet seed never reaches a process's environment either (seedfile.go).
	for key, value := range StripSeedVars(svc, overrides) {
		env[key] = value
	}
	// Expand {hostname} to the real hostname on both defaults and overrides (an unedited
	// form resubmits the raw default), matching the Docker buildEnv path.
	hostname := DeviceHostname()
	for key, value := range env {
		env[key] = substitute(strings.ReplaceAll(value, "{hostname}", hostname), env)
	}
	return env
}

// gopsutilStats is the production statFn: it samples a live pid's current CPU%, resident
// memory and liveness. CPU comes from gopsutil Percent(interval), which takes two samples
// cpuStatInterval apart and reports current load (% of one core) — NOT CPUPercent(), which
// returns a lifetime average since process start and so misreports a busy earner's load.
func (p *NativeProcessProvider) gopsutilStats(pid int) (float64, float64, bool) {
	proc, err := process.NewProcess(int32(pid))
	if err != nil {
		return 0, 0, false
	}
	running, err := proc.IsRunning()
	if err != nil || !running {
		return 0, 0, false
	}
	cpu := 0.0
	if c, err := proc.Percent(p.cpuStatInterval); err == nil {
		cpu = c
	}
	mem := 0.0
	if mi, err := proc.MemoryInfo(); err == nil && mi != nil {
		mem = float64(mi.RSS) / 1024 / 1024
	}
	return cpu, mem, true
}

// gopsutilIdentity is the production identityFn: it reads a live pid's executable path
// and creation time (ms since epoch). ok is false if the process is gone or either
// attribute cannot be read, so a caller fails closed (treats the pid as not ours).
func gopsutilIdentity(pid int) (string, int64, bool) {
	proc, err := process.NewProcess(int32(pid))
	if err != nil {
		return "", 0, false
	}
	exe, err := proc.Exe()
	if err != nil {
		return "", 0, false
	}
	ct, err := proc.CreateTime()
	if err != nil {
		return "", 0, false
	}
	return exe, ct, true
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// ---------------------------------------------------------------------------
// Download + verify + extract
// ---------------------------------------------------------------------------

// ensureBinary returns the path to the verified, extracted executable for bin,
// reusing an existing extraction when its recorded verified digest still matches (so a
// redeploy of the same pinned version does not re-download). Otherwise it downloads
// over HTTPS, verifies the SHA-256 (fail-closed), extracts, marks the executable 0700,
// and records the verified digest.
func (p *NativeProcessProvider) ensureBinary(ctx context.Context, slugDir string, bin catalog.NativeBinary, progress func(string)) (string, error) {
	if err := os.MkdirAll(slugDir, 0o700); err != nil {
		return "", err
	}
	// Containment: bin.Bin names the executable inside slugDir (for archive "none" it is
	// written raw, straight to targetBin, so it is NOT covered by the archive-extraction
	// path guard). Reject anything that is not a slug-dir-local relative path — an
	// absolute path or a "../" escape — so a hostile catalog entry cannot write (and then
	// chmod+exec) a file outside the per-service directory. This matches the rigor of the
	// archive path's sanitizeExtractPath guard for the raw path.
	rel := filepath.FromSlash(bin.Bin)
	if bin.Bin == "" || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("refusing native binary path %q: it must stay within the service directory", bin.Bin)
	}
	targetBin := filepath.Join(slugDir, rel)
	if targetBin != slugDir && !strings.HasPrefix(targetBin, slugDir+string(os.PathSeparator)) {
		return "", fmt.Errorf("refusing native binary path %q: it escapes the service directory", bin.Bin)
	}
	markerPath := filepath.Join(slugDir, ".verified-sha256")

	if isHexSHA256(bin.SHA256) && fileExists(targetBin) {
		if recorded, err := os.ReadFile(markerPath); err == nil &&
			strings.EqualFold(strings.TrimSpace(string(recorded)), strings.TrimSpace(bin.SHA256)) {
			return targetBin, nil
		}
	}

	if progress != nil {
		progress("Downloading " + bin.URL)
	}
	data, err := p.download(ctx, bin.URL, bin.SHA256)
	if err != nil {
		return "", err
	}
	if progress != nil {
		progress("Verified SHA-256; extracting")
	}
	if err := extractArtifact(bin.Archive, data, slugDir, targetBin, p.maxExtract); err != nil {
		return "", err
	}
	if !fileExists(targetBin) {
		return "", fmt.Errorf("native binary %q not found after extracting %s", bin.Bin, bin.URL)
	}
	if err := os.Chmod(targetBin, 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(markerPath, []byte(strings.ToLower(strings.TrimSpace(bin.SHA256))), 0o600); err != nil {
		return "", err
	}
	return targetBin, nil
}

// download fetches and SHA-256-verifies an artifact. It refuses any non-HTTPS URL and
// any missing/invalid checksum BEFORE making a request, and returns the bytes only
// when the digest matches — so a caller can never end up execing unverified content.
func (p *NativeProcessProvider) download(ctx context.Context, url, expectedSHA string) ([]byte, error) {
	if !isHTTPS(url) {
		return nil, fmt.Errorf("refusing non-HTTPS native binary URL %q", url)
	}
	if !isHexSHA256(expectedSHA) {
		return nil, fmt.Errorf("native binary %q has no valid SHA-256 checksum (got %q); refusing to download an unverified binary", url, expectedSHA)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("downloading %q: HTTP %d", url, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, p.maxDownload+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > p.maxDownload {
		return nil, fmt.Errorf("native binary %q exceeds the %d-byte download cap", url, p.maxDownload)
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if !strings.EqualFold(got, strings.TrimSpace(expectedSHA)) {
		return nil, fmt.Errorf("native binary %q failed SHA-256 verification: got %s, want %s", url, got, expectedSHA)
	}
	return data, nil
}

func isHTTPS(url string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(url)), "https://")
}

// httpsOnlyRedirect is the download client's redirect policy. Without it Go would
// transparently follow a redirect from the pinned HTTPS URL to an http:// (or
// cross-host plaintext) location — the SHA-256 pin still guarantees integrity, but the
// request would be sent in the clear. This refuses any non-HTTPS hop (closing that
// downgrade gap, consistent with the HTTPS-only guard the initial request enforces) and
// caps the redirect chain so a redirect loop cannot spin forever.
func httpsOnlyRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after %d redirects", len(via))
	}
	if !isHTTPS(req.URL.String()) {
		return fmt.Errorf("refusing non-HTTPS redirect to %q", req.URL.String())
	}
	return nil
}

// isHexSHA256 reports whether s is a 64-character hex string — a real SHA-256. This is
// what rejects placeholders like "TODO-verify": an unverifiable checksum can never
// pass, so the binary is never downloaded or executed.
func isHexSHA256(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// extractArtifact writes the executable(s) from a downloaded artifact into destDir.
// "none"/"" means the bytes ARE the raw binary (written to targetBin); tar.gz and zip
// are extracted with a path-traversal guard (symlinks and non-regular entries skipped)
// and a total-size cap.
func extractArtifact(archive string, data []byte, destDir, targetBin string, maxExtract int64) error {
	switch strings.ToLower(strings.TrimSpace(archive)) {
	case "", "none", "raw", "binary":
		if err := os.MkdirAll(filepath.Dir(targetBin), 0o700); err != nil {
			return err
		}
		return os.WriteFile(targetBin, data, 0o700)
	case "tar.gz", "tgz", "targz":
		return extractTarGz(data, destDir, maxExtract)
	case "zip":
		return extractZip(data, destDir, maxExtract)
	default:
		return fmt.Errorf("unsupported native archive format %q", archive)
	}
}

func extractTarGz(data []byte, destDir string, maxExtract int64) error {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	remaining := maxExtract
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		target, ok := sanitizeExtractPath(destDir, hdr.Name)
		if !ok {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			mode := os.FileMode(0o600)
			if hdr.FileInfo().Mode()&0o111 != 0 {
				mode = 0o700
			}
			if err := writeExtractedFile(target, tr, mode, &remaining, maxExtract); err != nil {
				return err
			}
		default:
			// Skip symlinks, hardlinks, devices, etc. (security: no link escapes).
		}
	}
	return nil
}

func extractZip(data []byte, destDir string, maxExtract int64) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	remaining := maxExtract
	for _, f := range zr.File {
		target, ok := sanitizeExtractPath(destDir, f.Name)
		if !ok {
			continue
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			continue // skip symlinks (security)
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		mode := os.FileMode(0o600)
		if f.Mode()&0o111 != 0 {
			mode = 0o700
		}
		err = writeExtractedFile(target, rc, mode, &remaining, maxExtract)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// writeExtractedFile copies one archive entry to disk, decrementing a shared byte
// budget and failing if the archive would inflate past maxExtractedBytes.
func writeExtractedFile(target string, src io.Reader, mode os.FileMode, remaining *int64, maxExtract int64) error {
	if *remaining <= 0 {
		return fmt.Errorf("archive exceeds the %d-byte extraction cap", maxExtract)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(src, *remaining+1))
	*remaining -= n
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if *remaining < 0 {
		return fmt.Errorf("archive exceeds the %d-byte extraction cap", maxExtract)
	}
	return closeErr
}

// sanitizeExtractPath maps an archive entry name to a safe destination inside destDir,
// neutralising "../" traversal and absolute paths (Zip-Slip / tar-slip). ok is false
// for an entry that would escape destDir or resolves to nothing.
func sanitizeExtractPath(destDir, name string) (string, bool) {
	clean := filepath.Clean("/" + filepath.FromSlash(name))
	clean = strings.TrimPrefix(clean, string(os.PathSeparator))
	if clean == "" || clean == "." {
		return "", false
	}
	target := filepath.Join(destDir, clean)
	if target != destDir && !strings.HasPrefix(target, destDir+string(os.PathSeparator)) {
		return "", false
	}
	return target, true
}

// ---------------------------------------------------------------------------
// Bounded rotating log
// ---------------------------------------------------------------------------

// rotatingLogWriter appends a process's stdout+stderr to a file, rotating the current
// file to "<path>.1" and starting fresh once it reaches cap. At most two generations
// exist, so on-disk log size is bounded at ~2*cap regardless of how much a process
// emits — the native mirror of the Docker path's log-size hardening.
type rotatingLogWriter struct {
	path string
	cap  int64

	mu     sync.Mutex
	f      *os.File
	size   int64
	closed bool
}

func newRotatingLogWriter(path string, cap int64) *rotatingLogWriter {
	return &rotatingLogWriter{path: path, cap: cap}
}

func (w *rotatingLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	if w.f == nil {
		if err := os.MkdirAll(filepath.Dir(w.path), 0o700); err != nil {
			return 0, err
		}
		f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return 0, err
		}
		if st, err := f.Stat(); err == nil {
			w.size = st.Size()
		}
		w.f = f
	}
	if w.cap > 0 && w.size+int64(len(p)) > w.cap {
		_ = w.f.Close()
		_ = os.Rename(w.path, w.path+".1")
		f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			w.f = nil
			return 0, err
		}
		w.f = f
		w.size = 0
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotatingLogWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.f != nil {
		err := w.f.Close()
		w.f = nil
		return err
	}
	return nil
}

// readLogTail returns the last `lines` lines across the rotated (.1) and current log
// generations, each read from its end and bounded by maxLogBytes so a single enormous
// line cannot load unbounded memory.
func readLogTail(basePath string, lines int) (string, error) {
	if lines <= 0 {
		lines = 200
	}
	var buf []byte
	for _, path := range []string{basePath + ".1", basePath} {
		raw, err := readFileTail(path, maxLogBytes)
		if err != nil {
			continue
		}
		buf = append(buf, raw...)
	}
	return lastLines(string(buf), lines), nil
}

func readFileTail(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() > max {
		if _, err := f.Seek(st.Size()-max, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(f)
}

func lastLines(s string, n int) string {
	if s == "" || n <= 0 {
		return ""
	}
	trimmed := strings.TrimRight(s, "\n")
	parts := strings.Split(trimmed, "\n")
	if len(parts) <= n {
		return strings.Join(parts, "\n")
	}
	return strings.Join(parts[len(parts)-n:], "\n")
}

// ---------------------------------------------------------------------------
// Persistent registry (state.json)
// ---------------------------------------------------------------------------

type nativeRegistry struct {
	Entries map[string]*nativeRegistryEntry `json:"entries"`
}

// nativeRegistryEntry is the persisted state for one native service. Args/Env are kept
// so Start can relaunch after an app restart. Env may hold service credentials, so the
// registry file is written 0600 inside the 0700 <appDir>/native dir (matching the
// existing 0600 credential-key file fallback in internal/config).
type nativeRegistryEntry struct {
	Slug    string   `json:"slug"`
	PID     int      `json:"pid"`
	BinPath string   `json:"binPath"`
	Args    []string `json:"args,omitempty"`
	Env     []string `json:"env,omitempty"`
	URL     string   `json:"url"`
	SHA256  string   `json:"sha256"`
	Archive string   `json:"archive"`
	// FirewallBlock is the binary's firewall_block, kept so Start re-checks the rule
	// and Remove deletes it.
	FirewallBlock []string `json:"firewallBlock,omitempty"`
	// ExePath and CreateTime pin the IDENTITY of the running process (the live exe path
	// and its creation time in ms since epoch, as gopsutil reports them at launch), so
	// that after an app restart a persisted pid can be confirmed as still ours rather
	// than a recycled pid the OS handed to an unrelated process. omitempty keeps a
	// legacy registry (no identity) readable — entryIsOurs then falls back to liveness.
	ExePath    string `json:"exePath,omitempty"`
	CreateTime int64  `json:"createTime,omitempty"`
	StartedAt  string `json:"startedAt"`
	Desired    string `json:"desired"` // "running" | "stopped"
}

func markStopped(reg *nativeRegistry, slug string) {
	if e, ok := reg.Entries[slug]; ok {
		e.PID = 0
		e.Desired = "stopped"
	}
}

// readRegistry returns a snapshot of the on-disk registry. Only a registry
// that does not exist reads as empty. One that cannot be read or decoded is an
// error: taken as empty, it would make every service look removed.
func (p *NativeProcessProvider) readRegistry() (*nativeRegistry, error) {
	p.regMu.Lock()
	defer p.regMu.Unlock()
	return p.loadRegistryLocked()
}

func (p *NativeProcessProvider) loadRegistryLocked() (*nativeRegistry, error) {
	reg := &nativeRegistry{Entries: map[string]*nativeRegistryEntry{}}
	raw, err := os.ReadFile(p.statePath)
	if errors.Is(err, fs.ErrNotExist) {
		return reg, nil
	}
	if err != nil {
		return nil, p.registryUnreadable(err)
	}
	// A bare null decodes into the empty registry above without an error, but the
	// registry never writes it, so it is as unreadable as broken JSON.
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, p.registryUnreadable(errors.New("the file holds null"))
	}
	if err := json.Unmarshal(raw, reg); err != nil {
		return nil, p.registryUnreadable(err)
	}
	if reg.Entries == nil {
		reg.Entries = map[string]*nativeRegistryEntry{}
	}
	return reg, nil
}

// registryUnreadable is the error for a registry that exists and cannot be read
// or decoded. It names the file and what to do, as a person sees it.
func (p *NativeProcessProvider) registryUnreadable(err error) error {
	return errors.New(i18n.T("go.runtime.native.registryUnreadable", "path", p.statePath, "error", err.Error()))
}

// mutateRegistry read-modify-writes the registry under regMu, persisting atomically
// (temp file + rename) with 0600 permissions.
func (p *NativeProcessProvider) mutateRegistry(fn func(*nativeRegistry)) error {
	p.regMu.Lock()
	defer p.regMu.Unlock()
	reg, err := p.loadRegistryLocked()
	if err != nil {
		// Written over, the entries it could not read would be lost.
		return err
	}
	fn(reg)
	if err := os.MkdirAll(p.baseDir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(reg, "", "  ")
	if err != nil {
		return err
	}
	tmp := p.statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.statePath)
}

func (p *NativeProcessProvider) persistRunning(mp *managedProcess, desc registryDesc) error {
	pid := 0
	if cmd := mp.getCmd(); cmd != nil && cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	exePath, createTime := p.processIdentity(pid)
	err := p.mutateRegistry(func(reg *nativeRegistry) {
		reg.Entries[mp.slug] = &nativeRegistryEntry{
			Slug:          mp.slug,
			PID:           pid,
			BinPath:       mp.binPath,
			Args:          mp.args,
			Env:           mp.env,
			URL:           desc.URL,
			SHA256:        desc.SHA256,
			Archive:       desc.Archive,
			FirewallBlock: desc.FirewallBlock,
			ExePath:       exePath,
			CreateTime:    createTime,
			StartedAt:     time.Now().UTC().Format(time.RFC3339),
			Desired:       "running",
		}
	})
	if err != nil {
		return err
	}
	mp.setRecorded(procIdentity{pid: pid, created: createTime})
	return nil
}

// updatePID records a respawn's new pid, identity, and restart time into the registry.
// The identity must be refreshed alongside the pid: a respawn is a brand-new process
// with its own exe path and creation time, so keeping the prior identity would make the
// running service fail its own identity check.
func (p *NativeProcessProvider) updatePID(mp *managedProcess) error {
	pid := 0
	if cmd := mp.getCmd(); cmd != nil && cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	exePath, createTime := p.processIdentity(pid)
	if err := p.mutateRegistry(func(reg *nativeRegistry) {
		if e, ok := reg.Entries[mp.slug]; ok {
			e.PID = pid
			e.ExePath = exePath
			e.CreateTime = createTime
			e.StartedAt = time.Now().UTC().Format(time.RFC3339)
			e.Desired = "running"
		}
	}); err != nil {
		return err
	}
	mp.setRecorded(procIdentity{pid: pid, created: createTime})
	return nil
}
