//go:build linux && linuxvmlab

package main

// The Linux Secure VM lab (docs/design/secure-linux-vm.md, "Desktop lab
// CI"). It installs the real VM as root on a throwaway Linux host with
// /dev/kvm and passwordless sudo (GitHub's ubuntu-latest runner, in
// .github/workflows/linuxvm-lab.yml), and drives the engine directly, with
// the App's own wiring: no window, no listener. It runs as the runner user;
// only the root steps go through `sudo -n`.
//
// The product runs the wrapper behind pkexec, which has no polkit agent on a
// runner. The lab swaps pkexec for `sudo -n` through the engine's own Run and
// LookPath deps, and only after it checked that the engine asked for exactly
// linuxvm.WrapperArgv(verb), with no key in it. Production code is unchanged.
//
// It installs a VM as root, so it runs only where CASHPILOT_LINUXVM_LAB=1
// says the host is a throwaway one.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/config"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
	"github.com/GeiserX/CashPilot-Desktop/internal/workerapi"
)

const (
	// labOptIn must be 1: the lab installs a VM as root.
	labOptIn = "CASHPILOT_LINUXVM_LAB"
	// labChild makes TestLinuxVMLabSecondDesktop run, in the child process
	// step 4 starts.
	labChild = "CASHPILOT_LINUXVM_LAB_CHILD"
	labSlug  = "repocket"
	// Step 5's dummy link, its routing table, its policy rule's priority and
	// the comment on its packet counter.
	labDummy    = "cpvmlab0"
	labTable    = "4243"
	labPriority = "1999"
	labTag      = "cpvm-lab"
	// The script's namespace (NS in scripts/cashpilot-vm).
	labNS = "cashpilot-vm"
)

// The deadlines, from the note and CashPilot's tests/e2e/cashpilot_vm_kvm.sh.
const (
	// The install itself: a green CashPilot run takes about 40 minutes in
	// all, most of it the guest's first boot and the proofs.
	labInstallLimit = 45 * time.Minute
	// Installed with the fence held: the harness gives the guard 360 s to
	// settle with a green proof (SETTLE_TIMEOUT), and a status may be up to
	// 150 s old (StatusFresh).
	labHeldLimit = 10 * time.Minute
	// Connected again after a network change: the guard pass that
	// net-changed starts, then the guest's internet check (150 s).
	labConnectLimit = 6 * time.Minute
	// Held again before step 7: the worker's listing may be up to 600 s old,
	// so a removed earner can still show, plus a guard pass (75 s).
	labHeldAgainLimit = 12 * time.Minute
	// Step 7: status must leave held within 150 s of the break (the note);
	// the guard cuts within 75 s in CashPilot's step 7.
	labCutLimit = 150 * time.Second
	// The guard's repair and a green proof of the new gen.
	labRestoreLimit = 8 * time.Minute
	labUndoLimit    = 20 * time.Minute
	// Root shows a change of network (gen moves, or the guest is cut) about
	// 0.3 s after the burst ends: netwatch's quiet gap.
	labMovedLimit = 30 * time.Second
)

// The run's own budget comes out of go test's -timeout, which panics the
// binary and skips every Cleanup when it fires. The steps stop early enough
// that the diagnostics and the removal still run inside it.
const (
	// labDumpLimit bounds the diagnostics a failed run prints.
	labDumpLimit = 5 * time.Minute
	// labRemoveLimit bounds the removal of what a failed run left: remove
	// --yes and the sweep of host copies.
	labRemoveLimit = 10 * time.Minute
	// labMargin covers the steps' own cleanups after the budget ran out.
	labMargin = 5 * time.Minute
	// labRunLimit is the budget when go test has no deadline.
	labRunLimit = 80 * time.Minute
)

// labHex is n random bytes in hex. Every value that looks like a secret is
// made here, at run time.
func labHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// labCreds are dummy settings that pass repocket's form: an invented email,
// an API key in the UUIDv4 shape and a collector password.
func labCreds(t *testing.T) map[string]string {
	k := labHex(t, 16)
	return map[string]string{
		"RP_EMAIL":          "lab@example.com",
		"RP_API_KEY":        k[:8] + "-" + k[8:12] + "-4" + k[13:16] + "-8" + k[17:20] + "-" + k[20:32],
		"REPOCKET_EMAIL":    "lab@example.com",
		"REPOCKET_PASSWORD": labHex(t, 12),
	}
}

// labApp is the App as Desktop runs it on Linux: a store in its own data
// folder, the catalog, the services and the sweep of host copies.
func labApp(t *testing.T) *App {
	t.Helper()
	t.Setenv("CASHPILOT_DESKTOP_DATA_DIR", t.TempDir())
	dir, err := config.AppDataDir()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cat, err := catalog.LoadEmbedded(serviceFiles)
	if err != nil {
		t.Fatal(err)
	}
	a := &App{store: st, catalog: cat, services: services.NewManager(runtime.NewDockerProvider(), cat, st), ctx: context.Background()}
	// The sweep's watch of install.json ends with the test.
	sweepCtx, stopSweep := context.WithCancel(context.Background())
	t.Cleanup(stopSweep)
	a.wireSecureVMSweep(sweepCtx)
	if a.secureVMSweeper == nil {
		t.Fatal("the sweep of host copies is not wired")
	}
	t.Cleanup(func() { runtime.SetSecureVMInstallSeen(nil) })
	return a
}

// labf prints a line with the time, from any goroutine.
func labf(format string, args ...any) {
	fmt.Printf("lab %s: %s\n", time.Now().UTC().Format("15:04:05"), fmt.Sprintf(format, args...))
}

// labSudo runs argv as root with `sudo -n` and returns its combined output.
func labSudo(ctx context.Context, argv ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "sudo", append([]string{"-n"}, argv...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// labRun is the engine's Run in the lab: every root call must be exactly a
// wrapper call with no key in it, and it runs with `sudo -n` in place of
// pkexec. Anything else is refused before it runs.
func labRun(uid int) func(ctx context.Context, argv []string) ([]byte, []byte, int, error) {
	return func(ctx context.Context, argv []string) ([]byte, []byte, int, error) {
		verb := ""
		if len(argv) == 3 {
			verb = argv[2]
		}
		want, err := linuxvm.WrapperArgv(verb)
		if err != nil || !slices.Equal(argv, want) {
			return nil, nil, -1, fmt.Errorf("lab: the engine asked root to run %q, which is not a wrapper call", argv)
		}
		if key, err := linuxvm.ReadKey(linuxvm.KeyFile, uid); err == nil {
			for _, a := range argv {
				if strings.Contains(a, key) {
					return nil, nil, -1, errors.New("lab: the worker key is in a root call's argv")
				}
			}
		}
		run := append([]string{"sudo", "-n"}, argv[1:]...)
		labf("root call %q runs as %q", argv, run)
		cmd := exec.CommandContext(ctx, run[0], run[1:]...)
		var out, errb bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = io.MultiWriter(&errb, os.Stdout)
		err = cmd.Run()
		var ee *exec.ExitError
		switch {
		case errors.As(err, &ee):
			return out.Bytes(), errb.Bytes(), ee.ExitCode(), nil
		case err != nil:
			return out.Bytes(), errb.Bytes(), -1, err
		}
		return out.Bytes(), errb.Bytes(), 0, nil
	}
}

// labLookPath finds sudo where the engine looks for pkexec.
func labLookPath(file string) (string, error) {
	if file == "pkexec" {
		return exec.LookPath("sudo")
	}
	return exec.LookPath(file)
}

func labStatusLine(st securevm.Status) string {
	var checks []string
	for _, c := range st.NetChecks {
		checks = append(checks, c.ID+"="+string(c.State))
	}
	return fmt.Sprintf("installed=%v fence=%s network=%s reason=%q guard=%q hint=%q checked=%q proving=%v checks=[%s] busy=%q lastError=%q",
		st.Installed, st.Fence, st.Network, st.Reason, st.GuardWords, st.Hint, st.Checked, st.Proving,
		strings.Join(checks, " "), st.Busy, st.LastError)
}

// labWait reads Status every poll until ok, for at most limit. It logs each
// new reading and returns the last one, how long it took, and whether ok
// held.
func labWait(ctx context.Context, t *testing.T, e *linuxvm.Engine, what string, limit, poll time.Duration, ok func(securevm.Status) bool) (securevm.Status, time.Duration, bool) {
	t.Helper()
	began := time.Now()
	last := ""
	for {
		st := e.Status(ctx)
		if line := labStatusLine(st); line != last {
			t.Logf("%s, after %s: %s", what, time.Since(began).Round(time.Second), line)
			last = line
		}
		if ok(st) {
			return st, time.Since(began), true
		}
		if time.Since(began) > limit || ctx.Err() != nil {
			return st, time.Since(began), false
		}
		select {
		case <-ctx.Done():
		case <-time.After(poll):
		}
	}
}

func labHeld(st securevm.Status) bool { return st.Installed && st.Fence == securevm.FenceHeld }

func labConnected(st securevm.Status) bool {
	return labHeld(st) && st.Network == securevm.NetConnected
}

// labGuard reads root's status.json, which every user may read.
func labGuard() (linuxvm.GuardStatus, error) {
	b, err := os.ReadFile(linuxvm.StatusFile)
	if err != nil {
		return linuxvm.GuardStatus{}, err
	}
	return linuxvm.ParseStatus(b)
}

// labNetMoved waits, for at most labMovedLimit, until status.json shows that
// root handled a change of network made after before was read: gen moved
// past it, or a guest that was up is cut. Until then status.json and the
// engine's worker cache still read the old network as connected, so a step
// that waits for connected straight after a change would talk to the guest
// across the coming cut. It reports whether root showed the change.
func labNetMoved(ctx context.Context, t *testing.T, before linuxvm.GuardStatus) bool {
	t.Helper()
	deadline := time.Now().Add(labMovedLimit)
	for {
		s, err := labGuard()
		if err == nil && (s.Gen > before.Gen || (before.Tap == linuxvm.TapUp && s.Tap == linuxvm.TapDown)) {
			t.Logf("root saw the change of network: gen %d (was %d), tap %s", s.Gen, before.Gen, s.Tap)
			return true
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			t.Logf("root showed no change of network within %s: gen %d (was %d), tap %q (%v)", labMovedLimit, s.Gen, before.Gen, s.Tap, err)
			return false
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// labTarget is the worker's address as root's install.json names it.
func labTarget(t *testing.T) (linuxvm.Install, linuxvm.Target) {
	t.Helper()
	b, err := os.ReadFile(allow.InstallFile)
	if err != nil {
		t.Fatalf("install.json: %v", err)
	}
	in, err := linuxvm.ParseInstall(b)
	if err != nil {
		t.Fatalf("install.json: %v", err)
	}
	tg, err := linuxvm.TargetOf(in)
	if err != nil {
		t.Fatal(err)
	}
	return in, tg
}

// labRefused is the gate's refusal, as internal/services' gate tests read
// it: the error itself, or its sentence where a path kept only the text.
func labRefused(err error) bool {
	return errors.Is(err, runtime.ErrInSecureVM) || (err != nil && strings.Contains(err.Error(), "runs in this computer's Secure VM"))
}

// labHostCopies are the host copies of slug, from the list Install reads.
func labHostCopies(ctx context.Context, t *testing.T, a *App, slug string) []allow.HostCopy {
	t.Helper()
	scan, err := a.linuxHostCopies(ctx)
	if err != nil {
		t.Fatalf("the host-copy list: %v", err)
	}
	var out []allow.HostCopy
	for _, c := range scan.Copies {
		if c.Slug == slug {
			out = append(out, c)
		}
	}
	return out
}

// labStep runs one step as a subtest and logs how long it took.
func labStep(t *testing.T, name string, f func(t *testing.T)) bool {
	t.Helper()
	return t.Run(name, func(t *testing.T) {
		began := time.Now()
		defer func() { t.Logf("%s took %s", name, time.Since(began).Round(time.Second)) }()
		f(t)
	})
}

// labDump prints what root's side looked like, as the harness's dump does.
func labDump(ctx context.Context) {
	for _, argv := range [][]string{
		{"journalctl", "-t", "cashpilot-vm", "--no-pager", "-n", "300"},
		{"cat", linuxvm.StatusFile},
		{"cat", allow.InstallFile},
		{"ip", "-4", "rule", "show"},
		{"iptables-save"},
		{"ip", "netns", "exec", labNS, "iptables-save"},
		{"systemctl", "--no-pager", "--full", "status", "cashpilot-vm*"},
		{"tail", "-n", "40", "/var/lib/cashpilot-vm/console.log"},
	} {
		out, err := labSudo(ctx, argv...)
		fmt.Printf("--- %s (err %v)\n%s\n", strings.Join(argv, " "), err, out)
	}
}

// labRemoveVM removes what an install left, whichever way is still there.
func labRemoveVM(ctx context.Context) {
	exists := func(p string) bool { _, err := os.Lstat(p); return err == nil }
	if !exists(linuxvm.DesktopDir) && !exists(linuxvm.Wrapper) && !exists(linuxvm.InstalledScript) {
		return
	}
	var argv []string
	switch {
	case exists(linuxvm.Wrapper):
		argv = []string{linuxvm.Wrapper, linuxvm.VerbRemove}
	case exists(linuxvm.InstalledScript):
		argv = []string{"bash", linuxvm.InstalledScript, "remove", "--yes", "--json"}
	default:
		cache, err := os.UserCacheDir()
		if err != nil {
			labf("cleanup: no cache folder for the script: %v", err)
			return
		}
		argv = []string{"bash", filepath.Join(cache, "cashpilot", "cashpilot-vm-"+linuxvm.ScriptSHA256), "remove", "--yes", "--json"}
	}
	out, err := labSudo(ctx, argv...)
	labf("cleanup: %q: %v\n%s", argv, err, out)
}

// TestLinuxVMLab is the note's eight steps, in order.
func TestLinuxVMLab(t *testing.T) {
	if os.Getenv(labOptIn) != "1" {
		t.Skip("the lab installs a real Secure VM as root; set " + labOptIn + "=1 on a throwaway host")
	}
	uid := os.Getuid()
	if uid == 0 {
		t.Fatal("the lab runs as the user Desktop runs as, not root")
	}
	budget := labRunLimit
	if dl, ok := t.Deadline(); ok {
		budget = time.Until(dl) - labDumpLimit - labRemoveLimit - labMargin
	}
	if budget < labInstallLimit {
		t.Fatalf("the run would have %s before go test's -timeout leaves room for the diagnostics and the removal; run with -timeout 100m", budget.Round(time.Second))
	}
	t.Logf("the steps have %s; the diagnostics and the removal get %s after them", budget.Round(time.Second), labDumpLimit+labRemoveLimit)
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	if out, err := labSudo(ctx, "true"); err != nil {
		t.Fatalf("sudo -n does not work here: %v %s", err, out)
	}
	for _, p := range []string{linuxvm.DesktopDir, linuxvm.Wrapper, linuxvm.InstalledScript, linuxvm.ServerUnit} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("%s is already here: the lab needs a host with no Secure VM, and removes only what it installs", p)
		}
	}

	a := labApp(t)
	d := a.linuxVMDeps()
	d.Run, d.LookPath = labRun(uid), labLookPath
	e := linuxvm.NewEngineWith(d)
	progress := func(step string, fraction float64) { labf("progress: %s (%.2f)", step, fraction) }

	// The cleanup below removes every host copy Desktop made, on every engine.
	// So the lab starts only where there is none, of any allowlisted earner:
	// what the cleanup removes is then only what this run made, and a run
	// refused here registers no cleanup at all.
	if scan, err := a.linuxHostCopies(ctx); err != nil {
		t.Fatalf("the host-copy list: %v", err)
	} else if len(scan.Copies) > 0 {
		t.Fatalf("host copies are here before the lab made one: %+v; the lab needs a host with none, and removes only what it makes", scan.Copies)
	}

	// Registered before anything is made, so a failed run leaves nothing:
	// the diagnostics first, then the VM, then the host copies.
	t.Cleanup(func() {
		if t.Failed() {
			dctx, dcancel := context.WithTimeout(context.Background(), labDumpLimit)
			labDump(dctx)
			dcancel()
		}
		cctx, ccancel := context.WithTimeout(context.Background(), labRemoveLimit)
		defer ccancel()
		labRemoveVM(cctx)
		run, err := a.secureVMSweeper.removeOurs(cctx, nil, nil, nil)
		labf("cleanup: host copies removed %q: %v", run.removed, err)
	})
	creds := labCreds(t)
	if err := a.store.SaveCredentials(labSlug, creds); err != nil {
		t.Fatal(err)
	}

	steps := []struct {
		name string
		// fatal: the later steps need this one.
		fatal bool
		run   func(t *testing.T)
	}{
		{"1_install_command_after_host_copy_removed", true, func(t *testing.T) { labStep1(ctx, t, a, e, uid, creds, progress) }},
		{"2_installed_with_fence_held", true, func(t *testing.T) { labStep2(ctx, t, e) }},
		{"3_place_in_vm", true, func(t *testing.T) { labStep3(ctx, t, a, e, uid, progress) }},
		{"4_host_deploy_refused", false, func(t *testing.T) { labStep4(ctx, t, a, creds) }},
		{"5_wrong_route", false, func(t *testing.T) { labStep5(ctx, t, e, uid) }},
		{"6_place_on_host", false, func(t *testing.T) { labStep6(ctx, t, a, e, uid, progress) }},
		{"7_broken_fence_leaves_held", false, func(t *testing.T) { labStep7(ctx, t, e) }},
		{"8_undo", false, func(t *testing.T) { labStep8(ctx, t, a, e, uid, creds, progress) }},
	}
	for _, s := range steps {
		if !labStep(t, s.name, s.run) && s.fatal {
			t.Fatalf("step %s failed; the later steps need it", s.name)
		}
	}
}

// Step 1. With a host repocket that Desktop deployed, Install shows no
// command and names the copy. Desktop removes it the way the page's offer
// does; then Install prints the command, which runs here with `sudo -n`.
func labStep1(ctx context.Context, t *testing.T, a *App, e *linuxvm.Engine, uid int, creds map[string]string, progress securevm.Progress) {
	if _, err := a.services.Deploy(ctx, labSlug, creds); err != nil {
		t.Fatalf("the host deploy of %s through Desktop's services: %v", labSlug, err)
	}
	copies := labHostCopies(ctx, t, a, labSlug)
	if len(copies) == 0 || !copies[0].Ours {
		t.Fatalf("after the host deploy the host-copy list shows %+v, want a copy Desktop made", copies)
	}
	t.Logf("host copy: %+v", copies[0])

	err := e.Install(ctx, progress)
	st := e.Status(ctx)
	t.Logf("Install with the host copy: %v; %s", err, labStatusLine(st))
	if err == nil {
		t.Fatal("Install with a host copy here gave no error")
	}
	if !strings.Contains(err.Error(), copies[0].Name) {
		t.Fatalf("Install's refusal %q does not name the host copy %q", err, copies[0].Name)
	}
	if st.AdminCommand != "" {
		t.Fatalf("Status shows the command %q while a host copy is here", st.AdminCommand)
	}
	if !st.RemoveHostCopies {
		t.Fatal("Status does not offer to remove the host copy Desktop made")
	}

	swept, err := a.secureVMSweeper.removeOurs(ctx, nil, nil, nil)
	removed, left := swept.removed, swept.left
	if err != nil {
		t.Fatalf("Desktop's removal of its host copies: %v", err)
	}
	if !slices.Contains(removed, copies[0].Name) || len(left.Copies) != 0 {
		t.Fatalf("Desktop removed %q and left %+v, want %q removed and nothing left", removed, left.Copies, copies[0].Name)
	}
	if c := labHostCopies(ctx, t, a, labSlug); len(c) > 0 {
		t.Fatalf("after the removal the host-copy list still shows %+v", c)
	}

	if err := e.Install(ctx, progress); err != nil {
		t.Fatalf("Install with no host copy: %v", err)
	}
	cmd := e.Status(ctx).AdminCommand
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	want, err := linuxvm.InstallCommand(filepath.Join(cache, "cashpilot", "cashpilot-vm-"+linuxvm.ScriptSHA256), uid, linuxvm.ScriptSHA256, linuxvm.ScriptCommit)
	if err != nil {
		t.Fatal(err)
	}
	if cmd != want {
		t.Fatalf("the page prints\n%s\nwant\n%s", cmd, want)
	}
	rest, ok := strings.CutPrefix(cmd, "sudo ")
	if !ok {
		t.Fatalf("the install command %q does not start with sudo", cmd)
	}
	t.Logf("running the printed command with sudo -n:\n%s", cmd)
	ictx, icancel := context.WithTimeout(ctx, labInstallLimit)
	defer icancel()
	run := exec.CommandContext(ictx, "sh", "-c", "sudo -n "+rest)
	run.Stdout, run.Stderr = os.Stdout, os.Stdout
	began := time.Now()
	if err := run.Run(); err != nil {
		t.Fatalf("the install command failed after %s: %v", time.Since(began).Round(time.Second), err)
	}
	t.Logf("the install command ended after %s", time.Since(began).Round(time.Second))
	in, tg := labTarget(t)
	if in.Phase != linuxvm.PhaseReady || in.OwnerUID == nil || *in.OwnerUID != uid {
		t.Fatalf("install.json is at phase %q for owner %v, want ready for %d", in.Phase, in.OwnerUID, uid)
	}
	if _, err := linuxvm.ReadKey(linuxvm.KeyFile, uid); err != nil {
		t.Fatalf("the engine cannot read the worker key as this user: %v", err)
	}
	t.Logf("installed: net %s, worker %s", in.NetBase, tg.URL)
}

// Step 2. engine.Status reaches Installed with the fence held.
func labStep2(ctx context.Context, t *testing.T, e *linuxvm.Engine) {
	st, took, ok := labWait(ctx, t, e, "waiting for held", labHeldLimit, 5*time.Second, labHeld)
	if !ok {
		t.Fatalf("Status did not reach Installed with the fence held within %s: %s", labHeldLimit, labStatusLine(st))
	}
	t.Logf("held after %s; network %s", took.Round(time.Second), st.Network)
}

// Step 3. Place repocket with the dummy settings; the guest shows the
// container, by a checked state read.
func labStep3(ctx context.Context, t *testing.T, a *App, e *linuxvm.Engine, uid int, progress securevm.Progress) {
	if st, _, ok := labWait(ctx, t, e, "waiting for held and connected", labConnectLimit, 5*time.Second, labConnected); !ok {
		t.Fatalf("Place needs the fence held and the network connected: %s", labStatusLine(st))
	}
	_, tg := labTarget(t)
	w := linuxvm.NewDeviceClient(tg, linuxvm.KeyFile, uid)
	if err := labPlaceVM(ctx, t, e, w, progress); err != nil {
		t.Fatalf("Place %s in the VM: %v", labSlug, err)
	}
	state, err := w.DeployState(ctx, labSlug)
	if err != nil {
		t.Fatalf("the guest's state of %s: %v", labSlug, err)
	}
	if !state.Checked || !state.Exists || !workerapi.ContainerRef(state.Container) {
		t.Fatalf("the guest's checked state of %s is %+v, want a container", labSlug, state)
	}
	rec, has, err := a.store.GetSecureVMPlacement(labSlug)
	if err != nil || !has || rec.State != store.PlacementPlaced || rec.ContainerID != state.Container {
		t.Fatalf("the record is %+v (found %v, %v), want placed with the container %s", rec, has, err, state.Container)
	}
	t.Logf("the guest shows %s as %s; the record is placed", labSlug, state.Container[:12])
}

// labPlaceVM places repocket in the VM as the page does, with one Try again
// after a MayStillRun once the guest shows the container.
func labPlaceVM(ctx context.Context, t *testing.T, e *linuxvm.Engine, w *linuxvm.Client, progress securevm.Progress) error {
	t.Helper()
	err := e.Place(ctx, labSlug, securevm.VM, progress)
	var may securevm.MayStillRun
	if !errors.As(err, &may) {
		return err
	}
	// The record stays deploying. The page's Try again settles it once the
	// guest shows the container; so does this.
	t.Logf("Place: %v; waiting for the guest to show the container, then Try again", err)
	deadline := time.Now().Add(4 * time.Minute)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if s, err := w.DeployState(ctx, labSlug); err == nil && s.Exists {
			break
		}
		time.Sleep(5 * time.Second)
	}
	return e.Place(ctx, labSlug, securevm.VM, progress)
}

// Step 4. A host Deploy of repocket meets the gate, here and from a second
// Desktop with its own CASHPILOT_DESKTOP_DATA_DIR. Nothing reaches the host.
func labStep4(ctx context.Context, t *testing.T, a *App, creds map[string]string) {
	_, err := a.services.Deploy(ctx, labSlug, creds)
	if !labRefused(err) {
		t.Errorf("the host deploy of %s gave %v, want ErrInSecureVM", labSlug, err)
	} else {
		t.Logf("the host deploy is refused: %v", err)
	}
	// The second Desktop is a process of its own, with its own data folder
	// and store: only root's install.json is shared.
	dir := t.TempDir()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLinuxVMLabSecondDesktop$", "-test.count=1", "-test.v")
	child.Env = append(os.Environ(), "CASHPILOT_DESKTOP_DATA_DIR="+dir, labChild+"=deploy")
	out, err := child.CombinedOutput()
	t.Logf("the second Desktop:\n%s", out)
	if err != nil || !strings.Contains(string(out), "--- PASS: TestLinuxVMLabSecondDesktop") {
		t.Errorf("the host deploy from a second data folder was not refused by the gate (exit %v)", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cashpilot-desktop.db")); err != nil {
		t.Errorf("the second Desktop did not open its store in %s: %v", dir, err)
	}
	if c := labHostCopies(ctx, t, a, labSlug); len(c) > 0 {
		t.Errorf("a refused deploy left a host copy: %+v", c)
	}
}

// TestLinuxVMLabSecondDesktop is step 4's second Desktop. It runs only in
// the child process step 4 starts.
func TestLinuxVMLabSecondDesktop(t *testing.T) {
	if os.Getenv(labChild) != "deploy" {
		t.Skip("step 4 of TestLinuxVMLab runs this in a process of its own")
	}
	dir, err := config.AppDataDir()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("data folder %s", dir)
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cat, err := catalog.LoadEmbedded(serviceFiles)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	_, err = services.NewManager(runtime.NewDockerProvider(), cat, st).Deploy(ctx, labSlug, labCreds(t))
	if !labRefused(err) {
		t.Fatalf("the deploy gave %v, want ErrInSecureVM", err)
	}
	t.Logf("refused: %v", err)
}

// Step 5. A policy rule sends this user's packets to VN_IP through a dummy
// link; VH_IP stays on cpvm-host. The engine's device-bound client still gets
// 200, and a counter of this user's packets to VN_IP:8081 out of the dummy
// stays at 0. The control: a dial without the device binding goes out the
// dummy.
//
// The rule matches only this user's uid. The namespace's own traffic and the
// guest's leave masqueraded to VN_IP, so their replies come back to VN_IP;
// a rule for every packet to VN_IP would send those replies out the dummy,
// and with them the guard's own egress lookup, which keeps the guest cut for
// as long as the rule stands. Forwarded packets, root's guard and the
// reverse-path check all look routes up as uid 0, so they stay on main.
//
// The route is a default route in a table of its own. net_conflict reads
// every table and takes a route of /29 or narrower inside the guest's
// network for an overlap, which would keep the guest cut off, but it skips
// default routes. The rule and the route are still a change of network, so
// netwatch cuts the guest and the guard checks again; the step waits for root
// to show that change and for the guard to connect the guest again before
// the 200, and the counter covers every try.
func labStep5(ctx context.Context, t *testing.T, e *linuxvm.Engine, uid int) {
	if st, _, ok := labWait(ctx, t, e, "waiting for connected", labHeldAgainLimit, 5*time.Second, func(st securevm.Status) bool {
		return st.Installed && st.Network == securevm.NetConnected
	}); !ok {
		t.Fatalf("the network is not connected before the test: %s", labStatusLine(st))
	}
	_, tg := labTarget(t)
	vn, vh := tg.VN.String(), tg.VH.String()
	// The counter: this user's packets to VN_IP:8081 out of the dummy.
	counter := []string{"POSTROUTING", "-o", labDummy, "-d", vn + "/32", "-p", "tcp", "--dport", strconv.Itoa(linuxvm.WorkerPort),
		"-m", "owner", "--uid-owner", strconv.Itoa(uid), "-m", "comment", "--comment", labTag, "-j", "ACCEPT"}
	mangle := []string{"iptables", "-w", "-t", "mangle"}
	// The rule, for this uid's own sockets only.
	rule := []string{"to", vn + "/32", "uidrange", strconv.Itoa(uid) + "-" + strconv.Itoa(uid), "lookup", labTable, "priority", labPriority}
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer ccancel()
		// Removing them is a change of network too: step 6 must not start
		// on the connected reading from before netwatch's cut.
		before, gerr := labGuard()
		for _, argv := range [][]string{
			slices.Concat([]string{"ip", "-4", "rule", "del"}, rule),
			{"ip", "-4", "route", "flush", "table", labTable},
			slices.Concat(mangle, []string{"-D"}, counter),
			{"ip", "link", "del", labDummy},
		} {
			if out, err := labSudo(cctx, argv...); err != nil {
				t.Logf("cleanup %q: %v %s", argv, err, out)
			}
		}
		if gerr != nil {
			t.Logf("cleanup: status.json before the removal: %v", gerr)
			return
		}
		labNetMoved(cctx, t, before)
	})
	before, err := labGuard()
	if err != nil {
		t.Fatalf("status.json before the rule: %v", err)
	}
	for _, argv := range [][]string{
		{"ip", "link", "add", labDummy, "type", "dummy"},
		{"ip", "link", "set", labDummy, "up"},
		slices.Concat(mangle, []string{"-I", counter[0], "1"}, counter[1:]),
		{"ip", "-4", "route", "add", "default", "dev", labDummy, "table", labTable},
		slices.Concat([]string{"ip", "-4", "rule", "add"}, rule),
	} {
		if out, err := labSudo(ctx, argv...); err != nil {
			t.Fatalf("%q: %v %s", argv, err, out)
		}
	}
	// The rule is in force: an unbound lookup goes out the dummy, one bound
	// to cpvm-host stays on it.
	free, _ := exec.CommandContext(ctx, "ip", "-4", "route", "get", vn).CombinedOutput()
	bound, _ := exec.CommandContext(ctx, "ip", "-4", "route", "get", vn, "from", vh, "oif", linuxvm.VethHost).CombinedOutput()
	t.Logf("route to %s: %s; bound to %s: %s", vn, strings.TrimSpace(string(free)), linuxvm.VethHost, strings.TrimSpace(string(bound)))
	if !strings.Contains(string(free), "dev "+labDummy) {
		t.Fatalf("the policy rule does not send %s out %s, so the test would prove nothing", vn, labDummy)
	}
	// The reverse-path check of the worker's replies on cpvm-host looks
	// routes up as uid 0, so the rule does not send it to the dummy. The
	// values are logged for a run that fails here all the same.
	for _, iface := range []string{"all", linuxvm.VethHost} {
		b, _ := os.ReadFile("/proc/sys/net/ipv4/conf/" + iface + "/rp_filter")
		t.Logf("rp_filter %s = %s", iface, strings.TrimSpace(string(b)))
	}
	count := func() uint64 {
		t.Helper()
		out, err := labSudo(ctx, slices.Concat(mangle, []string{"-L", counter[0], "-v", "-x", "-n"})...)
		if err != nil {
			t.Fatalf("the counter: %v %s", err, out)
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "/* "+labTag+" */") {
				n, err := strconv.ParseUint(strings.Fields(line)[0], 10, 64)
				if err != nil {
					t.Fatalf("the counter line %q: %v", line, err)
				}
				return n
			}
		}
		t.Fatalf("no %s counter in mangle POSTROUTING:\n%s", labTag, out)
		return 0
	}

	// Root cuts the guest for the change and the guard connects it again;
	// the 200 is asked for after that.
	labNetMoved(ctx, t, before)
	if st, took, ok := labWait(ctx, t, e, "waiting for connected with the rule in place", labConnectLimit, 5*time.Second, func(st securevm.Status) bool {
		return st.Installed && st.Network == securevm.NetConnected
	}); !ok {
		t.Fatalf("the guard did not connect the guest again within %s with the rule in place: %s", labConnectLimit, labStatusLine(st))
	} else {
		t.Logf("connected again with the rule in place after %s", took.Round(time.Second))
	}
	w := linuxvm.NewDeviceClient(tg, linuxvm.KeyFile, uid)
	began := time.Now()
	tries := 0
	var ws linuxvm.WorkerStatus
	for {
		tries++
		if ws, err = w.Status(ctx); err == nil {
			break
		}
		if time.Since(began) > labConnectLimit {
			t.Fatalf("the device-bound client got no 200 within %s with the rule in place (%d tries): %v", labConnectLimit, tries, err)
		}
		time.Sleep(3 * time.Second)
	}
	t.Logf("the device-bound client got 200 from %s after %s and %d tries (client_id %s)", tg.URL, time.Since(began).Round(time.Second), tries, ws.ClientID)
	if n := count(); n != 0 {
		t.Fatalf("%d of this user's packets to %s:%d went out %s", n, vn, linuxvm.WorkerPort, labDummy)
	}
	t.Logf("the counter on %s reads 0", labDummy)

	// The control: the same source, no device binding. It sends no key: a
	// bare dial is enough to see where the SYN goes.
	plain := &net.Dialer{Timeout: 3 * time.Second, LocalAddr: &net.TCPAddr{IP: tg.VH.AsSlice()}}
	addr := netip.AddrPortFrom(tg.VN, linuxvm.WorkerPort).String()
	if c, err := plain.DialContext(ctx, "tcp4", addr); err == nil {
		c.Close()
		t.Fatalf("control: a dial without the device binding reached %s, so the rule did not take it off %s", addr, linuxvm.VethHost)
	} else {
		t.Logf("control: the unbound dial failed: %v", err)
	}
	if n := count(); n == 0 {
		t.Fatalf("control: the unbound dial sent nothing out %s, so the 0 above proves nothing", labDummy)
	} else {
		t.Logf("control: the unbound dial sent %d packets out %s", n, labDummy)
	}
}

// Step 6. Place host: the guest's checked state says absent and the record
// is gone.
func labStep6(ctx context.Context, t *testing.T, a *App, e *linuxvm.Engine, uid int, progress securevm.Progress) {
	// Step 5's rule and its removal were changes of network; its cleanup
	// waited for root to show the removal, and the guard checks again
	// before the worker answers.
	if st, _, ok := labWait(ctx, t, e, "waiting for connected", labConnectLimit, 5*time.Second, func(st securevm.Status) bool {
		return st.Installed && st.Network == securevm.NetConnected
	}); !ok {
		t.Fatalf("the network is not connected: %s", labStatusLine(st))
	}
	if err := e.Place(ctx, labSlug, securevm.Host, progress); err != nil {
		t.Fatalf("Place %s on the host: %v", labSlug, err)
	}
	_, tg := labTarget(t)
	state, err := linuxvm.NewDeviceClient(tg, linuxvm.KeyFile, uid).DeployState(ctx, labSlug)
	if err != nil {
		t.Fatalf("the guest's state of %s: %v", labSlug, err)
	}
	if !state.Checked || state.Exists {
		t.Fatalf("the guest's checked state of %s is %+v, want absent", labSlug, state)
	}
	if rec, has, err := a.store.GetSecureVMPlacement(labSlug); err != nil || has {
		t.Fatalf("the record is still here: %+v (%v)", rec, err)
	}
	t.Logf("the guest says %s is absent; the record is gone", labSlug)
}

// Step 7. A rule added by hand in the namespace breaks the fence. Status
// must leave held within 150 s, and the guard restores it.
func labStep7(ctx context.Context, t *testing.T, e *linuxvm.Engine) {
	st, took, ok := labWait(ctx, t, e, "waiting for held before the break", labHeldAgainLimit, 5*time.Second, labHeld)
	if !ok {
		t.Fatalf("the fence is not held before the break, so leaving held would prove nothing: %s", labStatusLine(st))
	}
	t.Logf("held before the break after %s", took.Round(time.Second))
	breakRule := []string{"ip", "netns", "exec", labNS, "iptables", "-w"}
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
		defer ccancel()
		if _, err := labSudo(cctx, append(slices.Clone(breakRule), "-C", "FORWARD", "-j", "ACCEPT")...); err == nil {
			out, err := labSudo(cctx, append(slices.Clone(breakRule), "-D", "FORWARD", "-j", "ACCEPT")...)
			t.Logf("cleanup: the rule added by hand was still there; deleted: %v %s", err, out)
		}
	})
	if out, err := labSudo(ctx, append(slices.Clone(breakRule), "-I", "FORWARD", "1", "-j", "ACCEPT")...); err != nil {
		t.Fatalf("the break: %v %s", err, out)
	}
	t.Log("the break: ip netns exec cashpilot-vm iptables -I FORWARD 1 -j ACCEPT")
	st, took, ok = labWait(ctx, t, e, "waiting for status to leave held", labCutLimit, 2*time.Second, func(st securevm.Status) bool {
		return st.Fence != securevm.FenceHeld
	})
	if !ok {
		t.Fatalf("Status still reads held %s after the break: %s", took.Round(time.Second), labStatusLine(st))
	}
	t.Logf("left held after %s: fence %s, network %s, reason %q, guard %q", took.Round(time.Second), st.Fence, st.Network, st.Reason, st.GuardWords)

	st, took, ok = labWait(ctx, t, e, "waiting for the guard to restore held", labRestoreLimit, 5*time.Second, labHeld)
	if !ok {
		t.Errorf("the guard did not restore held within %s: %s", labRestoreLimit, labStatusLine(st))
		return
	}
	if _, err := labSudo(ctx, append(slices.Clone(breakRule), "-C", "FORWARD", "-j", "ACCEPT")...); err == nil {
		t.Errorf("held again, but the rule added by hand is still in the namespace")
	}
	t.Logf("held again after %s; the rule added by hand is gone", took.Round(time.Second))
}

// Step 8. Undo leaves nothing, clears the records, and the gate opens: a
// host Deploy of repocket works again. Step 6 took the only record away, so
// repocket goes back into the VM first: Undo must have a record to clear.
func labStep8(ctx context.Context, t *testing.T, a *App, e *linuxvm.Engine, uid int, creds map[string]string, progress securevm.Progress) {
	if st, _, ok := labWait(ctx, t, e, "waiting for held and connected before Undo", labConnectLimit, 5*time.Second, labConnected); !ok {
		t.Errorf("Place needs the fence held and the network connected: %s", labStatusLine(st))
	} else {
		_, tg := labTarget(t)
		if err := labPlaceVM(ctx, t, e, linuxvm.NewDeviceClient(tg, linuxvm.KeyFile, uid), progress); err != nil {
			t.Errorf("Place %s in the VM before Undo: %v", labSlug, err)
		}
	}
	recs, err := a.store.ListSecureVMPlacements()
	placed := 0
	for _, r := range recs {
		if r.State == store.PlacementPlaced {
			placed++
		}
	}
	if err != nil || placed == 0 {
		t.Errorf("the placement records before Undo: %+v (%v), want one placed, or the check after Undo proves nothing", recs, err)
	} else {
		t.Logf("before Undo: %d placed record(s)", placed)
	}

	uctx, ucancel := context.WithTimeout(ctx, labUndoLimit)
	defer ucancel()
	res, err := e.Undo(uctx, progress)
	t.Logf("Undo: removed %q, kept %q, left %q", res.Removed, res.Kept, res.Left)
	if err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if len(res.Left) != 0 {
		t.Fatalf("Undo left %q", res.Left)
	}
	recs, err = a.store.ListSecureVMPlacements()
	if err != nil || len(recs) != 0 {
		t.Fatalf("the placement records after Undo: %+v (%v)", recs, err)
	}
	if _, err := os.Lstat(linuxvm.DesktopDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s after Undo: %v", linuxvm.DesktopDir, err)
	}
	if st := e.Status(ctx); st.Installed {
		t.Fatalf("Status after Undo: %s", labStatusLine(st))
	}
	// The control: the gate is open again.
	if _, err := a.services.Deploy(ctx, labSlug, creds); err != nil {
		t.Fatalf("the host deploy of %s after Undo: %v", labSlug, err)
	}
	copies := labHostCopies(ctx, t, a, labSlug)
	if len(copies) == 0 || !copies[0].Ours {
		t.Fatalf("after Undo the host deploy left %+v, want a copy Desktop made", copies)
	}
	t.Logf("control: the host deploy works again (%s)", copies[0].Name)
	if err := a.services.Remove(ctx, labSlug, false, false); err != nil {
		t.Errorf("removing the control's host copy: %v", err)
	}
}
