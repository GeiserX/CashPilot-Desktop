package winvm

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
)

type memPasswords struct {
	admin, earner string
	deleted       bool
	getErr        error
}

func (m *memPasswords) Get() (string, string, error) { return m.admin, m.earner, m.getErr }
func (m *memPasswords) Set(a, e string) error        { m.admin, m.earner = a, e; return nil }
func (m *memPasswords) Delete() error                { m.admin, m.earner, m.deleted = "", "", true; return nil }

type engineExit int

func (e engineExit) Error() string { return "exit status" }
func (e engineExit) ExitCode() int { return int(e) }

// engineLab is an engine over a temporary data folder, with an admin step
// that records what it was asked to run and does what the test says.
type engineLab struct {
	t      *testing.T
	dir    string
	pw     *memPasswords
	stubs  []runtime.SecureVMStub
	params []SetupParams
	run    func(stub runtime.SecureVMStub) error
	now    time.Time
	images []WIMImage
	opened []string
	e      *Engine
}

func newEngineLab(t *testing.T) *engineLab {
	t.Helper()
	l := &engineLab{t: t, dir: t.TempDir(), pw: &memPasswords{}, now: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)}
	exe := filepath.Join(t.TempDir(), "CashPilot.exe")
	if err := os.WriteFile(exe, []byte("exe"), 0o600); err != nil {
		t.Fatal(err)
	}
	l.images = []WIMImage{{Index: 1, EditionID: "Core", Name: "Windows 11 Home"}, {Index: 6, EditionID: "Professional", Name: "Windows 11 Pro"}}
	l.e = NewEngineWith(EngineDeps{
		Names: ProductNames(), Dir: l.dir, Exe: exe, TempDir: t.TempDir(),
		UserSID:   func() (string, error) { return "S-1-5-21-1-2-3-1001", nil },
		Passwords: l.pw,
		Images:    func(context.Context, string) ([]WIMImage, error) { return l.images, nil },
		Console:   func(_ context.Context, vm string) error { l.opened = append(l.opened, vm); return nil },
		Now:       func() time.Time { return l.now },
		Poll:      time.Millisecond,
		Stub: func(s runtime.SecureVMStub) (string, error) {
			l.stubs = append(l.stubs, s)
			return "stub", nil
		},
		Elevate: func(context.Context, string) (runtime.ElevatedResult, error) {
			s := l.stubs[len(l.stubs)-1]
			// The script and the params wait in the temporary folder while the
			// admin step runs, with the hashes the stub checks.
			text, err := os.ReadFile(s.Script)
			if err != nil {
				t.Fatalf("the bootstrap is not on disk during the admin step: %v", err)
			}
			if s.ScriptName == "setup.ps1" {
				if string(text) != string(SetupBootstrap().Text) || s.ScriptSHA256 != SetupBootstrap().SHA256 {
					t.Error("setup.ps1 on disk is not the embedded bootstrap")
				}
				raw, err := os.ReadFile(arg(s, "Params"))
				if err != nil {
					t.Fatalf("the params file is not on disk during the admin step: %v", err)
				}
				sp, err := ParseSetupParams(raw)
				if err != nil {
					t.Fatal(err)
				}
				l.params = append(l.params, sp)
			}
			if l.run == nil {
				return runtime.ElevatedResult{}, nil
			}
			return runtime.ElevatedResult{}, l.run(s)
		},
	})
	return l
}

func arg(s runtime.SecureVMStub, name string) string {
	for _, a := range s.Args {
		if a[0] == name {
			return a[1]
		}
	}
	return ""
}

func (l *engineLab) write(name string, v any) {
	l.t.Helper()
	var b []byte
	switch x := v.(type) {
	case string:
		b = []byte(x)
	default:
		var err error
		if b, err = json.Marshal(v); err != nil {
			l.t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(l.dir, name), b, 0o644); err != nil {
		l.t.Fatal(err)
	}
}

// built leaves what a setup that finished leaves: the plan, a green proof
// and the guard's status.
func (l *engineLab) built() {
	l.write(PlanFile, "{}")
	l.write(ProofFile, proofDoc{Version: 1, At: l.now, Green: true, Reason: "every step passed",
		Steps: []StepResult{{ID: "red1-lan", Kind: Red, Outcome: WentRed}, {ID: "green", Kind: Green, Outcome: StayedGreen}}})
	n := uint64(7)
	l.write(StatusFile, Status{Version: StatusVersion, WrittenAt: l.now, VM: "CashPilot-VM", Network: NetConnected, Fence: FenceHeld,
		ProvedAt: l.now, Blocked: &n, BlockedSince: l.now, Changes: []Change{}})
}

func TestFirstInstallNeedsTheWindowsMedia(t *testing.T) {
	l := newEngineLab(t)
	st := l.e.Status(context.Background())
	if !st.Available || st.Installed || !st.NeedsMedia || st.Platform != "windows" {
		t.Fatalf("fresh status = %+v, want available, not installed, needs media", st)
	}
	if err := l.e.Install(context.Background(), nil); err == nil {
		t.Fatal("Install with no ISO and no VM ran")
	}
	if len(l.stubs) != 0 {
		t.Fatal("Install raised the admin prompt with no ISO")
	}
}

func TestSetMediaPicksTheEditionsIndex(t *testing.T) {
	l := newEngineLab(t)
	ctx := context.Background()
	for _, bad := range []struct{ iso, edition, key string }{
		{`relative\win.iso`, EditionPro, "ABCDE-ABCDE-ABCDE-ABCDE-ABCDE"},
		{`C:\win.img`, EditionPro, "ABCDE-ABCDE-ABCDE-ABCDE-ABCDE"},
		{`C:\win.iso`, EditionPro, "ABCDE-ABCDE"},
		{`C:\win.iso`, "enterprise", "ABCDE-ABCDE-ABCDE-ABCDE-ABCDE"},
	} {
		if err := l.e.SetMedia(ctx, bad.iso, bad.edition, bad.key); err == nil {
			t.Errorf("SetMedia(%q, %q, %q) took it", bad.iso, bad.edition, bad.key)
		}
	}
	l.images = []WIMImage{{Index: 1, EditionID: "Core"}}
	if err := l.e.SetMedia(ctx, `C:\win.iso`, EditionPro, "ABCDE-ABCDE-ABCDE-ABCDE-ABCDE"); err == nil {
		t.Error("SetMedia took a Pro key for an ISO with no Pro edition")
	}
	l.images = []WIMImage{{Index: 1, EditionID: "Core"}, {Index: 6, EditionID: "Professional"}}
	if err := l.e.SetMedia(ctx, `C:\Users\me\Downloads\Win11.iso`, EditionPro, " abcde-abcde-abcde-abcde-abcde "); err != nil {
		t.Fatal(err)
	}
	if st := l.e.Status(ctx); st.NeedsMedia {
		t.Error("status still asks for the media after SetMedia")
	}
	if err := l.e.Install(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if len(l.params) != 1 {
		t.Fatalf("setup ran %d times, want 1", len(l.params))
	}
	sp := l.params[0]
	if sp.ISO != `C:\Users\me\Downloads\Win11.iso` || sp.ImageIndex != 6 || sp.ProductKey != "ABCDE-ABCDE-ABCDE-ABCDE-ABCDE" {
		t.Errorf("params = iso %q index %d key %q", sp.ISO, sp.ImageIndex, sp.ProductKey)
	}
	if sp.UserSID != "S-1-5-21-1-2-3-1001" || !sp.ApproveNetwork || sp.Lab != nil {
		t.Errorf("params = sid %q approve %v lab %v", sp.UserSID, sp.ApproveNetwork, sp.Lab)
	}
	if sp.AdminPassword == "" || sp.AdminPassword == sp.EarnerPassword || l.pw.admin != sp.AdminPassword || l.pw.earner != sp.EarnerPassword {
		t.Error("the guest passwords were not made, kept and handed to setup")
	}
	s := l.stubs[0]
	if s.DataDir != `C:\ProgramData\CashPilot` || s.ScriptName != "setup.ps1" || arg(s, "TaskPath") != `\CashPilot\` || arg(s, "TaskName") != "VMGuard" || arg(s, "DataDir") != s.DataDir {
		t.Errorf("stub = %+v", s)
	}
	if len(arg(s, "ExeHash")) != 64 || len(arg(s, "ParamsHash")) != 64 {
		t.Errorf("stub hashes = %q %q", arg(s, "ExeHash"), arg(s, "ParamsHash"))
	}
	// The params hold the key and the passwords: nothing is left behind.
	if _, err := os.Stat(filepath.Dir(s.Script)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the temporary folder with the params is still there: %v", err)
	}
	// A done install forgets the key.
	if st := l.e.Status(ctx); !st.NeedsMedia {
		t.Error("the key stayed in memory after Install")
	}
}

func TestVerifyIsARepairWithTheKeptPasswords(t *testing.T) {
	l := newEngineLab(t)
	l.built()
	l.pw.admin, l.pw.earner = strings.Repeat("a", 32), strings.Repeat("b", 32)
	proof, err := l.e.Verify(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !proof.Green || len(proof.Steps) != 2 || proof.Steps[0].Outcome != securevm.WentRed {
		t.Errorf("proof = %+v", proof)
	}
	sp := l.params[0]
	if sp.ISO != "" || sp.ImageIndex != 0 || sp.ProductKey != "" {
		t.Errorf("a Repair sent media: %+v", sp)
	}
	if sp.AdminPassword != l.pw.admin || sp.EarnerPassword != l.pw.earner {
		t.Error("a Repair did not reuse the kept guest passwords")
	}
}

func TestAdminStepEndingsInWords(t *testing.T) {
	l := newEngineLab(t)
	l.built()
	for code, want := range map[int]string{
		runtime.ExitCancelled: "said no",
		exitProofFailed:       "proof",
		1:                     "1",
	} {
		l.run = func(runtime.SecureVMStub) error { return engineExit(code) }
		_, err := l.e.Verify(context.Background(), nil)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("exit %d: err = %v, want it to mention %q", code, err, want)
		}
		if code == exitProofFailed && !errors.Is(err, ErrProofFailed) {
			t.Error("exit 3 is not ErrProofFailed")
		}
		if st := l.e.Status(context.Background()); st.LastError == "" || st.Busy != "" {
			t.Errorf("after exit %d: busy %q, last error %q", code, st.Busy, st.LastError)
		}
	}
}

func TestStatusReadsTheGuardsFiles(t *testing.T) {
	l := newEngineLab(t)
	l.built()
	st := l.e.Status(context.Background())
	if !st.Installed || st.Leftovers || st.NeedsMedia || st.Network != securevm.NetConnected || st.Fence != securevm.FenceHeld {
		t.Fatalf("status = %+v", st)
	}
	if st.Blocked == nil || *st.Blocked != 7 || st.Proof == nil || !st.Proof.Green {
		t.Errorf("blocked %v proof %+v", st.Blocked, st.Proof)
	}
	// A guard that stopped writing is not a held fence.
	l.now = l.now.Add(statusStale + time.Second)
	if st := l.e.Status(context.Background()); st.Fence != securevm.FenceUnknown || st.Reason == "" {
		t.Errorf("stale status: fence %q reason %q", st.Fence, st.Reason)
	}
	// A plan with no proof is an install that stopped half way.
	if err := os.Remove(filepath.Join(l.dir, ProofFile)); err != nil {
		t.Fatal(err)
	}
	if st := l.e.Status(context.Background()); st.Installed || !st.Leftovers {
		t.Errorf("plan without proof: installed %v leftovers %v", st.Installed, st.Leftovers)
	}
}

func TestStatusOnAPCThatCannotHostTheVM(t *testing.T) {
	l := newEngineLab(t)
	l.e.d.Host = func() HostVerdict { return HostVerdict{Eligible: No, Reason: HostHomeEdition} }
	if st := l.e.Status(context.Background()); st.Available || st.Unavailable == "" {
		t.Errorf("Home PC: available %v, why %q", st.Available, st.Unavailable)
	}
	// An installed VM stays visible, so it can be removed.
	l.built()
	if st := l.e.Status(context.Background()); !st.Available {
		t.Error("an installed VM is hidden because the host reading says no")
	}
}

func TestUndoRemovesAndForgetsThePasswords(t *testing.T) {
	l := newEngineLab(t)
	l.built()
	l.pw.admin, l.pw.earner = "x", "y"
	res, err := l.e.Undo(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := l.stubs[0]
	if s.ScriptName != "remove.ps1" || s.ScriptSHA256 != RemoveBootstrap().SHA256 || arg(s, "Params") != "" || len(s.Args) != 5 {
		t.Errorf("remove stub = %+v", s)
	}
	if !l.pw.deleted || len(res.Removed) == 0 || len(res.Kept) == 0 {
		t.Errorf("deleted %v, result %+v", l.pw.deleted, res)
	}
}

func TestUndoThatDidNotFinishShowsWhatIsLeft(t *testing.T) {
	l := newEngineLab(t)
	l.built()
	l.pw.admin, l.pw.earner = "x", "y"
	l.run = func(runtime.SecureVMStub) error {
		l.write(removeLogFile, "2026/12/03 09:00:00 remove:\nleft: old\n2026/12/04 10:00:00 remove:\nremoved: switch\nkept: NAT CashPilot-VM (used by another VM)\nleft: VM CashPilot-VM: in use\n")
		return engineExit(1)
	}
	res, err := l.e.Undo(context.Background(), nil)
	if err == nil {
		t.Fatal("a Remove that failed reported success")
	}
	if len(res.Removed) != 1 || len(res.Kept) != 1 || len(res.Left) != 1 || res.Left[0] != "VM CashPilot-VM: in use" {
		t.Errorf("result = %+v, want the last block only", res)
	}
	if l.pw.deleted {
		t.Error("a Remove that failed forgot the guest passwords")
	}
}

func TestOneActionAtATimeAndNoPlacement(t *testing.T) {
	l := newEngineLab(t)
	l.built()
	block, release := make(chan struct{}), make(chan struct{})
	l.run = func(runtime.SecureVMStub) error { close(block); <-release; return nil }
	l.pw.admin, l.pw.earner = strings.Repeat("a", 32), strings.Repeat("b", 32)
	done := make(chan error)
	go func() { _, err := l.e.Verify(context.Background(), nil); done <- err }()
	<-block
	if st := l.e.Status(context.Background()); st.Busy != "verify" {
		t.Errorf("busy = %q during Verify", st.Busy)
	}
	if _, err := l.e.Undo(context.Background(), nil); err == nil {
		t.Error("Undo ran while Verify ran")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := l.e.Place(context.Background(), "wipter", securevm.VM, nil); err == nil {
		t.Error("Place is Phase 3 on Windows")
	}
	if err := l.e.Start(context.Background()); err == nil {
		t.Error("Start belongs to the guard")
	}
	if err := l.e.Stop(context.Background()); err == nil {
		t.Error("Stop belongs to the guard")
	}
	if err := l.e.OpenScreen(context.Background(), ""); err != nil || len(l.opened) != 1 || l.opened[0] != "CashPilot-VM" {
		t.Errorf("OpenScreen: %v, opened %v", err, l.opened)
	}
}

func TestFollowShowsTheNewestSetupStep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "setup.log")
	if err := os.WriteFile(path, []byte("2026/12/04 09:00:00 old run\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := f.Stat()
	f.Close()
	if got := lastLine(path, fi.Size()); got != "" {
		t.Errorf("before this run: %q", got)
	}
	af, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = af.WriteString("2026/12/04 10:00:00 install Windows\n2026/12/04 10:01:00 prove the fence\n\n")
	af.Close()
	if got := lastLine(path, fi.Size()); got != "prove the fence" {
		t.Errorf("lastLine = %q", got)
	}
}

func TestNewPasswordsMeetSetupsRule(t *testing.T) {
	a, _ := newPassword()
	b, _ := newPassword()
	if a == b || checkPassword("cpadmin", a) != nil {
		t.Errorf("passwords %q %q", a, b)
	}
}

func TestEachHostReasonHasItsOwnLine(t *testing.T) {
	seen := map[string]string{}
	for _, r := range []string{HostHomeEdition, HostWindows10, HostArm, "something new"} {
		line := hostReason(r)
		if line == "" {
			t.Fatalf("%s: no line", r)
		}
		if other, dup := seen[line]; dup {
			t.Errorf("%s and %s share the line %q", r, other, line)
		}
		seen[line] = r
	}
}

func TestNoScreenToOpenWithoutAVM(t *testing.T) {
	l := newEngineLab(t)
	if err := l.e.OpenScreen(context.Background(), ""); err == nil || len(l.opened) != 0 {
		t.Errorf("OpenScreen with no VM: err %v, opened %v", err, l.opened)
	}
}

func TestSetMediaKeepsThePreviousISOWhenReadingFails(t *testing.T) {
	l := newEngineLab(t)
	ctx := context.Background()
	const key = "ABCDE-ABCDE-ABCDE-ABCDE-ABCDE"
	if err := l.e.SetMedia(ctx, `C:\first.iso`, EditionPro, key); err != nil {
		t.Fatal(err)
	}
	l.e.d.Images = func(context.Context, string) ([]WIMImage, error) {
		return nil, errors.New("fixture ISO read failed")
	}
	if err := l.e.SetMedia(ctx, `C:\second.iso`, EditionPro, key); err == nil || !strings.Contains(err.Error(), "fixture ISO read failed") {
		t.Fatalf("reading the second ISO returned %v; want the read error", err)
	}
	if err := l.e.Install(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if len(l.params) != 1 || l.params[0].ISO != `C:\first.iso` {
		t.Fatal("the failed read replaced the selected ISO")
	}
}

func TestInstallStopsBeforeApprovalWhenPreparationFails(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		setup        func(*engineLab)
	}{
		{"keychain", "fixture keychain locked", func(l *engineLab) {
			l.pw.getErr = errors.New("fixture keychain locked")
		}},
		{"read SID", "fixture SID unavailable", func(l *engineLab) {
			l.e.d.UserSID = func() (string, error) { return "", errors.New("fixture SID unavailable") }
		}},
		{"validate SID", "not the SID of one user account", func(l *engineLab) {
			l.e.d.UserSID = func() (string, error) { return "invalid", nil }
		}},
		{"read executable", "missing-executable.exe", func(l *engineLab) {
			l.e.d.Exe = filepath.Join(l.dir, "missing-executable.exe")
		}},
		{"make private folder", "missing-temp-parent", func(l *engineLab) {
			l.e.d.TempDir = filepath.Join(l.dir, "missing-temp-parent")
		}},
		{"build bootstrap stub", "fixture stub refused", func(l *engineLab) {
			l.e.d.Stub = func(runtime.SecureVMStub) (string, error) { return "", errors.New("fixture stub refused") }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newEngineLab(t)
			ctx := context.Background()
			if err := l.e.SetMedia(ctx, `C:\win.iso`, EditionPro, "ABCDE-ABCDE-ABCDE-ABCDE-ABCDE"); err != nil {
				t.Fatal(err)
			}
			tc.setup(l)
			l.e.d.Elevate = func(context.Context, string) (runtime.ElevatedResult, error) {
				t.Error("setup asked for approval after preparation failed")
				return runtime.ElevatedResult{}, errors.New("unexpected elevation")
			}
			err := l.e.Install(ctx, nil)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("Install = %v; want %q", err, tc.reason)
			}
			if st := l.e.Status(ctx); st.Busy != "" || st.NeedsMedia || st.LastError != err.Error() {
				t.Fatalf("after a failed install, busy = %q, needs media = %t, last error = %q", st.Busy, st.NeedsMedia, st.LastError)
			}
		})
	}
}

func TestVerifyRequiresAPlanAndAnUpdatedProof(t *testing.T) {
	l := newEngineLab(t)
	ctx := context.Background()
	if _, err := l.e.Verify(ctx, nil); err == nil || len(l.stubs) != 0 {
		t.Fatalf("Verify before setup returned %v and ran %d admin steps", err, len(l.stubs))
	}
	l.write(PlanFile, "{}")
	proof, err := l.e.Verify(ctx, nil)
	if !errors.Is(err, os.ErrNotExist) || proof.Green || len(l.stubs) != 1 {
		t.Fatalf("Verify without a new proof returned %+v, %v and ran %d admin steps", proof, err, len(l.stubs))
	}
}

func TestStatusDistinguishesBrokenAndNewerGuardFiles(t *testing.T) {
	l := newEngineLab(t)
	ctx := context.Background()
	l.built()
	l.write(ProofFile, "{")
	l.write(StatusFile, "{")
	if st := l.e.Status(ctx); st.Installed || !st.Leftovers || st.UpdateNeeded || st.Fence != securevm.FenceUnknown || st.Reason == "" {
		t.Fatalf("status with malformed guard files = %+v", st)
	}

	l.built()
	l.write(StatusFile, Status{Version: StatusVersion + 1, Network: NetConnected, Fence: FenceHeld})
	if st := l.e.Status(ctx); !st.Installed || !st.UpdateNeeded || st.Fence != securevm.FenceUnknown || st.Network != securevm.NetAbsent {
		t.Fatalf("status with a newer guard format = %+v", st)
	}

	l.write(StatusFile, Status{
		Version: StatusVersion, WrittenAt: l.now, Network: NetDisconnected, Fence: FenceCut,
		Changes: []Change{{Field: "adapter", Want: "detached", Got: "attached"}},
	})
	st := l.e.Status(ctx)
	if st.UpdateNeeded || st.Fence != securevm.FenceCut || len(st.Changes) != 1 || st.Changes[0] != "adapter: want detached, got attached" {
		t.Fatalf("status with drift in a readable guard file = %+v", st)
	}
}

func TestRestartedInstallRequestsMediaUntilTheVMIsRecorded(t *testing.T) {
	l := newEngineLab(t)
	ctx := context.Background()
	plan, err := NewPlan(testOptions(ProductNames()), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePlanFile(l.dir, plan); err != nil {
		t.Fatal(err)
	}
	st := l.e.Status(ctx)
	if st.Installed || !st.Leftovers || !st.NeedsMedia {
		t.Errorf("after restart with a plan and no VM, installed = %t, leftovers = %t, needs media = %t", st.Installed, st.Leftovers, st.NeedsMedia)
	}
	if err := l.e.Install(ctx, nil); err == nil {
		t.Error("setup ran without the ISO needed to create the VM")
	}
	if len(l.stubs) != 0 {
		t.Fatalf("setup asked for approval without media: %d requests", len(l.stubs))
	}

	if err := l.e.SetMedia(ctx, `C:\win.iso`, EditionPro, "ABCDE-ABCDE-ABCDE-ABCDE-ABCDE"); err != nil {
		t.Fatal(err)
	}
	if err := l.e.Install(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if len(l.params) != 1 || l.params[0].ISO != `C:\win.iso` || l.params[0].ImageIndex != 6 {
		t.Fatal("resumed setup did not get the selected ISO and edition")
	}

	if err := savePlanFile(l.dir, testPlan(t, nil)); err != nil {
		t.Fatal(err)
	}
	if st := l.e.Status(ctx); st.NeedsMedia {
		t.Errorf("repair of a recorded VM still needs media: %+v", st)
	}
	if err := l.e.Install(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if len(l.params) != 2 || l.params[1].ISO != "" {
		t.Fatal("repair requested Windows media")
	}
}
