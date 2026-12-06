package linuxvm

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
)

// flip is one field set to its failing value.
type flip struct {
	name string
	set  func(r *Readings)
}

// neverHeldFlips is every fact the held row depends on, one at a time
// (design "How we test it", TestStatusNeverHeld). Each changes one field, so
// deleting the check that guards it turns its own row red.
func neverHeldFlips() []flip {
	unknownSchema := func() error {
		_, err := ParseStatus([]byte(`{"schema": 2}`))
		return err
	}
	return []flip{
		{"stale", func(r *Readings) { r.Status.CheckedUp = floatp(r.Uptime - 151) }},
		{"checked_up null, no guard result yet", func(r *Readings) { r.Status.CheckedUp = nil }},
		{"checked_up ahead of the boot clock", func(r *Readings) { r.Status.CheckedUp = floatp(r.Uptime + 5) }},
		{"uptime unread", func(r *Readings) { r.UptimeOK = false }},
		{"another boot_id", func(r *Readings) { r.Status.BootID = "00000000-0000-4000-8000-000000000002" }},
		{"this boot unread", func(r *Readings) { r.BootID = "" }},
		{"another install_id", func(r *Readings) { r.Status.InstallID = strings.Repeat("cd", 16) }},
		{"another owner_uid", func(r *Readings) { r.Install.OwnerUID = intp(fixtureUID + 1) }},
		{"owner_uid null", func(r *Readings) { r.Install.OwnerUID = nil }},
		{"stopped", func(r *Readings) { r.Status.Stopped = true }},
		{"guard failed", func(r *Readings) { r.Status.Guard.State = GuardFailed }},
		{"guard unknown", func(r *Readings) { r.Status.Guard.State = GuardUnknown }},
		{"tap down", func(r *Readings) { r.Status.Tap = TapDown }},
		{"tap unreadable", func(r *Readings) { r.Status.Tap = TapUnreadable }},
		{"host rules failed", func(r *Readings) { r.Status.HostRules = RulesFailed }},
		{"no proof", func(r *Readings) { r.Status.Proof = nil }},
		{"a proof of another gen", func(r *Readings) { r.Status.Proof.Gen = fixtureGen - 1 }},
		{"a red proof", func(r *Readings) { r.Status.Proof.OK = false }},
		{"a leak with ok still set", func(r *Readings) { r.Status.Proof.Leak = true }},
		{"earners 0 while the listing shows one", func(r *Readings) { r.Status.Proof.Earners = intp(0) }},
		{"earners null while the listing shows one", func(r *Readings) { r.Status.Proof.Earners = nil }},
		{"a listing that cannot be read", func(r *Readings) { r.ListingOK = false }},
		{"another main default route", func(r *Readings) { r.Host.MainDefault = routep("wg0", "") }},
		{"no main default route", func(r *Readings) { r.Host.MainDefault = nil }},
		{"another address set", func(r *Readings) { r.Host.Addrs = append(r.Host.Addrs, "203.0.113.5") }},
		{"own view unread", func(r *Readings) { r.Host, r.HostErr = nil, errors.New("no netlink") }},
		{"unknown schema", func(r *Readings) { r.Status, r.StatusErr = nil, unknownSchema() }},
		{"no status file", func(r *Readings) { r.Status, r.StatusErr = nil, os.ErrNotExist }},
		{"another script", func(r *Readings) { r.Install.ScriptSHA = strings.Repeat("0", 64) }},
		{"install still running", func(r *Readings) { r.Install.Phase, r.LockHeld = PhaseInstalling, true }},
		{"install stopped half way", func(r *Readings) { r.Install.Phase = PhaseInstalling }},
		{"remove under way", func(r *Readings) { r.Install.Phase = PhaseRemoving }},
		{"removed", func(r *Readings) { r.Install.Phase = PhaseRemoved }},
		{"install.json unreadable", func(r *Readings) { r.Install, r.InstallErr = nil, errors.New("bad json") }},
		{"not x86_64", func(r *Readings) { r.Arch = "arm64" }},
		{"no /dev/kvm", func(r *Readings) { r.KVM = false }},
		{"no systemd", func(r *Readings) { r.Systemd = false }},
	}
}

func TestStatusNeverHeld(t *testing.T) {
	// The positive control: a mapping that always says unknown fails here.
	control := Map(heldReadingsFixture(t))
	if control.Fence != securevm.FenceHeld || control.Network != securevm.NetConnected || !control.Installed {
		t.Fatalf("the all-good reading maps to fence %q, network %q (%s); want held and connected", control.Fence, control.Network, control.Reason)
	}
	for _, f := range neverHeldFlips() {
		t.Run(f.name, func(t *testing.T) {
			r := clone(heldReadingsFixture(t))
			f.set(&r)
			st := Map(r)
			if st.Fence == securevm.FenceHeld {
				t.Fatalf("reads held (reason %q)", st.Reason)
			}
			// Cut is a claim that the guest is off the network: only with
			// the tap down and a fresh status.
			if st.Fence == securevm.FenceCut {
				if _, why := Freshness(r); why != "" || r.Status.Tap != TapDown {
					t.Fatalf("reads cut with tap %q and freshness %q", r.Status.Tap, why)
				}
			}
		})
	}
	// The flips must not have changed the fixture itself.
	if again := Map(heldReadingsFixture(t)); again.Fence != securevm.FenceHeld {
		t.Fatal("a flip leaked into the fixture")
	}
}

// Cut appears with the tap down and a fresh status, with the guard's words.
func TestATapDownReadsCutWithTheGuardsReason(t *testing.T) {
	r := clone(heldReadingsFixture(t))
	r.Status.Tap, r.Status.Guard.State, r.Status.Guard.Reason = TapDown, GuardFailed, "drift; the fence was written back"
	st := Map(r)
	if st.Fence != securevm.FenceCut || st.Reason != i18n.T("go.linuxvm.guardSays", "reason", "drift; the fence was written back") {
		t.Fatalf("fence %q reason %q, want cut with the guard's reason", st.Fence, st.Reason)
	}
	// A cut that lowered the tap without the lock leaves guard ok: the last
	// cut's words are the reason.
	r.Status.Guard.State, r.Status.Guard.Reason = GuardOK, "match"
	r.Status.LastCut = &Cut{At: 1, Reason: "the network watcher stopped"}
	if st := Map(r); st.Fence != securevm.FenceCut || st.Reason != i18n.T("go.linuxvm.guardSays", "reason", "the network watcher stopped") {
		t.Fatalf("fence %q reason %q, want the last cut's reason", st.Fence, st.Reason)
	}
}

// The rows before the status rows, in the design's order: the first that
// matches wins.
func TestStatusRowsInOrder(t *testing.T) {
	type want struct {
		available, installed, leftovers, unfinished, update bool
		busy, reason                                        string
	}
	cases := []struct {
		name string
		set  func(r *Readings)
		want want
	}{
		{"not x86_64", func(r *Readings) { r.Arch = "arm64" }, want{reason: i18n.T("go.linuxvm.needX86")}},
		{"no kvm", func(r *Readings) { r.KVM = false }, want{reason: i18n.T("go.linuxvm.needKVM")}},
		{"no systemd", func(r *Readings) { r.Systemd = false }, want{reason: i18n.T("go.linuxvm.needSystemd")}},
		{"server mode", func(r *Readings) { r.ServerUnit, r.DesktopDir, r.Install, r.Status = true, false, nil, nil },
			want{reason: i18n.T("go.linuxvm.serverInstall")}},
		{"a server unit beside a Desktop folder is Desktop's", func(r *Readings) { r.ServerUnit = true },
			want{available: true, installed: true}},
		{"another user", func(r *Readings) { r.Install.OwnerUID = intp(1001) }, want{reason: i18n.T("go.linuxvm.otherUser")}},
		{"nothing installed", func(r *Readings) { r.DesktopDir, r.Install, r.Status = false, nil, nil }, want{available: true}},
		{"folder without install.json", func(r *Readings) { r.Install, r.Status = nil, nil }, want{available: true, leftovers: true}},
		{"removed", func(r *Readings) { r.Install.Phase = PhaseRemoved }, want{available: true, leftovers: true}},
		{"installing, lock held", func(r *Readings) { r.Install.Phase, r.Install.Step, r.LockHeld = PhaseInstalling, "first-boot", true },
			want{available: true, busy: "install"}},
		{"removing, lock held", func(r *Readings) { r.Install.Phase, r.LockHeld = PhaseRemoving, true }, want{available: true, busy: "undo"}},
		{"installing, lock free", func(r *Readings) { r.Install.Phase = PhaseInstalling },
			want{available: true, unfinished: true, reason: i18n.T("go.linuxvm.unfinished")}},
		{"lock unread", func(r *Readings) { r.Install.Phase, r.LockErr = PhaseInstalling, errors.New("no /proc/locks") },
			want{available: true, unfinished: true, reason: i18n.T("go.linuxvm.lockUnread", "error", "no /proc/locks")}},
		{"another script", func(r *Readings) { r.Install.ScriptSHA = strings.Repeat("1", 64) },
			want{available: true, installed: true, update: true, reason: i18n.T("go.linuxvm.updateNeeded")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := clone(heldReadingsFixture(t))
			c.set(&r)
			st := Map(r)
			got := want{st.Available, st.Installed, st.Leftovers, st.Unfinished, st.UpdateNeeded, st.Busy, st.Reason}
			if !st.Available {
				got.reason = st.Unavailable
			}
			if c.want.available && c.want.installed && c.want.reason == "" {
				got.reason = "" // a held fence has no reason; this row only checks the flags
			}
			if got != c.want {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
			if st.Platform != "linux" || !st.NoScreen {
				t.Fatalf("platform %q noScreen %v", st.Platform, st.NoScreen)
			}
		})
	}
}

func TestABusyInstallNamesItsStep(t *testing.T) {
	r := clone(heldReadingsFixture(t))
	r.Install.Phase, r.Install.Step, r.LockHeld = PhaseInstalling, "path-check", true
	if st := Map(r); st.Step != i18n.T("go.linuxvm.step.pathCheck") || st.Fraction != -1 {
		t.Fatalf("step %q fraction %v", st.Step, st.Fraction)
	}
}

// Network is connected only with all three facts (the worker answered within
// 10 s, its Docker is ready, the guest's internet check is recent) on top of
// the fence's own state.
func TestNetworkNeedsAllThreeFacts(t *testing.T) {
	cases := []struct {
		name string
		set  func(r *Readings)
		why  string
	}{
		{"no reply", func(r *Readings) { r.Worker, r.WorkerErr = nil, errors.New("dial") }, i18n.T("go.linuxvm.workerSilent")},
		{"a key Desktop refuses", func(r *Readings) { r.Worker, r.WorkerErr = nil, errBadKey }, i18n.T("go.linuxvm.badKey")},
		{"an old reply", func(r *Readings) { r.WorkerAge = WorkerFresh + time.Second }, i18n.T("go.linuxvm.workerSilent")},
		{"no Docker", func(r *Readings) { r.Worker.DockerAvailable = false }, i18n.T("go.linuxvm.noDocker")},
		{"no internet check", func(r *Readings) { r.Status.GuestInternetUp = nil }, i18n.T("go.linuxvm.noInternet")},
		{"an old internet check", func(r *Readings) { r.Status.GuestInternetUp = floatp(r.Uptime - 151) }, i18n.T("go.linuxvm.noInternet")},
		{"an internet check ahead of the clock", func(r *Readings) { r.Status.GuestInternetUp = floatp(r.Uptime + 1) }, i18n.T("go.linuxvm.noInternet")},
		{"guest stopped", func(r *Readings) { r.Status.Guest = GuestStopped }, i18n.T("go.linuxvm.guestStopped")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := clone(heldReadingsFixture(t))
			c.set(&r)
			st := Map(r)
			if st.Network != securevm.NetDisconnected {
				t.Fatalf("network %q, want disconnected", st.Network)
			}
			if st.Fence == securevm.FenceHeld && st.Reason != c.why {
				t.Fatalf("reason %q, want %q", st.Reason, c.why)
			}
		})
	}
	r := clone(heldReadingsFixture(t))
	r.Status.Stopped, r.Status.Tap = true, TapDown
	if st := Map(r); st.Network != securevm.NetOff || st.Fence != securevm.FenceCut || st.Reason != i18n.T("go.linuxvm.stopped") {
		t.Fatalf("stopped VM: network %q fence %q reason %q", st.Network, st.Fence, st.Reason)
	}
	r.Status.Tap = TapUp
	if st := Map(r); st.Fence != securevm.FenceUnknown {
		t.Fatalf("a stopped VM whose tap reads up shows fence %q, want unknown", st.Fence)
	}
}

func TestALeakReadsReproveWithTheFailLines(t *testing.T) {
	r := clone(heldReadingsFixture(t))
	r.Status.Proof.OK, r.Status.Proof.Leak = false, true
	r.Status.Proof.Lines = append(r.Status.Proof.Lines, "FAIL  lan-device 192.0.2.20:22 answered the guest (reached)")
	st := Map(r)
	if st.Fence != securevm.FenceReprove || st.Reason != i18n.T("go.linuxvm.leak", "lines", "lan-device 192.0.2.20:22 answered the guest (reached)") {
		t.Fatalf("fence %q reason %q", st.Fence, st.Reason)
	}
	// Start moves gen past the leak proof: with the tap up again the old
	// leak no longer matches, and the page reads unproven.
	r.Status.Gen++
	if st := Map(r); st.Fence != securevm.FenceUnproven {
		t.Fatalf("after Start the old leak reads %q, want unproven", st.Fence)
	}
	// If Start's pass could not raise the tap, the leak row still matches.
	r.Status.Tap = TapDown
	if st := Map(r); st.Fence != securevm.FenceReprove {
		t.Fatalf("a held leak with the tap down reads %q, want reprove-needed", st.Fence)
	}
}

func TestChangesListTheCutsNewestFirst(t *testing.T) {
	r := clone(heldReadingsFixture(t))
	r.Status.Cuts = []Cut{{At: 100, Reason: "first"}, {At: 200, Reason: "second"}}
	st := Map(r)
	if len(st.Changes) != 3 || st.Changes[0] != i18n.T("go.linuxvm.checkedAgo", "seconds", "30") {
		t.Fatalf("changes %q", st.Changes)
	}
	cut := func(at int64, reason string) string {
		return i18n.T("go.linuxvm.cutAt", "time", time.Unix(at, 0).Format("15:04"), "reason", reason)
	}
	if st.Changes[1] != cut(200, "second") || st.Changes[2] != cut(100, "first") {
		t.Fatalf("cuts not newest first: %q", st.Changes)
	}
	if !st.ProvedAt.Equal(time.Unix(r.Status.Proof.CheckedAt, 0)) {
		t.Fatalf("ProvedAt %v", st.ProvedAt)
	}
}

func TestTheProofShowsTheRedStepAsCIOnly(t *testing.T) {
	st := Map(heldReadingsFixture(t))
	if st.Proof == nil || !st.Proof.Green || len(st.Proof.Steps) == 0 {
		t.Fatalf("proof %+v", st.Proof)
	}
	red := st.Proof.Steps[0]
	if red.ID != StepRed || red.Kind != securevm.KindRed || red.Outcome != securevm.NotApplicable || red.Detail != i18n.T("go.linuxvm.redInCI") {
		t.Fatalf("first step %+v, want the red step as n/a", red)
	}
	if st.Proof.Why != i18n.T("go.linuxvm.guestReports") {
		t.Fatalf("why %q", st.Proof.Why)
	}
}

// The install command shows only while nothing is installed; a sudo line for
// a wrapper verb shows in any state.
func TestTheInstallCommandLeavesOnceInstallJSONIsThere(t *testing.T) {
	r := clone(heldReadingsFixture(t))
	r.AdminCommand = "sudo sh -c 'x'"
	if st := Map(r); st.AdminCommand != "" {
		t.Fatalf("an installed VM still shows the install command %q", st.AdminCommand)
	}
	r.AdminCommand = SudoCommand(VerbStop)
	if st := Map(r); st.AdminCommand != SudoCommand(VerbStop) {
		t.Fatalf("the sudo line is %q", st.AdminCommand)
	}
	r.DesktopDir, r.Install, r.Status, r.AdminCommand = false, nil, nil, "sudo sh -c 'x'"
	if st := Map(r); st.AdminCommand != "sudo sh -c 'x'" || st.Installed {
		t.Fatalf("nothing installed: command %q", st.AdminCommand)
	}
}
