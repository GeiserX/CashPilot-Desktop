package winvm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
)

// Engine is the Windows Secure VM as the app sees it. It runs as the user.
// Install, Verify and Undo each raise one Windows admin prompt, which runs a
// bootstrap (setup.ps1, remove.ps1) behind runtime.SecureVMStub; the bootstrap
// runs this exe's elevated roles (--vm-setup, --vm-remove), and all the work
// is Build and Remove. Between actions the app only reads the files the guard
// and setup leave in the data folder.
//
// Earners are installed by hand in the VM window (DESKTOP-VM §11, Phase 2a),
// so Place is not offered, and the guard alone starts the VM.
type Engine struct {
	d EngineDeps

	mu       sync.Mutex
	busy     string
	step     string
	fraction float64
	lastErr  string
	media    *Media
}

// EngineDeps is what the engine works with. Every side effect goes through it.
type EngineDeps struct {
	Names Names
	// Exe is this app's executable; setup copies it into the guard folder.
	Exe string
	// TempDir is where the bootstrap and the params file wait for the admin
	// step. Each action uses a fresh private folder in it and deletes it.
	TempDir string
	// Elevate runs a script behind the Windows admin prompt
	// (runtime.RunElevatedContext).
	Elevate func(ctx context.Context, script string) (runtime.ElevatedResult, error)
	// UserSID is the account running the app, for Hyper-V Administrators.
	UserSID func() (string, error)
	// Passwords keeps the guest accounts' passwords between actions.
	Passwords PasswordStore
	// Images lists the editions of a Windows ISO.
	Images func(ctx context.Context, iso string) ([]WIMImage, error)
	// Host is the last reading of whether this PC can host the VM.
	Host func() HostVerdict
	// Console opens the VM's window (vmconnect).
	Console func(ctx context.Context, vm string) error
	Now     func() time.Time
	// Dir is where the engine reads the data folder; "" is Names.DataDir.
	Dir string
	// Stub writes the admin script; nil is SecureVMStub.Build.
	Stub func(runtime.SecureVMStub) (string, error)
	// Poll is how often a running action reads setup.log; 0 is 3 s.
	Poll time.Duration
}

// PasswordStore keeps the guest accounts' passwords (the OS keyring).
type PasswordStore interface {
	Get() (admin, earner string, err error) // "", "", nil when none is kept
	Set(admin, earner string) error
	Delete() error
}

// Media is the Windows the VM installs: the ISO, the edition and its key.
type Media struct {
	ISO        string
	Edition    string
	ProductKey string
	ImageIndex int
}

// NewEngineWith is an engine over d.
func NewEngineWith(d EngineDeps) *Engine {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Poll <= 0 {
		d.Poll = 3 * time.Second
	}
	if d.Dir == "" {
		d.Dir = d.Names.DataDir
	}
	if d.Stub == nil {
		d.Stub = runtime.SecureVMStub.Build
	}
	return &Engine{d: d, fraction: -1}
}

var _ securevm.Engine = (*Engine)(nil)

// Exit codes of the admin step, besides 0.
const exitProofFailed = 3 // vmExitProofFailed: built, but the proof did not pass

// statusStale is how old status.json may be before the guard counts as not
// running: it writes every GuardInterval.
const statusStale = 5 * GuardInterval

// The VM's measured cost (DESKTOP-VM §4): static memory, two cores, a 128 GiB
// dynamic disk, and the 7.8 GB ISO the user downloads first.
var windowsCost = securevm.Cost{MemoryGB: float64(DefaultGuestMemory) / float64(GiB), Cores: 2, DiskGB: 128, DownloadGB: 7.8}

func (e *Engine) file(name string) string { return filepath.Join(e.d.Dir, name) }

func (e *Engine) exists(name string) bool {
	_, err := os.Lstat(e.file(name))
	return err == nil
}

// SetMedia checks the Windows the VM will install and keeps it for Install:
// the ISO must list the edition, and the key must look like a key. The key
// stays in memory only, until Install hands it to setup.
func (e *Engine) SetMedia(ctx context.Context, iso, edition, key string) error {
	key = strings.ToUpper(strings.TrimSpace(key))
	iso = strings.TrimSpace(iso)
	if !winPathRe.MatchString(iso) || strings.Contains(iso, "..") || !strings.HasSuffix(strings.ToLower(iso), ".iso") {
		return errors.New(i18n.T("go.winvm.engine.badISO"))
	}
	if !productKeyRe.MatchString(key) {
		return errors.New(i18n.T("go.winvm.engine.badKey"))
	}
	if _, ok := editionIDs[edition]; !ok {
		return errors.New(i18n.T("go.winvm.engine.noEdition"))
	}
	images, err := e.d.Images(ctx, iso)
	if err != nil {
		return errors.New(i18n.T("go.winvm.engine.readISO", "error", err.Error()))
	}
	idx, err := PickImage(images, edition)
	if err != nil {
		return errors.New(i18n.T("go.winvm.engine.noEdition"))
	}
	e.mu.Lock()
	e.media = &Media{ISO: iso, Edition: edition, ProductKey: key, ImageIndex: idx}
	e.mu.Unlock()
	return nil
}

// begin marks an action as running; only one runs at a time.
func (e *Engine) begin(action string, progress securevm.Progress) (securevm.Progress, func(error) error, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.busy != "" {
		return nil, nil, errors.New(i18n.T("go.macvm.busy", "action", e.busy))
	}
	e.busy, e.step, e.fraction, e.lastErr = action, "", -1, ""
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
		e.busy, e.step, e.fraction = "", "", -1
		if err != nil {
			e.lastErr = err.Error()
		}
		e.mu.Unlock()
		return err
	}
	return p, end, nil
}

// Status reads the files in the data folder. It changes nothing.
func (e *Engine) Status(context.Context) securevm.Status {
	st := securevm.Status{
		Platform: "windows", Available: true, Network: securevm.NetAbsent, Fence: securevm.FenceUnproven,
		Fraction: -1, Cost: windowsCost,
	}
	e.mu.Lock()
	st.Busy, st.Step, st.Fraction, st.LastError = e.busy, e.step, e.fraction, e.lastErr
	mediaSet := e.media != nil
	e.mu.Unlock()

	planned := e.exists(PlanFile)
	editable, required := e.installMedia(planned)
	st.MediaEditable, st.NeedsMedia = editable, required && !mediaSet
	proof, proofErr := e.readProof()
	if !planned {
		if v := e.host(); v.Eligible == No {
			st.Available, st.Unavailable = false, hostReason(v.Reason)
		}
		// Setup copies the guard exe before it writes a plan, so a setup that
		// stopped that early leaves it; Undo clears it.
		st.Leftovers = e.exists(filepath.Join("guard", "CashPilot-guard.exe"))
		return st
	}
	// A plan with no proof is a build that stopped before its proof: Install
	// runs again from where it was, and Undo clears it.
	st.Installed = proofErr == nil && !required
	st.Leftovers = !st.Installed
	if st.Installed {
		st.Proof = &proof
	}
	st.Proving = e.exists(LockFile)

	s, err := e.readStatus()
	switch {
	case err != nil:
		st.Fence, st.Reason = securevm.FenceUnknown, i18n.T("go.winvm.engine.guardSilent")
	case s.ReadOnly():
		st.Fence, st.Reason = securevm.FenceUnknown, i18n.T("go.winvm.engine.guardSilent")
		st.UpdateNeeded = true
	default:
		st.Network, st.Fence, st.Reason = s.Network, s.Fence, s.Reason
		st.ProvedAt, st.Blocked, st.BlockedSince = s.ProvedAt, s.Blocked, s.BlockedSince
		for _, c := range s.Changes {
			st.Changes = append(st.Changes, fmt.Sprintf("%s: want %s, got %s", c.Field, c.Want, c.Got))
		}
		if e.d.Now().Sub(s.WrittenAt) > statusStale {
			st.Fence, st.Reason = securevm.FenceUnknown, i18n.T("go.winvm.engine.guardSilent")
		}
	}
	return st
}

func (e *Engine) host() HostVerdict {
	if e.d.Host == nil {
		return HostVerdict{Eligible: Unknown}
	}
	return e.d.Host()
}

// hostReason is the one line for a PC that cannot host the VM.
func hostReason(reason string) string {
	switch reason {
	case HostHomeEdition:
		return i18n.T("go.winvm.engine.needsPro")
	case HostWindows10:
		return i18n.T("go.winvm.engine.needsWindows11")
	case HostArm:
		return i18n.T("go.winvm.engine.needsX64")
	}
	return i18n.T("go.securevm.unavailable")
}

// installMedia reports whether the user can edit media and whether setup
// requires it. The app can read the stage file without opening its private plan.
func (e *Engine) installMedia(planned bool) (editable, required bool) {
	if !planned {
		return true, true
	}
	stage, _ := readCapped(e.file(installStageFile), 16, true)
	switch string(stage) {
	case installNeedsVM:
		return true, true
	case installHasVM:
		return false, false
	}
	// Previous installs did not publish a stage. If their plan is private
	// and there's no proof yet, allow media on retry without requiring it.
	if plan, err := loadPlanFile(e.file(PlanFile)); err == nil {
		missing := plan.VMID == ""
		return missing, missing
	}
	return !e.exists(ProofFile), false
}

// readStatus reads the guard's status.json, which only SYSTEM and
// Administrators may write.
func (e *Engine) readStatus() (Status, error) {
	b, err := readCapped(e.file(StatusFile), maxStatusBytes, true)
	if err != nil {
		return Status{}, err
	}
	return ParseStatus(b)
}

// readProof reads setup's proof.json.
func (e *Engine) readProof() (securevm.Proof, error) {
	b, err := readCapped(e.file(ProofFile), maxStatusBytes, true)
	if err != nil {
		return securevm.Proof{}, err
	}
	var doc proofDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		return securevm.Proof{}, err
	}
	p := securevm.Proof{At: doc.At, Green: doc.Green, Why: doc.Reason}
	for _, s := range doc.Steps {
		p.Steps = append(p.Steps, securevm.ProofStep{ID: string(s.ID), Kind: string(s.Kind), Outcome: string(s.Outcome), Detail: s.Detail})
	}
	return p, nil
}

// Install builds the VM, or finishes or repairs the one there is, and proves
// its fence. A first install needs SetMedia.
func (e *Engine) Install(ctx context.Context, progress securevm.Progress) error {
	p, end, err := e.begin("install", progress)
	if err != nil {
		return err
	}
	e.mu.Lock()
	m := e.media
	e.mu.Unlock()
	editable, required := e.installMedia(e.exists(PlanFile))
	if required && m == nil {
		return end(errors.New(i18n.T("go.winvm.engine.needsMedia")))
	}
	if !editable {
		m = nil // A recorded VM is repaired without the ISO or product key.
	}
	err = e.runSetup(ctx, m, p)
	if err == nil {
		e.mu.Lock()
		e.media = nil
		e.mu.Unlock()
	}
	return end(err)
}

// Verify runs setup again on the VM there is: Repair keeps every object and
// proves the fence afresh.
func (e *Engine) Verify(ctx context.Context, progress securevm.Progress) (securevm.Proof, error) {
	p, end, err := e.begin("verify", progress)
	if err != nil {
		return securevm.Proof{}, err
	}
	if !e.exists(PlanFile) {
		return securevm.Proof{}, end(errors.New(i18n.T("securevm.network.absent")))
	}
	err = e.runSetup(ctx, nil, p)
	proof, perr := e.readProof()
	if err == nil && perr != nil {
		err = perr
	}
	return proof, end(err)
}

// runSetup runs setup.ps1 behind one admin prompt. m is nil for a Repair.
func (e *Engine) runSetup(ctx context.Context, m *Media, progress securevm.Progress) error {
	admin, earner, err := e.passwords()
	if err != nil {
		return err
	}
	sid, err := e.d.UserSID()
	if err != nil {
		return err
	}
	sp := SetupParams{Version: SetupParamsVersion, AdminPassword: admin, EarnerPassword: earner, UserSID: sid,
		// The install screen says the network this PC is on now becomes the
		// one the VM earns on; a metered one is never approved.
		ApproveNetwork: true}
	if m != nil {
		sp.ISO, sp.ImageIndex, sp.ProductKey = m.ISO, m.ImageIndex, m.ProductKey
	}
	raw, err := json.Marshal(sp)
	if err != nil {
		return err
	}
	if _, err := ParseSetupParams(raw); err != nil {
		return err
	}
	tp, tn := splitTask(e.d.Names.GuardTask)
	return e.elevate(ctx, SetupBootstrap(), raw, func(exe, exeHash, params, paramsHash string) [][2]string {
		return [][2]string{{"Exe", exe}, {"ExeHash", exeHash}, {"DataDir", e.d.Names.DataDir},
			{"TaskPath", tp}, {"TaskName", tn}, {"Params", params}, {"ParamsHash", paramsHash}}
	}, setupLogFile, progress)
}

// setupLogFile and removeLogFile are the logs the elevated roles keep in the
// data folder (vm_setup.go).
const (
	setupLogFile  = "setup.log"
	removeLogFile = "remove.log"
)

// elevate writes the bootstrap (and params, when there are any) to a private
// temporary folder, runs the stub behind the admin prompt, and follows log
// while it runs.
func (e *Engine) elevate(ctx context.Context, bs Bootstrap, params []byte, args func(exe, exeHash, params, paramsHash string) [][2]string, log string, progress securevm.Progress) error {
	exeHash, err := fileSHA256(e.d.Exe)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(e.d.TempDir, "cashpilot-vm-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	script := filepath.Join(dir, bs.Name)
	if err := os.WriteFile(script, bs.Text, 0o600); err != nil {
		return err
	}
	var pp, ph string
	if params != nil {
		pp = filepath.Join(dir, "params.json")
		if err := os.WriteFile(pp, params, 0o600); err != nil {
			return err
		}
		s := sha256.Sum256(params)
		ph = strings.ToUpper(hex.EncodeToString(s[:]))
	}
	stub, err := e.d.Stub(runtime.SecureVMStub{
		DataDir: e.d.Names.DataDir, Script: script, ScriptName: bs.Name, ScriptSHA256: bs.SHA256,
		Args: args(e.d.Exe, exeHash, pp, ph),
	})
	if err != nil {
		return err
	}
	stop := e.follow(ctx, e.file(log), progress)
	_, err = e.d.Elevate(ctx, stub)
	stop()
	return elevatedError(err, log)
}

// follow shows the last line of log as the step until stop is called. It
// shows only what was added after it started.
func (e *Engine) follow(ctx context.Context, log string, progress securevm.Progress) (stop func()) {
	var start int64
	if fi, err := os.Stat(log); err == nil {
		start = fi.Size()
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(e.d.Poll)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if line := lastLine(log, start); line != "" && progress != nil {
					progress(line, -1)
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

// lastLine is the last non-empty line written to path after offset, without
// the log's timestamp.
func lastLine(path string, offset int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return ""
	}
	var last string
	sc := bufio.NewScanner(io.LimitReader(f, 1<<20))
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			last = l
		}
	}
	// log.LstdFlags: "2006/01/02 15:04:05 message".
	if len(last) > 20 && last[4] == '/' && last[13] == ':' {
		last = last[20:]
	}
	return last
}

// elevatedError turns the admin step's ending into words for the user.
func elevatedError(err error, log string) error {
	if err == nil {
		return nil
	}
	var exit interface{ ExitCode() int }
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case runtime.ExitCancelled:
			return errors.New(i18n.T("go.winvm.outcome.cancelled"))
		case exitProofFailed:
			return fmt.Errorf("%s: %w", i18n.T("go.winvm.engine.proofFailed"), ErrProofFailed)
		default:
			return errors.New(i18n.T("go.winvm.engine.failed", "code", exit.ExitCode(), "log", log))
		}
	}
	return err
}

// Undo removes the VM and everything setup made, behind one admin prompt.
func (e *Engine) Undo(ctx context.Context, progress securevm.Progress) (securevm.RemoveResult, error) {
	p, end, err := e.begin("undo", progress)
	if err != nil {
		return securevm.RemoveResult{}, err
	}
	tp, tn := splitTask(e.d.Names.GuardTask)
	err = e.elevate(ctx, RemoveBootstrap(), nil, func(exe, exeHash, _, _ string) [][2]string {
		return [][2]string{{"Exe", exe}, {"ExeHash", exeHash}, {"DataDir", e.d.Names.DataDir}, {"TaskPath", tp}, {"TaskName", tn}}
	}, removeLogFile, p)
	if err != nil {
		// Remove writes remove.log only when it did not finish.
		return e.removeReport(), end(err)
	}
	// A Remove that finished writes no report, so the two things it always
	// leaves on purpose are named here (remove.go keeps them, with how).
	res := securevm.RemoveResult{Removed: []string{i18n.T("go.winvm.engine.removedAll")}, Kept: []string{i18n.T("go.winvm.engine.keptByHand")}}
	return res, end(e.d.Passwords.Delete())
}

// removeReport is the last block of remove.log: what Remove removed, kept and
// left, and why.
func (e *Engine) removeReport() securevm.RemoveResult {
	b, err := readCapped(e.file(removeLogFile), 1<<20, true)
	if err != nil {
		return securevm.RemoveResult{}
	}
	if i := bytes.LastIndex(b, []byte(" remove:\n")); i >= 0 {
		b = b[i:]
	}
	var r securevm.RemoveResult
	for _, l := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(l, "removed: "):
			r.Removed = append(r.Removed, strings.TrimPrefix(l, "removed: "))
		case strings.HasPrefix(l, "kept: "):
			r.Kept = append(r.Kept, strings.TrimPrefix(l, "kept: "))
		case strings.HasPrefix(l, "left: "):
			r.Left = append(r.Left, strings.TrimPrefix(l, "left: "))
		}
	}
	return r
}

// Place is Phase 3 on Windows: earners go in by hand in the VM window.
func (e *Engine) Place(context.Context, string, securevm.Placement, securevm.Progress) error {
	return errors.New(i18n.T("go.winvm.engine.byHand"))
}

// OpenScreen opens the VM's window. Earners are installed and signed in by
// hand there, so slug picks nothing.
func (e *Engine) OpenScreen(ctx context.Context, _ string) error {
	if !e.exists(PlanFile) {
		return errors.New(i18n.T("securevm.network.absent"))
	}
	return e.d.Console(ctx, e.d.Names.VM)
}

// Start and Stop belong to the guard on Windows: it starts the VM when
// Windows starts, and only once the live fence is the proven one.
func (e *Engine) Start(context.Context) error {
	return errors.New(i18n.T("go.winvm.engine.guardStarts"))
}

// Stop: see Start.
func (e *Engine) Stop(context.Context) error {
	return errors.New(i18n.T("go.winvm.engine.guardStarts"))
}

// passwords returns the kept guest passwords, or makes and keeps new ones.
func (e *Engine) passwords() (admin, earner string, err error) {
	admin, earner, err = e.d.Passwords.Get()
	if err != nil {
		return "", "", err
	}
	if admin != "" && earner != "" {
		return admin, earner, nil
	}
	if admin, err = newPassword(); err != nil {
		return "", "", err
	}
	if earner, err = newPassword(); err != nil {
		return "", "", err
	}
	if err := e.d.Passwords.Set(admin, earner); err != nil {
		return "", "", err
	}
	return admin, earner, nil
}

const passwordChars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// newPassword is 32 random letters and digits: no character the answer file
// or PowerShell would treat specially.
func newPassword() (string, error) {
	b := make([]byte, 32)
	max := big.NewInt(int64(len(passwordChars)))
	for i := range b {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b[i] = passwordChars[n.Int64()]
	}
	return string(b), nil
}

// splitTask splits `\CashPilot\VMGuard` into its path and name.
func splitTask(task string) (path, name string) {
	i := strings.LastIndex(task, `\`)
	return task[:i+1], task[i+1:]
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), nil
}
