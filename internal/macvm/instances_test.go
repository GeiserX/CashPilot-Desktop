// The copy check reads macOS commands; on Windows the package only has to
// build.
//go:build !windows

package macvm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A Tart that runs the VM from an old mount of the TART_HOME volume, and the
// Virtualization XPC service it started, which launchd adopted. The paths are
// made up: what counts is that they are not under the fixture's TART_HOME.
const (
	staleTart = "4242 /Library/Application Support/CashPilot/SecureVM/bin/tart.app/Contents/MacOS/tart run " + VMName + " --vnc-experimental --no-graphics\n"
	staleXPC  = "p4300\nccom.apple.Virtualization.VirtualMachine\nftxt\nn/System/Library/Frameworks/Virtualization.framework/XPCServices/com.apple.Virtualization.VirtualMachine.xpc/Contents/MacOS/com.apple.Virtualization.VirtualMachine\nf12\nn/Volumes/External/tart-home/vms/" + VMName + "/disk.img\n"
)

// startFixture is guardFixture with the VM's files in place and Tart's start
// replaced: it records each start and fails it, so Start ends there.
func startFixture(t *testing.T) (*Daemon, *fakeHost, *[][]string, *[]string) {
	t.Helper()
	d, h := guardFixture(t)
	var inst Install
	if err := ReadJSON(d.state(InstallFile), &inst); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(VMDir(inst.TartHome), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(VMDir(inst.TartHome), "config.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	var starts [][]string
	var logs []string
	d.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	oldStart, oldCopies, oldStop, oldSettle, oldPoll := startTart, copiesWait, stopWait, stopSettle, copiesPoll
	startTart = func(_ Install, _, _ string, args ...string) (*exec.Cmd, error) {
		starts = append(starts, args)
		return nil, errors.New("test: no Tart here")
	}
	copiesWait, stopWait, stopSettle, copiesPoll = 0, 0, 0, time.Millisecond
	t.Cleanup(func() {
		startTart, copiesWait, stopWait, stopSettle, copiesPoll = oldStart, oldCopies, oldStop, oldSettle, oldPoll
	})
	h.vmRuns = false
	return d, h, &starts, &logs
}

// The incident: Tart says the VM is not running, because the old Tart's lock
// is on an old mount, while that Tart and its XPC service still run the VM
// from the same disk. No second copy may start, and the status says why.
func TestStartRefusesACopyTartDoesNotList(t *testing.T) {
	for _, tc := range []struct {
		name, procs, files, pids string
	}{
		{"tart run and XPC", staleTart, staleXPC, "4242, 4300"},
		{"tart run only", staleTart, "", "4242"},
		{"XPC holding the disk only", "", staleXPC, "4300"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, h, starts, _ := startFixture(t)
			h.procs, h.openFiles = tc.procs, tc.files
			d.start(context.Background())
			if len(*starts) != 0 {
				t.Fatalf("a second copy was started: %v", *starts)
			}
			if !errors.Is(d.startErr, errTwoCopies) {
				t.Fatalf("start error = %v, want the two-copies error", d.startErr)
			}
			st, err := ReadStatus(d.P)
			if err != nil {
				t.Fatal(err)
			}
			if st.OtherCopies != tc.pids || !strings.Contains(st.StartError, tc.pids) {
				t.Fatalf("status names no copy: %+v", st)
			}
		})
	}
}

// A check that cannot be made never counts as "nothing runs".
func TestStartRefusesWhenTheCopyCheckFails(t *testing.T) {
	d, h, starts, _ := startFixture(t)
	h.lsofFails = true
	d.start(context.Background())
	if len(*starts) != 0 {
		t.Fatalf("started without knowing what runs: %v", *starts)
	}
	if d.startErr == nil || !strings.Contains(d.startErr.Error(), "could not check whether the Secure VM already runs") {
		t.Fatalf("start error = %v", d.startErr)
	}
	if st, err := ReadStatus(d.P); err != nil || st.StartError == "" {
		t.Fatalf("status has no reason: %+v %v", st, err)
	}
}

// With nothing running, the start goes on to Tart as before.
func TestStartRunsTartWhenNoCopyRuns(t *testing.T) {
	d, _, starts, _ := startFixture(t)
	if err := d.Start(context.Background(), StartOptions{}); err == nil || !strings.Contains(err.Error(), "test: no Tart here") {
		t.Fatalf("Start = %v, want the stub's error", err)
	}
	if len(*starts) != 1 || !slices.Contains((*starts)[0], "run") || !slices.Contains((*starts)[0], VMName) {
		t.Fatalf("Tart was not started once: %v", *starts)
	}
}

// A VM that Tart lists is left to the guard, as before.
func TestStartLeavesAListedVMToTheGuard(t *testing.T) {
	d, h, starts, _ := startFixture(t)
	h.vmRuns, h.procs = true, staleTart
	if err := d.Start(context.Background(), StartOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(*starts) != 0 {
		t.Fatalf("a listed VM was started again: %v", *starts)
	}
}

// The restart for a new own IP: `tart stop` says the VM is not running, but
// the old copy still holds the disk. The daemon must not start a second copy,
// must say so in the status and the log, and must not kill anything.
func TestRestartWaitsForEveryCopyAndKeepsTheOldOne(t *testing.T) {
	d, h, starts, logs := startFixture(t)
	h.vmRuns, h.procs, h.openFiles = true, staleTart, staleXPC
	d.restart(context.Background())
	if !slices.ContainsFunc(h.calls, func(c string) bool { return strings.HasSuffix(c, " stop "+VMName) }) {
		t.Fatalf("the restart did not stop the VM: %v", h.calls)
	}
	if len(*starts) != 0 {
		t.Fatalf("a second copy was started: %v", *starts)
	}
	if !errors.Is(d.startErr, errTwoCopies) {
		t.Fatalf("start error = %v", d.startErr)
	}
	if st, err := ReadStatus(d.P); err != nil || st.OtherCopies != "4242, 4300" {
		t.Fatalf("status: %+v %v", st, err)
	}
	if !slices.ContainsFunc(*logs, func(l string) bool { return strings.Contains(l, "restart:") && strings.Contains(l, "4242") }) {
		t.Fatalf("no log line: %v", *logs)
	}
	for _, c := range h.calls {
		if strings.HasPrefix(c, "/bin/kill") || strings.Contains(c, "pkill") {
			t.Fatalf("the daemon killed a process: %s", c)
		}
	}
}

// A copy that goes within the wait (an XPC service outliving `tart stop` for a
// moment) does not block the restart.
func TestRestartStartsOnceTheCopiesAreGone(t *testing.T) {
	d, h, starts, _ := startFixture(t)
	stopWait = 5 * time.Second
	h.vmRuns, h.openFiles = true, staleXPC
	h.onLsof = map[int]func(*fakeHost){3: func(h *fakeHost) { h.openFiles = "" }}
	d.restart(context.Background())
	if len(*starts) != 1 {
		t.Fatalf("starts = %v, want one after the copy went", *starts)
	}
}

// running reports a copy that Tart does not list, so the guard and the stop
// checks see it.
func TestRunningSeesACopyTartDoesNotList(t *testing.T) {
	d, h, _, _ := startFixture(t)
	var inst Install
	_ = ReadJSON(d.state(InstallFile), &inst)
	if run, err := d.running(context.Background(), inst); err != nil || run {
		t.Fatalf("clean host: running = %v, %v", run, err)
	}
	h.openFiles = staleXPC
	if run, err := d.running(context.Background(), inst); err != nil || !run {
		t.Fatalf("stale copy: running = %v, %v", run, err)
	}
	h.openFiles, h.lsofFails = "", true
	if _, err := d.running(context.Background(), inst); err == nil {
		t.Fatal("a failed read was taken for an answer")
	}
}

func TestTartRunsVM(t *testing.T) {
	for line, want := range map[string]bool{
		"/Library/Application Support/CashPilot/SecureVM/bin/tart.app/Contents/MacOS/tart run " + VMName + " --no-graphics": true,
		"tart run --no-graphics " + VMName:                                                true,
		"/usr/bin/sudo -u earnerowner -H /usr/bin/env -i PATH=/x /opt/tart run " + VMName: true,
		"/opt/tart stop " + VMName:                                                        false,
		"/opt/tart list --format json":                                                    false,
		"/opt/tart run other-vm":                                                          false,
		"/opt/tart-helper run " + VMName:                                                  false,
		"/usr/bin/vim notes-tart-run " + VMName:                                           false,
	} {
		if got := TartRunsVM(strings.Fields(line)); got != want {
			t.Errorf("TartRunsVM(%q) = %v, want %v", line, got, want)
		}
	}
}

func TestOpenFiles(t *testing.T) {
	got := OpenFiles("p10\nclaunchd\nfcwd\nn/\np20\ncsome tool\nf5\nn/a b/disk.img\nn/x\npbad\nn/ignored\n")
	if got[10].Cmd != "launchd" || !slices.Equal(got[10].Names, []string{"/"}) ||
		got[20].Cmd != "some tool" || !slices.Equal(got[20].Names, []string{"/a b/disk.img", "/x"}) || len(got) != 2 {
		t.Fatalf("OpenFiles = %v", got)
	}
}

// lsof that cannot read a file of a process that can run a VM gives no
// answer: that file may be the disk. The same note for another process is
// not about the VM.
func TestCopiesRefuseAnUnreadVMProcess(t *testing.T) {
	d, h, starts, _ := startFixture(t)
	h.openFiles = "p4300\nccom.apple.Virtualization.VirtualMachine\nf12\nnFD info error: Operation not permitted\n"
	d.start(context.Background())
	if len(*starts) != 0 || d.startErr == nil || !strings.Contains(d.startErr.Error(), "process 4300") {
		t.Fatalf("starts=%v err=%v", *starts, d.startErr)
	}
	d, h, starts, _ = startFixture(t)
	h.openFiles = "p500\ncmdworker\nf3\nnno more information\np4301\nccom.apple.Virtualization.VirtualMachine\nf4\nn/Users/earnerowner/can't stop.txt\n"
	if err := d.Start(context.Background(), StartOptions{}); err == nil || len(*starts) != 1 {
		t.Fatalf("an unread file of an unrelated process, or a path that looks like a note, blocked the start: %v %v", err, *starts)
	}
}

// The incident's own shape: Tart does not list the VM and its stop fails
// with "is not running", while the old XPC service holds the disk.
func TestRestartWhenTartSaysNotRunning(t *testing.T) {
	d, h, starts, _ := startFixture(t)
	h.vmRuns, h.stopNotRunning, h.openFiles = false, true, staleXPC
	d.restart(context.Background())
	if len(*starts) != 0 || !errors.Is(d.startErr, errTwoCopies) {
		t.Fatalf("starts=%v err=%v", *starts, d.startErr)
	}
}

// A listed VM stays a running VM when the process scan fails.
func TestListedVMRunsWhenTheScanFails(t *testing.T) {
	d, h, starts, _ := startFixture(t)
	h.vmRuns, h.lsofFails = true, true
	if err := d.Start(context.Background(), StartOptions{}); err != nil || len(*starts) != 0 {
		t.Fatalf("err=%v starts=%v", err, *starts)
	}
}

// After a refused start, the daemon names the copies that still run, and
// starts again once the owner stopped them.
func TestRetryAfterCopies(t *testing.T) {
	d, h, _, _ := startFixture(t)
	h.openFiles = staleXPC
	d.startErr = copiesError{pids: []int{4242, 4300}}
	if d.retryAfterCopies(context.Background()) {
		t.Fatal("retried while a copy still runs")
	}
	if !strings.Contains(d.startErr.Error(), "process 4300 still") {
		t.Fatalf("start error not refreshed: %v", d.startErr)
	}
	h.openFiles = ""
	if !d.retryAfterCopies(context.Background()) {
		t.Fatal("no retry once the copies are gone")
	}
}

func TestTwoCopiesText(t *testing.T) {
	if twoCopiesText(Status{}) != "" {
		t.Fatal("text without copies")
	}
	if got := twoCopiesText(Status{OtherCopies: "4242, 4300"}); !strings.Contains(got, "4242, 4300") {
		t.Fatalf("text = %q", got)
	}
}

// A start waits for a copy that goes away by itself, then starts.
func TestStartWaitsForALingeringCopy(t *testing.T) {
	d, h, starts, _ := startFixture(t)
	copiesWait = 5 * time.Second
	h.openFiles = staleXPC
	h.onLsof = map[int]func(*fakeHost){2: func(h *fakeHost) { h.openFiles = "" }}
	_ = d.Start(context.Background(), StartOptions{})
	if len(*starts) != 1 {
		t.Fatalf("starts = %v", *starts)
	}
}

// A restart whose check fails does not start.
func TestRestartRefusesWhenTheCheckFails(t *testing.T) {
	d, h, starts, _ := startFixture(t)
	h.vmRuns, h.lsofFails = true, true
	h.stopFails = false
	h.onPS = nil
	d.restart(context.Background())
	if len(*starts) != 0 || d.startErr == nil || !strings.Contains(d.startErr.Error(), "could not check that the Secure VM stopped") {
		t.Fatalf("starts=%v err=%v", *starts, d.startErr)
	}
}

// The daemon loop's retry: a refused start waits while copies run, and starts
// once they are gone; a held restart does the same.
func TestRetryStartsOnceTheCopiesAreGone(t *testing.T) {
	for _, restart := range []bool{false, true} {
		d, h, starts, _ := startFixture(t)
		h.openFiles = staleXPC
		d.startErr = copiesError{pids: []int{4300}}
		d.restartPending = restart
		d.retry(context.Background())
		if len(*starts) != 0 || !errors.Is(d.startErr, errTwoCopies) {
			t.Fatalf("restart=%v: started while a copy runs: %v %v", restart, *starts, d.startErr)
		}
		if st, err := ReadStatus(d.P); err != nil || st.OtherCopies != "4300" {
			t.Fatalf("status: %+v %v", st, err)
		}
		h.openFiles = ""
		d.restartAt = time.Time{}
		d.retry(context.Background())
		if len(*starts) != 1 {
			t.Fatalf("restart=%v: starts = %v", restart, *starts)
		}
		if restart && !d.restartPending {
			t.Fatal("a failed restart was dropped")
		}
	}
}
