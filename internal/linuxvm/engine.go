package linuxvm

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/dockerhost"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	"github.com/GeiserX/CashPilot-Desktop/internal/workerapi"
)

// Engine is the Linux Secure VM as the app sees it. It runs as the user and
// never as root. The first install is a command the user runs with sudo;
// Start, Stop and Undo run the root-owned wrapper behind pkexec; Status and
// Verify only read the files root writes and call the guest's worker.
type Engine struct {
	d Deps

	mu   sync.Mutex
	busy string
	// placing is the slug a Place into the VM works on while busy is
	// "place"; "" otherwise. Its deploying row is in flight, not stuck.
	placing string
	// placeWatches each collect the slug of every Place into the VM that
	// runs while it is open (watchPlacing).
	placeWatches map[*[]string]struct{}
	step         string
	fraction     float64
	lastErr      string
	// admin is the command the page shows for the user to run as root: the
	// install command, or a sudo line when pkexec cannot ask. It stays until
	// the next action.
	admin string
	// removeBefore is remove.json's identity as Undo noted it before it
	// showed the sudo line for remove (pkexec could not ask). Once the user
	// has run that line, the file's identity has changed, and the next read
	// takes its result into removal. The taken file's identity becomes the
	// new removeBefore while the sudo line stays, so a later run of the same
	// line replaces that result. Both go with the next action.
	removeBefore *fileID
	removal      *securevm.RemoveResult
	// oursPending is set when Install found host copies Desktop made, which
	// the page offers to remove. hostNote is Install's line about the
	// sockets it skipped. Both go with the next action.
	oursPending bool
	hostNote    string
	cache       workerCache
	// lastList is the last listing the worker gave, for lastListInstall,
	// asked for at lastListAt. A read that fails keeps it, so UndoPlan still
	// names the earners it showed; a listing that succeeds replaces it, an
	// empty one too. The listing asked for last wins, whatever any read
	// after it did: a later read that fails, and whose answer the cache
	// keeps, does not throw away an older listing that succeeded.
	lastList        []Container
	lastListInstall string
	lastListAt      time.Time
	// gone maps a slug to the container Out of the VM checked absent, for
	// goneInstall. The worker's listing can show it for up to 600 s more, so
	// the listing hides that id, and only that id, until a listing stops
	// showing it. Only a listing that becomes lastList ends a note, and only
	// one asked for once the note was made (pruneGone): an older listing,
	// or one a newer listing superseded, never does.
	gone        map[string]goneNote
	goneInstall string
	// afterRemoveRead, when set (tests only), runs in readSudoRemove after
	// it read a new remove.json and before it takes the result.
	afterRemoveRead func()
	// afterCacheRead, when set (tests only), runs in askWorker once it read
	// the cache. afterUndoList runs in UndoPlan once it read lastList.
	afterCacheRead, afterUndoList func()
	// placeMu is held by every Place. reconcile only tries it, so a listing
	// read while a Place runs waits for the next refresh.
	placeMu sync.Mutex
}

// Worker is the guest's worker as the engine reads it and places earners in
// it (Client). DeployState is a read with ReadTimeout; DeployChecked and
// Remove are writes with the worker's own timeouts.
type Worker interface {
	Status(ctx context.Context) (WorkerStatus, error)
	Containers(ctx context.Context) ([]Container, error)
	DeployState(ctx context.Context, slug string) (workerapi.DeployTargetState, error)
	DeployChecked(ctx context.Context, slug string, spec workerapi.DeploySpec, timeout time.Duration) (workerapi.DeployResult, error)
	Remove(ctx context.Context, slug string) (RemoveReply, error)
}

var _ Worker = (*Client)(nil)

// Deps is what the engine works with. Every side effect goes through it, and
// every root file is read under Root, so tests use a temporary folder.
type Deps struct {
	// Root prefixes every path root writes ("" in the product).
	Root string
	Now  func() time.Time
	// Uptime is /proc/uptime's first field; BootID is this boot's id.
	Uptime func() (float64, error)
	BootID func() (string, error)
	Getuid func() int
	// Arch is runtime.GOARCH.
	Arch string
	// CharDevice is whether a path is a character device (/dev/kvm).
	CharDevice func(path string) bool
	// LockHeld is whether a flock is held on path (the install lock).
	LockHeld func(path string) (bool, error)
	// HostView is this computer's main default route and IPv4 addresses,
	// without the guest's own <netBase>.* ones.
	HostView func(netBase string) (HostView, error)
	// Worker is a client for the guest's worker at t, with the key at keyPath.
	Worker func(t Target, keyPath string, uid int) Worker
	// Run runs argv and returns its output and exit code. err is set only
	// when it could not run at all.
	Run      func(ctx context.Context, argv []string) (stdout, stderr []byte, exit int, err error)
	LookPath func(file string) (string, error)
	// CacheDir is the user's cache folder (os.UserCacheDir).
	CacheDir func() (string, error)
	// HostCopies lists the host copies of the allowlisted earners on every
	// engine Desktop can open. The install command is shown only once it
	// lists no copy; an error keeps it hidden, with the reason.
	HostCopies func(ctx context.Context) (allow.Scan, error)
	// InstallSeen is told the install_id of this user's install.json on
	// every read, in any phase but removed. It starts the sweep of host
	// copies once per install, and returns what the sweep did, as lines
	// for Changes. nil does nothing.
	InstallSeen func(installID string) []string
	// Query runs argv as the user, with no shell: the package checks of
	// UndoPlan. It never runs anything as root.
	Query func(ctx context.Context, argv []string) (stdout []byte, exit int, err error)
	// Placements is Desktop's record of the earners it put in the VM. nil
	// refuses every Place.
	Placements PlacementStore
	// Service is the catalog entry of slug.
	Service func(slug string) (catalog.Service, bool)
	// Settings are slug's saved settings, and whether they are complete
	// enough to deploy it.
	Settings func(slug string) (stored map[string]string, configured bool, err error)
	// HostnamePrefix is the prefix of the device names Desktop gives;
	// LocalHostname is this computer's name, as the form shows {hostname}.
	HostnamePrefix func() string
	LocalHostname  func() string
	// Apps are the allowlisted earners the page lists, with whether each
	// runs on this computer.
	Apps func() []AppSpec
	// Poll is how often Verify reads status.json; 0 is 3 s.
	Poll time.Duration
	// VerifyWait is how long Verify waits for a pending proof; 0 is 195 s:
	// up to 75 s for the next guard pass to start it, and 120 s for the run.
	VerifyWait time.Duration
}

// workerCache is Desktop's last call to the worker. It lives at most
// WorkerFresh, and only while the boot, the install, gen, the guest and the
// tap are what they were. When two calls overlap, the reading of the call
// that started last stays, whichever ends first.
type workerCache struct {
	key string
	// installID is the install whose worker gave this reading.
	installID string
	at        time.Time
	status    *WorkerStatus
	err       error
	listingOK bool
	listErr   error
	managed   int
	list      []Container
}

// NewEngine is the product engine. hostCopies is the host-copy list that
// gates the install command.
func NewEngine(hostCopies func(ctx context.Context) (allow.Scan, error)) *Engine {
	return NewEngineWith(Deps{HostCopies: hostCopies})
}

// NewEngineWith is an engine over d; what d leaves nil is the product's.
func NewEngineWith(d Deps) *Engine {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Uptime == nil {
		d.Uptime = procUptime
	}
	if d.BootID == nil {
		d.BootID = procBootID
	}
	if d.Getuid == nil {
		d.Getuid = os.Getuid
	}
	if d.Arch == "" {
		d.Arch = goruntime.GOARCH
	}
	if d.CharDevice == nil {
		d.CharDevice = isCharDevice
	}
	if d.LockHeld == nil {
		d.LockHeld = procLockHeld
	}
	if d.HostView == nil {
		d.HostView = procHostView
	}
	if d.Worker == nil {
		d.Worker = func(t Target, keyPath string, uid int) Worker { return NewDeviceClient(t, keyPath, uid) }
	}
	if d.Run == nil {
		d.Run = runCommand
	}
	if d.LookPath == nil {
		d.LookPath = exec.LookPath
	}
	if d.CacheDir == nil {
		d.CacheDir = os.UserCacheDir
	}
	if d.HostCopies == nil {
		d.HostCopies = func(context.Context) (allow.Scan, error) {
			return allow.Scan{}, errors.New("no host-copy list")
		}
	}
	if d.Query == nil {
		d.Query = func(ctx context.Context, argv []string) ([]byte, int, error) {
			out, _, exit, err := runCommand(ctx, argv)
			return out, exit, err
		}
	}
	if d.Service == nil {
		d.Service = func(string) (catalog.Service, bool) { return catalog.Service{}, false }
	}
	if d.Settings == nil {
		d.Settings = func(string) (map[string]string, bool, error) { return nil, false, nil }
	}
	if d.HostnamePrefix == nil {
		d.HostnamePrefix = func() string { return "" }
	}
	if d.LocalHostname == nil {
		d.LocalHostname = func() string { return "" }
	}
	if d.Poll <= 0 {
		d.Poll = 3 * time.Second
	}
	if d.VerifyWait <= 0 {
		d.VerifyWait = 195 * time.Second
	}
	return &Engine{d: d, fraction: -1}
}

var _ securevm.Engine = (*Engine)(nil)

// runCommand runs argv with no stdin. pkexec asks through the desktop's
// polkit agent, not a terminal.
func runCommand(ctx context.Context, argv []string) ([]byte, []byte, int, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.Bytes(), errb.Bytes(), ee.ExitCode(), nil
	}
	if err != nil {
		return out.Bytes(), errb.Bytes(), -1, err
	}
	return out.Bytes(), errb.Bytes(), 0, nil
}

func (e *Engine) path(p string) string { return filepath.Join(e.d.Root, filepath.FromSlash(p)) }

func (e *Engine) exists(p string) bool {
	_, err := os.Lstat(e.path(p))
	return err == nil
}

func (e *Engine) isDir(p string) bool {
	fi, err := os.Lstat(e.path(p))
	return err == nil && fi.IsDir()
}

func (e *Engine) isFile(p string) bool {
	fi, err := os.Lstat(e.path(p))
	return err == nil && fi.Mode().IsRegular()
}

// begin marks an action as running; only one runs at a time. It clears the
// last error and the admin command: they belong to the last action.
func (e *Engine) begin(action string, progress securevm.Progress) (securevm.Progress, func(error) error, error) {
	return e.beginPlacing(action, "", progress)
}

// beginPlacing is begin that also notes the slug a Place into the VM works
// on, under the same lock as busy, so Status never sees one without the
// other.
func (e *Engine) beginPlacing(action, placing string, progress securevm.Progress) (securevm.Progress, func(error) error, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.busy != "" {
		return nil, nil, errors.New(i18n.T("go.macvm.busy", "action", e.busy))
	}
	e.busy, e.placing, e.step, e.fraction, e.lastErr, e.admin = action, placing, "", -1, "", ""
	if placing != "" {
		for w := range e.placeWatches {
			*w = append(*w, placing)
		}
	}
	e.removeBefore, e.removal = nil, nil
	e.oursPending, e.hostNote = false, ""
	p := func(step string, fraction float64) {
		e.mu.Lock()
		e.step, e.fraction = step, fraction
		e.mu.Unlock()
		if progress != nil {
			progress(step, fraction)
		}
	}
	end := func(err error) error {
		e.mu.Lock()
		e.busy, e.placing, e.step, e.fraction = "", "", "", -1
		if err != nil {
			e.lastErr = err.Error()
		}
		e.mu.Unlock()
		return err
	}
	return p, end, nil
}

// watchPlacing collects the slug of every Place into the VM that runs from
// now until stop: the one that runs now and each one that begins. stop
// returns them.
func (e *Engine) watchPlacing() (stop func() []string) {
	w := new([]string)
	e.mu.Lock()
	if e.placing != "" {
		*w = append(*w, e.placing)
	}
	if e.placeWatches == nil {
		e.placeWatches = map[*[]string]struct{}{}
	}
	e.placeWatches[w] = struct{}{}
	e.mu.Unlock()
	return func() []string {
		e.mu.Lock()
		defer e.mu.Unlock()
		delete(e.placeWatches, w)
		return *w
	}
}

func (e *Engine) setAdmin(cmd string) {
	e.mu.Lock()
	e.admin = cmd
	e.mu.Unlock()
}

// Status reads the files root writes and asks the guest's worker. It never
// writes root's files or touches the VM. It does keep Desktop's own
// bookkeeping: it clears the placement records install.json no longer
// backs, confirms or adds records from a new listing (reconcile), and tells
// InstallSeen this user's install, which starts the sweep of host copies
// once per install. The worker calls share one ReadTimeout, and an adoption
// in reconcile gets one more.
func (e *Engine) Status(ctx context.Context) securevm.Status {
	return Map(e.read(ctx))
}

// read collects every reading. Its only writes are Desktop's own records
// (readRecords, reconcile) and the sweep InstallSeen starts.
func (e *Engine) read(ctx context.Context) Readings {
	r := Readings{
		Arch:       e.d.Arch,
		KVM:        e.d.CharDevice(e.path(KVMDevice)),
		Systemd:    e.isDir(SystemdDir),
		ServerUnit: e.exists(ServerUnit),
		DesktopDir: e.isDir(DesktopDir),
		UID:        e.d.Getuid(),
	}
	if b, _, err := readRoot(e.path(InstallFile)); err == nil {
		in, perr := ParseInstall(b)
		if perr != nil {
			r.InstallErr, r.InstallOwner = perr, ProbeOwner(b)
		} else {
			r.Install = &in
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		r.InstallErr = err
	}
	if b, _, err := readRoot(e.path(StatusFile)); err == nil {
		s, perr := ParseStatus(b)
		if perr != nil {
			r.StatusErr = perr
		} else {
			r.Status = &s
		}
	} else {
		r.StatusErr = err
	}
	if id, err := e.d.BootID(); err == nil {
		r.BootID = id
	}
	if up, err := e.d.Uptime(); err == nil {
		r.Uptime, r.UptimeOK = up, true
	}
	if r.Install != nil {
		r.LockHeld, r.LockErr = e.d.LockHeld(e.path(InstallLock))
	}
	if e.d.Apps != nil {
		r.Apps = e.d.Apps()
	}
	e.readRecords(&r)
	e.readSudoRemove()
	e.mu.Lock()
	r.Busy, r.Placing, r.Step, r.Fraction, r.LastErr, r.AdminCommand = e.busy, e.placing, e.step, e.fraction, e.lastErr, e.admin
	r.Removal = e.removal
	r.RemoveHostCopies, r.HostNote = e.oursPending, e.hostNote
	e.mu.Unlock()
	// ParseInstall has checked install_id is 32 hex digits.
	if in := r.Install; in != nil && in.Phase != PhaseRemoved && in.OwnerUID != nil && *in.OwnerUID == r.UID &&
		e.d.InstallSeen != nil {
		r.SweepChanges = e.d.InstallSeen(in.InstallID)
	}

	in, s := r.Install, r.Status
	if in == nil || in.Phase != PhaseReady || in.ScriptSHA != ScriptSHA256 || s == nil ||
		r.BootID == "" || s.BootID != r.BootID || s.InstallID != in.InstallID {
		return r
	}
	if hv, err := e.d.HostView(in.NetBase); err == nil {
		r.Host = &hv
	} else {
		r.HostErr = err
	}
	// Only ask the worker when the guest is confirmed running (never on
	// GuestStopped or GuestUnknown).
	if s.Stopped || s.Tap != TapUp || s.Guest != GuestRunning {
		return r
	}
	e.askWorker(ctx, &r)
	return r
}

// readSudoRemove takes the result of the sudo line Undo showed for remove,
// once remove.json is another file than the one noted before that line
// showed. An older file never counts. While the sudo line is still the
// page's command, the taken file becomes the one to compare with, so a
// second run of the same line replaces the first run's result and error.
func (e *Engine) readSudoRemove() {
	e.mu.Lock()
	saved, hook := e.removeBefore, e.afterRemoveRead
	e.mu.Unlock()
	if saved == nil {
		return
	}
	res, id, ok := e.removeFile(*saved)
	if !ok {
		return
	}
	if hook != nil {
		hook()
	}
	out := pageRemoval(res)
	e.mu.Lock()
	defer e.mu.Unlock()
	// A new action since cleared it: this result is not the page's now.
	if e.removeBefore != saved {
		return
	}
	e.removeBefore = nil
	if e.admin == SudoCommand(VerbRemove) {
		e.removeBefore = &id
	}
	e.removal, e.lastErr = &out, ""
	if len(res.Left) > 0 {
		e.lastErr = i18n.T("go.linuxvm.leftBehind")
	} else {
		e.clearRecords()
	}
}

// askWorker fills the worker facts, from the cache when it is still good.
func (e *Engine) askWorker(ctx context.Context, r *Readings) {
	in, s := r.Install, r.Status
	key := strings.Join([]string{r.BootID, in.InstallID, strconv.FormatInt(s.Gen, 10), s.Guest, s.Tap}, "|")
	now := e.d.Now()
	// A cached listing is filtered with the notes as they are when it is
	// read, under the same lock: a read that stores a newer listing and
	// ends a note then comes before both or after both.
	e.mu.Lock()
	c := e.cache
	cached := c.key == key && now.Sub(c.at) >= 0 && now.Sub(c.at) <= WorkerFresh
	var cachedView []Container
	if cached && c.listingOK {
		cachedView = e.hideGoneLocked(in.InstallID, c.list)
	}
	hook := e.afterCacheRead
	e.mu.Unlock()
	if hook != nil {
		hook()
	}
	// visible is a listing this read asked for, without the noted ids.
	var visible []Container
	fresh := false
	if !cached {
		c = workerCache{key: key, installID: in.InstallID, at: now}
		t, err := TargetOf(*in)
		if err != nil {
			c.err, c.listErr = err, err
		} else {
			w := e.d.Worker(t, e.path(KeyFile), r.UID)
			wctx, cancel := context.WithTimeout(ctx, ReadTimeout)
			ws, err := w.Status(wctx)
			if err != nil {
				c.err, c.listErr = err, err
			} else {
				c.status = &ws
				list, err := w.Containers(wctx)
				c.listingOK, c.listErr = err == nil, err
				if err == nil {
					// The cache keeps the listing as the worker gave it,
					// and each reader hides the noted ids. A note that
					// ends between two reads then leaves no container
					// hidden.
					visible = e.hideGone(in.InstallID, list)
					c.list, c.managed, fresh = list, len(visible), true
				}
			}
			cancel()
			if c.listingOK {
				// Only a listing read now, never a cached one.
				e.reconcile(ctx, w, in.InstallID, visible)
				e.readRecords(r)
			}
		}
		e.mu.Lock()
		if cur := e.cache; cur.key != key || !cur.at.After(c.at) {
			e.cache = c
		}
		// The listing asked for last becomes lastList, and it alone may end
		// a note. Gated by the cache instead, a later read that failed would
		// drop it.
		if c.listingOK && (e.lastListInstall != c.installID || !e.lastListAt.After(c.at)) {
			e.lastList, e.lastListInstall, e.lastListAt = c.list, c.installID, c.at
			e.pruneGone(c.installID, c.list, c.at)
		}
		e.mu.Unlock()
	}
	r.Worker, r.WorkerErr, r.WorkerAge = c.status, c.err, now.Sub(c.at)
	r.ListingOK, r.ListingErr, r.Managed = c.listingOK, c.listErr, c.managed
	if c.listingOK {
		// A cached listing read before a removal hides its id too. Each
		// listing hides what the notes hid when this read took it, so a
		// note another read ended since cannot bring a removed container
		// back into the facts this read returns.
		src := cachedView
		if fresh {
			src = visible
		}
		r.Listing = e.hideGone(in.InstallID, src)
		r.Managed = len(r.Listing)
	}
}

// goneNote is a container Out of the VM checked absent, at the time it did.
type goneNote struct {
	id string
	at time.Time
}

// hideGone is list without the containers Out of the VM checked absent.
// Another install's notes go. It never ends a note (pruneGone).
func (e *Engine) hideGone(installID string, list []Container) []Container {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hideGoneLocked(installID, list)
}

// hideGoneLocked is hideGone with e.mu held.
func (e *Engine) hideGoneLocked(installID string, list []Container) []Container {
	if e.goneInstall != installID {
		e.gone, e.goneInstall = nil, installID
	}
	if len(e.gone) == 0 {
		return list
	}
	out := make([]Container, 0, len(list))
	for _, c := range list {
		if goneShows(e.gone[c.Slug], c) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// goneShows reports a listed container that is the noted one.
func goneShows(n goneNote, c Container) bool {
	return len(c.ContainerID) >= 12 && strings.HasPrefix(n.id, c.ContainerID)
}

// pruneGone ends each note that list, asked for at at, no longer shows. A
// note made after at stays: the listing may predate the removal it notes.
// e.mu is held.
func (e *Engine) pruneGone(installID string, list []Container, at time.Time) {
	if e.goneInstall != installID {
		e.gone, e.goneInstall = nil, installID
	}
	for slug, n := range e.gone {
		if n.at.After(at) {
			continue
		}
		shown := false
		for _, c := range list {
			if c.Slug == slug && goneShows(n, c) {
				shown = true
				break
			}
		}
		if !shown {
			delete(e.gone, slug)
		}
	}
}

// noteGone notes that container, slug's, was checked absent; forgetGone
// ends slug's note.
func (e *Engine) noteGone(installID, slug, container string) {
	if !workerapi.ContainerRef(container) {
		return
	}
	at := e.d.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.goneInstall != installID || e.gone == nil {
		e.gone, e.goneInstall = map[string]goneNote{}, installID
	}
	e.gone[slug] = goneNote{id: container, at: at}
}

func (e *Engine) forgetGone(slug string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.gone, slug)
}

// Install shows the one command that installs the VM as root, once no host
// copy of an allowlisted earner exists. It never waits for the user to run
// it: from then on Status alone drives the page (busy while the install
// lock is held, Unfinished once it is free, then the status rows).
func (e *Engine) Install(ctx context.Context, progress securevm.Progress) error {
	p, end, err := e.begin("install", progress)
	if err != nil {
		return err
	}
	r := e.read(ctx)
	st := Map(r)
	if !st.Available {
		return end(errors.New(st.Unavailable))
	}
	if r.Install != nil || r.InstallErr != nil || r.DesktopDir {
		// The script stops while its folder is there (install_absent).
		return end(errors.New(i18n.T("go.linuxvm.undoFirst")))
	}
	p(i18n.T("go.linuxvm.checkingHost"), -1)
	scan, err := e.d.HostCopies(ctx)
	if err != nil {
		return end(errors.New(i18n.T("go.linuxvm.hostCopiesUnread", "error", err.Error())))
	}
	ours, _ := HostCopyNames(scan)
	others := OtherCopyCommands(scan)
	e.mu.Lock()
	e.oursPending = len(ours) > 0
	if len(scan.Skipped) > 0 {
		// Not a refusal: Desktop cannot read those sockets, so it names them
		// as not checked.
		e.hostNote = i18n.T("go.linuxvm.socketsSkipped", "sockets", strings.Join(scan.Skipped, ", "))
	}
	e.mu.Unlock()
	var refusals []string
	if len(ours) > 0 {
		refusals = append(refusals, i18n.T("go.linuxvm.hostCopies", "names", strings.Join(ours, ", ")))
	}
	if len(others) > 0 {
		refusals = append(refusals, i18n.T("go.linuxvm.hostCopiesOther", "commands", strings.Join(others, "; ")))
	}
	if len(refusals) > 0 {
		return end(errors.New(strings.Join(refusals, " ")))
	}
	path, err := e.writeScript()
	if err != nil {
		return end(errors.New(i18n.T("go.linuxvm.cacheFailed", "error", err.Error())))
	}
	cmd, err := InstallCommand(path, r.UID, ScriptSHA256, ScriptCommit)
	if err != nil {
		return end(err)
	}
	e.setAdmin(cmd)
	return end(nil)
}

// writeScript writes the embedded script to <cache>/cashpilot/cashpilot-vm-<sha>
// through a temporary file and a rename, mode 0644. Root reads it through
// sudo, so the owner-only parent folder is no obstacle; root checks the copy
// it runs against the pin anyway.
func (e *Engine) writeScript() (string, error) {
	if err := checkPin(script); err != nil {
		return "", err
	}
	base, err := e.d.CacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "cashpilot")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "cashpilot-vm-"+ScriptSHA256)
	f, err := os.CreateTemp(dir, ".cashpilot-vm-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	_, werr := f.Write(script)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr, os.Chmod(tmp, 0o644)); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return path, nil
}

// Verify reads the guard's last proof. There is no request channel to root:
// a proof that is pending (of another gen) or running is waited for, up to
// VerifyWait, and only a proof of the gen in force counts.
func (e *Engine) Verify(ctx context.Context, progress securevm.Progress) (securevm.Proof, error) {
	p, end, err := e.begin("verify", progress)
	if err != nil {
		return securevm.Proof{}, err
	}
	deadline := e.d.Now().Add(e.d.VerifyWait)
	for {
		r := e.read(ctx)
		st := Map(r)
		in, s := r.Install, r.Status
		if in == nil || in.Phase != PhaseReady || !st.Installed {
			return securevm.Proof{}, end(errors.New(i18n.T("go.linuxvm.notInstalled")))
		}
		if st.UpdateNeeded {
			return securevm.Proof{}, end(errors.New(st.Reason))
		}
		_, why := Freshness(r)
		fresh := why == ""
		if fresh && s.Stopped {
			return securevm.Proof{}, end(errors.New(i18n.T("go.linuxvm.stopped")))
		}
		// Only a proof of the gen in force counts, a leak too: after a
		// leak, Start moves gen, so an older leak may be one Start already
		// lifted.
		if fresh && s.Proof != nil && !s.ProofRunning && s.Proof.Gen == s.Gen {
			return *MapProof(s.Proof), end(nil)
		}
		if !e.d.Now().Before(deadline) {
			// A status that is not fresh keeps its own reason in why.
			switch {
			case fresh && s.Tap == TapDown:
				// The guard starts a proof only with the tap up: say why
				// the guest is cut off instead.
				why = strings.TrimSpace(st.Reason + " " + st.Hint)
			case fresh && r.Worker != nil && !r.Worker.DockerAvailable:
				// The guard starts a proof only once the worker says Docker
				// is ready (proof_if_due, :1923-1930).
				why = i18n.T("go.linuxvm.proofWaitsDocker")
			case fresh:
				why = i18n.T("go.linuxvm.proofTimeout")
			}
			return securevm.Proof{}, end(errors.New(why))
		}
		p(i18n.T("go.linuxvm.waitingProof"), -1)
		select {
		case <-ctx.Done():
			return securevm.Proof{}, end(ctx.Err())
		case <-time.After(e.d.Poll):
		}
	}
}

// wrapper runs `pkexec wrapper verb`. It returns the exit code when the
// script itself ran (or could have), and an error for every exit that means
// it did not: pkexec cancelled, no agent, or the wrapper refusing.
func (e *Engine) wrapper(ctx context.Context, verb string) (stdout, stderr []byte, code int, err error) {
	argv, err := WrapperArgv(verb)
	if err != nil {
		return nil, nil, 0, err
	}
	noAgent := func() error {
		cmd := SudoCommand(verb)
		e.setAdmin(cmd)
		return errors.New(i18n.T("go.linuxvm.noAgent", "command", cmd))
	}
	if _, lerr := e.d.LookPath(argv[0]); lerr != nil {
		return nil, nil, 0, noAgent()
	}
	stdout, stderr, code, rerr := e.d.Run(ctx, argv)
	if rerr != nil {
		if errors.Is(rerr, exec.ErrNotFound) || errors.Is(rerr, os.ErrNotExist) {
			return nil, nil, 0, noAgent()
		}
		return nil, nil, 0, errors.New(i18n.T("go.linuxvm.runFailed", "error", rerr.Error()))
	}
	switch code {
	case exitCancelled:
		return nil, nil, code, errors.New(i18n.T("go.linuxvm.adminCancelled"))
	case exitNoAgent:
		// The wrapper's sh also exits 127 when the script it execs is gone,
		// which a sudo line would not fix.
		if !e.isFile(InstalledScript) || !e.isFile(Wrapper) {
			return nil, nil, code, errors.New(i18n.T("go.linuxvm.brokenInstall"))
		}
		return nil, nil, code, noAgent()
	case exitWrapperUsage, exitWrapperFolder:
		return nil, nil, code, errors.New(i18n.T("go.linuxvm.badWrapper", "code", code))
	}
	return stdout, stderr, code, nil
}

// failed is a script exit other than 0, with its last stderr line.
func failed(code int, stderr []byte) error {
	if line := lastLine(stderr); line != "" {
		return errors.New(i18n.T("go.linuxvm.failed", "code", code, "detail", line))
	}
	return errors.New(i18n.T("go.linuxvm.failedSilent", "code", code))
}

// Start starts the VM through the wrapper; the guard raises its link once
// the fence checks out.
func (e *Engine) Start(ctx context.Context) error { return e.simple(ctx, "start", VerbStart) }

// Stop stops the VM through the wrapper. Its link goes down first.
func (e *Engine) Stop(ctx context.Context) error { return e.simple(ctx, "stop", VerbStop) }

func (e *Engine) simple(ctx context.Context, action, verb string) error {
	_, end, err := e.begin(action, nil)
	if err != nil {
		return err
	}
	_, stderr, code, err := e.wrapper(ctx, verb)
	if err != nil {
		return end(err)
	}
	if code != 0 {
		return end(failed(code, stderr))
	}
	return end(nil)
}

// Undo runs the wrapper's remove and reports what it removed, kept and left.
// Its result counts only after an exit of 0 or 1: remove's own stdout; when
// that is there but does not parse, a remove.json that is not the one there
// before this Undo (an older one stays until the next boot). An empty stdout
// is no result of this run's. Then the last stderr line.
func (e *Engine) Undo(ctx context.Context, progress securevm.Progress) (securevm.RemoveResult, error) {
	p, end, err := e.begin("undo", progress)
	if err != nil {
		return securevm.RemoveResult{}, err
	}
	// Another user's VM, or one whose owner cannot be read, is not this
	// user's to remove: the page offers no Undo then, and Undo refuses too.
	if st := Map(e.read(ctx)); !st.Available {
		return securevm.RemoveResult{}, end(errors.New(st.Unavailable))
	}
	p(i18n.T("go.linuxvm.removing"), -1)
	// Note remove.json's identity before pkexec runs or the sudo line shows.
	before := noteFile(e.path(RemoveFile))
	stdout, stderr, code, err := e.wrapper(ctx, VerbRemove)
	if err != nil {
		// The page shows the sudo line when pkexec could not ask: keep what
		// was noted, so the result of that line shows once the user runs it.
		// The baseline and the finished state (what end writes) go out under
		// one lock, so a Status read can never take that line's result
		// before this error is written over it.
		e.mu.Lock()
		if e.admin == SudoCommand(VerbRemove) {
			e.removeBefore = &before
		}
		e.busy, e.step, e.fraction = "", "", -1
		e.lastErr = err.Error()
		e.mu.Unlock()
		return securevm.RemoveResult{}, err
	}
	if code == 0 || code == 1 {
		if res, ok := e.removeResult(before, stdout); ok {
			out := pageRemoval(res)
			if len(res.Left) == 0 {
				// The VM is gone, with every earner in it.
				e.clearRecords()
			}
			if len(res.Left) > 0 {
				return out, end(errors.New(i18n.T("go.linuxvm.leftBehind")))
			}
			if code != 0 {
				return out, end(failed(code, stderr))
			}
			return out, end(nil)
		}
	}
	if code == 0 {
		return securevm.RemoveResult{}, end(errors.New(i18n.T("go.linuxvm.noResult")))
	}
	if code == 1 {
		// No result: remove died before it wrote one. While the install lock
		// is held, an install, another remove or a Start still runs, whatever the
		// script's message says (:4152).
		if held, lerr := e.d.LockHeld(e.path(InstallLock)); lerr == nil && held {
			return securevm.RemoveResult{}, end(errors.New(i18n.T("go.linuxvm.otherRunning")))
		}
	}
	return securevm.RemoveResult{}, end(failed(code, stderr))
}

// pageRemoval is remove's result as the page shows it: each kept item is
// "<what>: <undo>".
func pageRemoval(res RemoveJSON) securevm.RemoveResult {
	out := securevm.RemoveResult{Removed: res.Removed, Left: res.Left, Kept: []string{}}
	for _, k := range res.Kept {
		out.Kept = append(out.Kept, k.What+": "+k.Undo)
	}
	return out
}

// removeResult is this run's result: remove --json's stdout, which only this
// run printed. With --json every message goes to stderr (:4150) and die
// writes only there, so an empty stdout means this run printed no result,
// and a remove.json found then is another run's. remove.json counts only
// when stdout is there but does not parse: this run reached
// desktop_remove_result, which writes the file just before it prints
// (:4129, :4134), and then only when its identity changed since before.
func (e *Engine) removeResult(before fileID, stdout []byte) (RemoveJSON, bool) {
	out := bytes.TrimSpace(stdout)
	if len(out) == 0 {
		return RemoveJSON{}, false
	}
	if res, err := ParseRemove(out); err == nil {
		return res, true
	}
	res, _, ok := e.removeFile(before)
	return res, ok
}

// removeFile is remove.json's result when its identity changed since
// before, with the identity of the file it read.
func (e *Engine) removeFile(before fileID) (RemoveJSON, fileID, bool) {
	b, fi, err := readRoot(e.path(RemoveFile))
	if err != nil {
		return RemoveJSON{}, fileID{}, false
	}
	id := idOf(fi)
	if !id.changedFrom(before) {
		return RemoveJSON{}, fileID{}, false
	}
	if res, err := ParseRemove(b); err == nil {
		return res, id, true
	}
	return RemoveJSON{}, fileID{}, false
}

// OpenScreen: the Linux guest has no screen (Status.NoScreen).
func (e *Engine) OpenScreen(context.Context, string) error {
	return errors.New(i18n.T("go.linuxvm.noScreen"))
}

// HostCopyNames are the names of the host copies Desktop made, and of the
// others, each sorted and once. The page names the others with
// OtherCopyCommands, which says how to remove each from its engine.
func HostCopyNames(scan allow.Scan) (ours, others []string) {
	for _, c := range scan.Copies {
		if c.Ours {
			ours = append(ours, c.Name)
		} else {
			others = append(others, c.Name)
		}
	}
	slices.Sort(ours)
	slices.Sort(others)
	return slices.Compact(ours), slices.Compact(others)
}

// OtherCopyCommands are the copies made outside CashPilot, each as
// "<name>: <command>" with the command that removes it, sorted and once.
// The command removes the listed container by its ID, which no later
// container takes, and names the engine the list read, so a terminal whose
// DOCKER_HOST or context differs from Desktop's still reaches that engine.
// A copy on a unix socket gets docker -H with that socket, or podman --url
// on a podman.sock or when one of Podman's paths led to it. A copy of the resolved engine over tcp gets docker
// --config and --context with the context that named it and the config
// folder that holds it, or docker -H with the address and the TLS files
// of DOCKER_CERT_PATH Desktop used, from their absolute folder, so the
// command works from any working directory. A context with no TLS of its
// own that Desktop reached with those files gets docker -H too: the CLI
// reads only a context's own TLS, and would speak plain HTTP there. Each docker -H runs with
// DOCKER_TLS and DOCKER_TLS_VERIFY unset unless it verifies, so a
// terminal's own cannot turn on TLS, or its check, that Desktop did not
// use. TLS without the check names an empty CA file, so the CLI does not
// open a ca.pem that Desktop never read. An address with a character a
// shell reads is quoted.
func OtherCopyCommands(scan allow.Scan) []string {
	var out []string
	for _, c := range scan.Copies {
		if c.Ours {
			continue
		}
		out = append(out, c.Name+": "+removeCommand(c))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// removeCommand is the command that removes copy c from its engine.
func removeCommand(c allow.HostCopy) string {
	target := c.ID
	if target == "" {
		target = c.Name
	}
	rm := " rm -f " + shellWord(target)
	addr := c.Addr
	if addr == "" {
		addr = c.Engine
	}
	if sock, ok := strings.CutPrefix(addr, "unix://"); ok {
		if c.Podman || isPodmanSocket(sock) {
			return "podman --url " + shellWord(addr) + rm
		}
		// Desktop ignores DOCKER_TLS and DOCKER_TLS_VERIFY on a socket, but
		// the docker CLI turns TLS on with them and then cannot reach it.
		return "env -u DOCKER_TLS -u DOCKER_TLS_VERIFY docker -H " + shellWord(addr) + rm
	}
	if c.Context != "" && c.CertPath == "" {
		cmd := "docker"
		if c.Config != "" {
			cmd += " --config " + shellWord(c.Config)
		}
		return cmd + " --context " + shellWord(c.Context) + rm
	}
	if addr == "" {
		return "docker" + rm
	}
	file := func(base string) string { return shellWord(path.Join(c.CertPath, base)) }
	if c.CertPath != "" && c.TLSVerify {
		return "docker -H " + shellWord(addr) + " --tlsverify --tlscacert " + file("ca.pem") +
			" --tlscert " + file("cert.pem") + " --tlskey " + file("key.pem") + rm
	}
	// The docker CLI turns TLS on when DOCKER_TLS or DOCKER_TLS_VERIFY is
	// set, and checks the engine's certificate with the second.
	cmd := "env -u DOCKER_TLS -u DOCKER_TLS_VERIFY docker -H " + shellWord(addr)
	if c.CertPath != "" {
		// Without --tlscacert the CLI opens ca.pem in the terminal's
		// DOCKER_CERT_PATH, or in ~/.docker, even when it does not check,
		// and stops when that file is missing. Desktop reads no CA when it
		// does not check, so its folder may have none: an empty value
		// names no CA file.
		cmd += " --tls --tlscacert '' --tlscert " + file("cert.pem") + " --tlskey " + file("key.pem")
	}
	return cmd + rm
}

// isPodmanSocket reports a socket Podman serves: one of Podman's own paths,
// or any socket named podman.sock.
func isPodmanSocket(sock string) bool {
	return path.Base(sock) == "podman.sock" || slices.Contains(dockerhost.PodmanCandidates(), sock)
}

// shellWord is s as one shell word: unchanged when every character is one
// a shell reads as itself, single-quoted otherwise.
func shellWord(s string) string {
	if s != "" && strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789/._:@%+=,-") == "" {
		return s
	}
	return shQuote(s)
}
