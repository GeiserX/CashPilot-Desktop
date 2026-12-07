package linuxvm

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// flip is one field set to its failing value. fence, when set, is the only
// fence the flip may read.
type flip struct {
	name  string
	set   func(r *Readings)
	fence string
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
		{"stale", func(r *Readings) { r.Status.CheckedUp = floatp(r.Uptime - 151) }, ""},
		{"checked_up null, no guard result yet", func(r *Readings) { r.Status.CheckedUp = nil }, ""},
		{"checked_up ahead of the boot clock", func(r *Readings) { r.Status.CheckedUp = floatp(r.Uptime + 5) }, ""},
		{"uptime unread", func(r *Readings) { r.UptimeOK = false }, ""},
		{"another boot_id", func(r *Readings) { r.Status.BootID = "00000000-0000-4000-8000-000000000002" }, ""},
		// The script writes "" when it cannot read boot_id either: only the
		// check on this boot's own id stops held then.
		{"this boot unread", func(r *Readings) { r.BootID, r.Status.BootID = "", "" }, ""},
		{"another install_id", func(r *Readings) { r.Status.InstallID = strings.Repeat("cd", 16) }, ""},
		{"another owner_uid", func(r *Readings) { r.Install.OwnerUID = intp(fixtureUID + 1) }, ""},
		{"owner_uid null", func(r *Readings) { r.Install.OwnerUID = nil }, ""},
		{"stopped", func(r *Readings) { r.Status.Stopped = true }, ""},
		{"guard failed", func(r *Readings) { r.Status.Guard.State = GuardFailed }, ""},
		{"guard unknown", func(r *Readings) { r.Status.Guard.State = GuardUnknown }, ""},
		{"tap down", func(r *Readings) { r.Status.Tap = TapDown }, ""},
		{"tap unreadable", func(r *Readings) { r.Status.Tap = TapUnreadable }, ""},
		{"host rules failed", func(r *Readings) { r.Status.HostRules = RulesFailed }, ""},
		{"no proof", func(r *Readings) { r.Status.Proof = nil }, ""},
		{"a proof of another gen", func(r *Readings) { r.Status.Proof.Gen = fixtureGen - 1 }, ""},
		{"a red proof", func(r *Readings) { r.Status.Proof.OK = false }, ""},
		// Guest text in a proof line can carry a newline, and the next line
		// then has a head Desktop does not know: a proof it cannot read is
		// not held.
		{"a proof line Desktop cannot read", func(r *Readings) {
			r.Status.Proof.Lines = append(slices.Clone(r.Status.Proof.Lines), "XXXXXXinjected by the guest")
		}, securevm.FenceUnproven},
		// The tap reads up, so Desktop cannot say the guest is cut off.
		{"a leak with ok still set", func(r *Readings) { r.Status.Proof.Leak = true }, securevm.FenceUnknown},
		{"a leak with ok still set and the tap down", func(r *Readings) {
			r.Status.Proof.Leak, r.Status.Tap = true, TapDown
		}, securevm.FenceReprove},
		// gen moved after the leak, so the leak row does not match: the tap
		// is down, so the page reads cut, not reprove-needed.
		{"a leak proof of an older gen with the tap down", func(r *Readings) {
			r.Status.Proof.OK, r.Status.Proof.Leak, r.Status.Proof.Gen, r.Status.Tap = false, true, fixtureGen-1, TapDown
		}, securevm.FenceCut},
		{"earners 0 while the listing shows one", func(r *Readings) { r.Status.Proof.Earners = intp(0) }, ""},
		{"earners null while the listing shows one", func(r *Readings) { r.Status.Proof.Earners = nil }, ""},
		{"a listing that cannot be read", func(r *Readings) { r.ListingOK = false }, ""},
		// The listing shows no earner (it can be up to 600 s old), but
		// Desktop holds a deploying, placed or removing record for this
		// install.
		{"earners 0 while a record shows one", func(r *Readings) { r.Managed, r.Records, r.Status.Proof.Earners = 0, 1, intp(0) }, ""},
		{"earners 0 while a removal did not finish", func(r *Readings) {
			r.Managed, r.Records, r.Status.Proof.Earners = 0, 1, intp(0)
			r.Placements = []store.SecureVMPlacement{{Slug: "iproyal", State: store.PlacementRemoving, InstallID: fixtureInstallID}}
		}, ""},
		{"earners null while a record shows one", func(r *Readings) { r.Managed, r.Records, r.Status.Proof.Earners = 0, 1, nil }, ""},
		{"earners 0 while the records cannot be read", func(r *Readings) {
			r.Managed, r.RecordsErr, r.Status.Proof.Earners = 0, errors.New("database is locked"), intp(0)
		}, ""},
		{"another main default route", func(r *Readings) { r.Host.MainDefault = routep("wg0", "") }, ""},
		{"no main default route", func(r *Readings) { r.Host.MainDefault = nil }, ""},
		{"another address set", func(r *Readings) { r.Host.Addrs = append(r.Host.Addrs, "203.0.113.5") }, ""},
		{"own view unread", func(r *Readings) { r.Host, r.HostErr = nil, errors.New("no netlink") }, ""},
		{"unknown schema", func(r *Readings) { r.Status, r.StatusErr = nil, unknownSchema() }, ""},
		{"no status file", func(r *Readings) { r.Status, r.StatusErr = nil, os.ErrNotExist }, ""},
		{"another script", func(r *Readings) { r.Install.ScriptSHA = strings.Repeat("0", 64) }, ""},
		{"install still running", func(r *Readings) { r.Install.Phase, r.LockHeld = PhaseInstalling, true }, ""},
		{"install stopped half way", func(r *Readings) { r.Install.Phase = PhaseInstalling }, ""},
		{"remove under way", func(r *Readings) { r.Install.Phase = PhaseRemoving }, ""},
		{"removed", func(r *Readings) { r.Install.Phase = PhaseRemoved }, ""},
		{"install.json unreadable", func(r *Readings) { r.Install, r.InstallErr = nil, errors.New("bad json") }, ""},
		{"install.json unparsable, this owner", func(r *Readings) {
			r.Install, r.InstallErr, r.InstallOwner = nil, errors.New("schema 2"), intp(fixtureUID)
		}, ""},
		{"not x86_64", func(r *Readings) { r.Arch = "arm64" }, ""},
		{"no /dev/kvm", func(r *Readings) { r.KVM = false }, ""},
		{"no systemd", func(r *Readings) { r.Systemd = false }, ""},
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
			if f.fence != "" && st.Fence != f.fence {
				t.Fatalf("reads %q (reason %q), want %q", st.Fence, st.Reason, f.fence)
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
	// The control for the record rows: with no earner listed and none
	// recorded, a proof that saw none still reads held.
	r := clone(heldReadingsFixture(t))
	r.Managed, r.Status.Proof.Earners = 0, intp(0)
	if st := Map(r); st.Fence != securevm.FenceHeld {
		t.Fatalf("no earner anywhere reads %q (%s), want held", st.Fence, st.Reason)
	}
	// The flips must not have changed the fixture itself.
	if again := Map(heldReadingsFixture(t)); again.Fence != securevm.FenceHeld {
		t.Fatal("a flip leaked into the fixture")
	}
}

// The proof card and the fence row agree on a proof Desktop cannot read: the
// card shows it broken, and the fence is not held.
func TestAnUnreadableProofIsNotHeld(t *testing.T) {
	r := clone(heldReadingsFixture(t))
	r.Status.Proof.Lines = append(slices.Clone(r.Status.Proof.Lines), "XXXXXXinjected by the guest")
	st := Map(r)
	if st.Proof == nil || st.Proof.Green {
		t.Fatalf("proof card %+v, want not green", st.Proof)
	}
	if !slices.ContainsFunc(st.Proof.Steps, func(s securevm.ProofStep) bool { return s.Outcome == securevm.Broken }) {
		t.Fatalf("proof steps %+v, want a broken step", st.Proof.Steps)
	}
	if st.Fence != securevm.FenceUnproven {
		t.Fatalf("fence %q (reason %q), want unproven", st.Fence, st.Reason)
	}
}

// A status that is not fresh, from another boot or install, or with no guard
// result reads unknown on both Fence and Network, with its own reason. Each
// row breaks one check of Freshness, so deleting that check turns it red.
func TestAStatusThatIsNotFreshReadsUnknown(t *testing.T) {
	unknownSchema := func() error {
		_, err := ParseStatus([]byte(`{"schema": 2}`))
		return err
	}
	cases := []struct {
		name string
		set  func(r *Readings)
		why  string
	}{
		{"stale", func(r *Readings) { r.Status.CheckedUp = floatp(r.Uptime - 200) }, i18n.T("go.linuxvm.stale", "age", "3m20s")},
		{"checked_up null", func(r *Readings) { r.Status.CheckedUp = nil }, i18n.T("go.linuxvm.guardSilent")},
		{"checked_up ahead", func(r *Readings) { r.Status.CheckedUp = floatp(r.Uptime + 5) }, i18n.T("go.linuxvm.clockAhead")},
		{"uptime unread", func(r *Readings) { r.UptimeOK = false }, i18n.T("go.linuxvm.uptimeUnread")},
		{"another boot_id", func(r *Readings) { r.Status.BootID = "00000000-0000-4000-8000-000000000002" }, i18n.T("go.linuxvm.otherBoot")},
		{"this boot unread", func(r *Readings) { r.BootID, r.Status.BootID = "", "" }, i18n.T("go.linuxvm.otherBoot")},
		{"another install_id", func(r *Readings) { r.Status.InstallID = strings.Repeat("cd", 16) }, i18n.T("go.linuxvm.otherInstall")},
		// guard.state unknown with a fresh checked_up and the tap up: only
		// the guard-unknown check keeps this from reading connected.
		{"guard unknown", func(r *Readings) { r.Status.Guard.State = GuardUnknown }, i18n.T("go.linuxvm.guardSilent")},
		{"unknown schema", func(r *Readings) { r.Status, r.StatusErr = nil, unknownSchema() }, ""},
		{"no status file", func(r *Readings) { r.Status, r.StatusErr = nil, os.ErrNotExist }, i18n.T("go.linuxvm.noReport")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := clone(heldReadingsFixture(t))
			c.set(&r)
			_, why := Freshness(r)
			if why == "" {
				t.Fatal("Freshness trusts this status")
			}
			st := Map(r)
			if st.Fence != securevm.FenceUnknown || st.Network != securevm.NetUnknown || st.Reason != why {
				t.Fatalf("fence %q network %q reason %q; want unknown, unknown and %q", st.Fence, st.Network, st.Reason, why)
			}
			if c.why != "" && why != c.why {
				t.Fatalf("reason %q, want %q", why, c.why)
			}
			if st.Checked != "" || len(st.Cuts) != 0 || st.NetChecks != nil || st.GuardWords != "" {
				t.Fatalf("a status that is not fresh shows its facts: %+v", st)
			}
		})
	}
	// The guard cannot cut the guest: unknown, with the command to run.
	for name, set := range map[string]func(r *Readings){
		"tap unreadable":             func(r *Readings) { r.Status.Tap = TapUnreadable },
		"guard failed with tap up":   func(r *Readings) { r.Status.Guard.State = GuardFailed },
		"guard failed, rules failed": func(r *Readings) { r.Status.Guard.State, r.Status.HostRules = GuardFailed, RulesFailed },
	} {
		r := clone(heldReadingsFixture(t))
		set(&r)
		if st := Map(r); st.Fence != securevm.FenceUnknown || st.Reason != i18n.T("go.linuxvm.cannotCut", "command", "sudo cashpilot-vm stop") {
			t.Errorf("%s: fence %q reason %q", name, st.Fence, st.Reason)
		}
	}
}

// Cut appears with the tap down and a fresh status, with the guard's words.
func TestATapDownReadsCutWithTheGuardsReason(t *testing.T) {
	r := clone(heldReadingsFixture(t))
	r.Status.Tap, r.Status.Guard.State, r.Status.Guard.Reason = TapDown, GuardFailed, "drift; the fence was written back"
	st := Map(r)
	if st.Fence != securevm.FenceCut || st.Reason != i18n.T("go.linuxvm.cut") || st.GuardWords != "drift; the fence was written back" {
		t.Fatalf("fence %q reason %q words %q, want cut with the guard's words", st.Fence, st.Reason, st.GuardWords)
	}
	// A cut that lowered the tap without the lock leaves guard ok: the last
	// cut's words are the guard's.
	r.Status.Guard.State, r.Status.Guard.Reason = GuardOK, "match"
	r.Status.LastCut = &Cut{At: 1, Reason: "the network watcher stopped"}
	if st := Map(r); st.Fence != securevm.FenceCut || st.GuardWords != "the network watcher stopped" {
		t.Fatalf("fence %q words %q, want the last cut's words", st.Fence, st.GuardWords)
	}
	// The host rules failed with the guard ok and the tap up: Desktop's
	// reason, and the guard's words beside it.
	r = clone(heldReadingsFixture(t))
	r.Status.HostRules, r.Status.Guard.Reason = RulesFailed, "the host rules could not be written"
	if st := Map(r); st.Reason != i18n.T("go.linuxvm.hostRules") || st.GuardWords != "the host rules could not be written" {
		t.Fatalf("reason %q words %q", st.Reason, st.GuardWords)
	}
}

// Only the script's own text is the guard's words. Every reason Desktop
// writes itself leaves GuardWords empty, so the page never marks Desktop's
// translated words as the guard's.
func TestOnlyTheGuardsTextIsMarkedAsItsWords(t *testing.T) {
	for name, set := range map[string]func(r *Readings){
		"stopped":         func(r *Readings) { r.Status.Stopped, r.Status.Tap = true, TapDown },
		"stale":           func(r *Readings) { r.Status.CheckedUp = floatp(r.Uptime - 200) },
		"checking":        func(r *Readings) { r.Status.Proof = nil },
		"network changed": func(r *Readings) { r.Host.Addrs = append(r.Host.Addrs, "203.0.113.5") },
		"tap unreadable":  func(r *Readings) { r.Status.Tap = TapUnreadable },
		"a leak":          func(r *Readings) { r.Status.Proof.Leak = true },
		"worker silent":   func(r *Readings) { r.Worker, r.WorkerErr = nil, errors.New("dial") },
		"update":          func(r *Readings) { r.Install.ScriptSHA = strings.Repeat("1", 64) },
		"held":            func(r *Readings) {},
	} {
		r := clone(heldReadingsFixture(t))
		set(&r)
		if st := Map(r); st.GuardWords != "" {
			t.Errorf("%s: Desktop's reason %q comes with guard words %q", name, st.Reason, st.GuardWords)
		}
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
		// A newer script's install.json this Desktop cannot parse still
		// names its owner: another user's is never offered Undo.
		{"another user's install.json Desktop cannot parse", func(r *Readings) {
			r.Install, r.Status, r.InstallErr, r.InstallOwner = nil, nil, errors.New("install.json: schema 2"), intp(1001)
		}, want{reason: i18n.T("go.linuxvm.otherUser")}},
		{"an install.json with no owner Desktop can read", func(r *Readings) {
			r.Install, r.Status, r.InstallErr = nil, nil, errors.New("install.json: unexpected end of JSON input")
		}, want{reason: i18n.T("go.linuxvm.installOwnerUnread", "error", "install.json: unexpected end of JSON input", "command", SudoCommand(VerbRemove))}},
		{"this user's install.json Desktop cannot parse", func(r *Readings) {
			r.Install, r.Status, r.InstallErr, r.InstallOwner = nil, nil, errors.New("install.json: schema 2"), intp(fixtureUID)
		}, want{available: true, unfinished: true, reason: i18n.T("go.linuxvm.installUnread", "error", "install.json: schema 2")}},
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
			// None of these facts touches the fence: it stays held, and the
			// reason is Network's own.
			if st.Fence != securevm.FenceHeld {
				t.Fatalf("fence %q (reason %q), want held", st.Fence, st.Reason)
			}
			if st.Reason != c.why {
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

// Network's three facts each show on their own line, each set whatever the
// others say, so a network reason still shows when Reason holds the fence's.
func TestNetworkShowsEachFactOnItsOwnLine(t *testing.T) {
	facts := func(st securevm.Status) string {
		var out []string
		for _, c := range st.NetChecks {
			out = append(out, c.ID+"="+string(c.State))
		}
		return strings.Join(out, " ")
	}
	cases := []struct {
		name string
		set  func(r *Readings)
		want string
	}{
		{"all good", func(r *Readings) {}, "worker=yes docker=yes internet=yes"},
		// The fence is unproven (no proof yet), so Reason is the fence's.
		{"no proof, worker silent, internet fresh", func(r *Readings) {
			r.Status.Proof, r.Worker, r.WorkerErr = nil, nil, errors.New("dial")
		}, "worker=no docker=unknown internet=yes"},
		{"no call made", func(r *Readings) { r.Worker, r.WorkerErr = nil, nil }, "worker=unknown docker=unknown internet=yes"},
		{"worker answers, no Docker, old internet check", func(r *Readings) {
			r.Worker.DockerAvailable, r.Status.GuestInternetUp = false, floatp(r.Uptime-200)
		}, "worker=yes docker=no internet=no"},
		{"an old reply", func(r *Readings) { r.WorkerAge = WorkerFresh + time.Second }, "worker=no docker=unknown internet=yes"},
		// The guard cut the guest off: read() makes no worker call, and the
		// guest's last internet check, 10 s old, is no news about now.
		{"a leak of the gen in force, tap down", func(r *Readings) {
			r.Status.Proof.OK, r.Status.Proof.Leak, r.Status.Tap = false, true, TapDown
			r.Worker, r.WorkerErr, r.Status.GuestInternetUp = nil, nil, floatp(r.Uptime-10)
		}, "worker=unknown docker=unknown internet=unknown"},
		{"a guard cut", func(r *Readings) {
			r.Status.Tap, r.Status.Guard.State, r.Status.Guard.Reason = TapDown, GuardFailed, "the path check failed"
			r.Worker, r.WorkerErr, r.Status.GuestInternetUp = nil, nil, floatp(r.Uptime-10)
		}, "worker=unknown docker=unknown internet=unknown"},
		{"the tap unreadable", func(r *Readings) {
			r.Status.Tap, r.Worker, r.WorkerErr, r.Status.GuestInternetUp = TapUnreadable, nil, nil, floatp(r.Uptime-10)
		}, "worker=unknown docker=unknown internet=unknown"},
		{"the guest stopped", func(r *Readings) {
			r.Status.Guest, r.Worker, r.WorkerErr, r.Status.GuestInternetUp = GuestStopped, nil, nil, floatp(r.Uptime-10)
		}, "worker=unknown docker=unknown internet=unknown"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := clone(heldReadingsFixture(t))
			c.set(&r)
			st := Map(r)
			if got := facts(st); got != c.want {
				t.Fatalf("facts %q, want %q", got, c.want)
			}
			if strings.HasSuffix(c.want, "internet=unknown") && st.Network == securevm.NetConnected {
				t.Fatalf("network %q with the guest cut off", st.Network)
			}
		})
	}
	r := clone(heldReadingsFixture(t))
	r.Status.Proof, r.Worker, r.WorkerErr = nil, nil, errBadKey
	st := Map(r)
	if st.Reason != i18n.T("go.linuxvm.checking") || len(st.NetChecks) != 3 || st.NetChecks[0].Detail != i18n.T("go.linuxvm.badKey") {
		t.Fatalf("reason %q checks %+v", st.Reason, st.NetChecks)
	}
	// A stopped VM is off: no facts to show.
	r = clone(heldReadingsFixture(t))
	r.Status.Stopped, r.Status.Tap = true, TapDown
	if st := Map(r); st.NetChecks != nil {
		t.Fatalf("a stopped VM shows facts %+v", st.NetChecks)
	}
}

func TestALeakReadsReproveWithTheFailLines(t *testing.T) {
	r := clone(heldReadingsFixture(t))
	r.Status.Proof.OK, r.Status.Proof.Leak = false, true
	r.Status.Proof.Lines = append(r.Status.Proof.Lines, "FAIL  lan-device 192.0.2.20:22 answered the guest (reached)")
	// The proof's hold lowered the tap: the guest stays cut off until Start.
	r.Status.Tap = TapDown
	st := Map(r)
	if st.Fence != securevm.FenceReprove || st.Reason != i18n.T("go.linuxvm.leak", "lines", "lan-device 192.0.2.20:22 answered the guest (reached)") {
		t.Fatalf("fence %q reason %q", st.Fence, st.Reason)
	}
	// The hold could not lower the tap, or the tap cannot be read: Desktop
	// cannot say the guest is cut off, so it says how to cut it.
	for _, tap := range []string{TapUp, TapUnreadable} {
		r.Status.Tap = tap
		st := Map(r)
		want := i18n.T("go.linuxvm.leakUncut", "lines", "lan-device 192.0.2.20:22 answered the guest (reached)", "command", "sudo cashpilot-vm stop")
		if st.Fence != securevm.FenceUnknown || st.Reason != want {
			t.Fatalf("a leak with the tap %s reads %q (reason %q), want unknown with %q", tap, st.Fence, st.Reason, want)
		}
	}
	// The proof card cannot see the tap, so it does not say cut off either.
	if p := MapProof(r.Status.Proof); p.Why != i18n.T("go.linuxvm.proofLeak", "lines", "lan-device 192.0.2.20:22 answered the guest (reached)") {
		t.Fatalf("the proof card says %q", p.Why)
	}
	// Start moves gen past the leak proof: with the tap up again the old
	// leak no longer matches, and the page reads unproven.
	r.Status.Tap = TapUp
	r.Status.Gen++
	if st := Map(r); st.Fence != securevm.FenceUnproven {
		t.Fatalf("after Start the old leak reads %q, want unproven", st.Fence)
	}
	if st := Map(r); st.Hint != i18n.T("go.linuxvm.lastLeak") {
		t.Fatalf("after Start the old leak gives the hint %q", st.Hint)
	}
	// If Start's pass could not raise the tap, gen has still moved, so the
	// leak row does not match: cut, with the guard's words and the hint.
	r.Status.Tap, r.Status.Guard.State, r.Status.Guard.Reason = TapDown, GuardFailed, "the path check failed"
	st = Map(r)
	if st.Fence != securevm.FenceCut || st.GuardWords != "the path check failed" || st.Hint != i18n.T("go.linuxvm.lastLeak") {
		t.Fatalf("an older leak with the tap down reads %q (words %q, hint %q), want cut with the hint", st.Fence, st.GuardWords, st.Hint)
	}
	// The tap cannot be read: unknown, with the hint.
	r.Status.Tap = TapUnreadable
	if st := Map(r); st.Fence != securevm.FenceUnknown || st.Hint != i18n.T("go.linuxvm.lastLeak") {
		t.Fatalf("an older leak with the tap unreadable reads %q (hint %q)", st.Fence, st.Hint)
	}
	// A leak of the gen in force has no hint: its own reason says it all.
	r = clone(heldReadingsFixture(t))
	r.Status.Proof.Leak = true
	if st := Map(r); st.Hint != "" {
		t.Fatalf("a current leak gives the hint %q", st.Hint)
	}
}

// The checked line is Desktop's own, apart from the cuts. Each cut keeps the
// guard's words, newest first, and with no cut the list is empty.
func TestCutsAreTheGuardsWordsNewestFirst(t *testing.T) {
	r := clone(heldReadingsFixture(t))
	r.Status.Cuts = []Cut{{At: 100, Reason: "first"}, {At: 200, Reason: "second"}}
	st := Map(r)
	if st.Checked != i18n.T("go.linuxvm.checkedAgo", "seconds", "30") {
		t.Fatalf("checked %q", st.Checked)
	}
	want := []securevm.Cut{{At: time.Unix(200, 0), Reason: "second"}, {At: time.Unix(100, 0), Reason: "first"}}
	if len(st.Cuts) != 2 || st.Cuts[0] != want[0] || st.Cuts[1] != want[1] {
		t.Fatalf("cuts %+v, want %+v", st.Cuts, want)
	}
	if st.Changes != nil {
		t.Fatalf("Linux fills Changes: %q", st.Changes)
	}
	if !st.ProvedAt.Equal(time.Unix(r.Status.Proof.CheckedAt, 0)) {
		t.Fatalf("ProvedAt %v", st.ProvedAt)
	}
	r.Status.Cuts = nil
	if st := Map(r); len(st.Cuts) != 0 || st.Checked == "" {
		t.Fatalf("with no cut: cuts %+v checked %q", st.Cuts, st.Checked)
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
	// The user ran the sudo remove line and the VM is gone: the line is not
	// shown as if it were the install command.
	for _, verb := range []string{VerbRemove, VerbStop, VerbStart} {
		r.AdminCommand = SudoCommand(verb)
		if st := Map(r); st.AdminCommand != "" {
			t.Fatalf("nothing installed still shows %q", st.AdminCommand)
		}
	}
}

// When Desktop cannot read its own view of the network, the page says so,
// not that the network changed: that would never clear.
func TestAnUnreadOwnViewSaysWhy(t *testing.T) {
	r := clone(heldReadingsFixture(t))
	r.Host, r.HostErr = nil, errors.New("ip (iproute2) is not installed")
	st := Map(r)
	if st.Fence != securevm.FenceUnknown || st.Network != securevm.NetUnknown ||
		st.Reason != i18n.T("go.linuxvm.hostUnread", "error", "ip (iproute2) is not installed") {
		t.Fatalf("fence %q network %q reason %q", st.Fence, st.Network, st.Reason)
	}
}
