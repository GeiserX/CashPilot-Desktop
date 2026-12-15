package linuxvm

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// Freshness, all on the boot clock (/proc/uptime), never the wall clock.
const (
	// StatusFresh is how old the guard's last result may be: the timer runs
	// every 60 s with AccuracySec=5, plus the pass itself (design "Why 150 s").
	StatusFresh = 150 * time.Second
	// WorkerFresh is how old Desktop's own worker reply may be.
	WorkerFresh = 10 * time.Second
	// GuestInternetFresh is how old the guest's last internet check may be.
	GuestInternetFresh = 150 * time.Second
)

// linuxCost is the script's fixed size. The download is not in the script
// and is not measured yet, so it reads 0, which the page shows as unknown.
var linuxCost = securevm.Cost{MemoryGB: GuestRAMMB / 1024.0, Cores: GuestCPUs, DiskGB: GuestDiskGB}

// Readings is every fact Status maps, read with no writes. Map is pure over
// it, so every row of the design's table is a test case.
type Readings struct {
	Arch       string // runtime.GOARCH
	KVM        bool   // /dev/kvm is a character device
	Systemd    bool   // /run/systemd/system is a folder
	ServerUnit bool   // /etc/systemd/system/cashpilot-vm.service exists
	DesktopDir bool   // /var/lib/cashpilot-vm-desktop exists

	// Install is install.json; nil with InstallErr nil is no file.
	Install    *Install
	InstallErr error
	// InstallOwner is owner_uid read leniently from an install.json that
	// Install could not parse; nil when it cannot be read or is null.
	InstallOwner *int
	// Status is status.json; nil with StatusErr nil is no file.
	Status    *GuardStatus
	StatusErr error

	UID      int
	BootID   string // this boot's, "" when unread
	Uptime   float64
	UptimeOK bool

	// LockHeld is whether an install or a remove holds the install lock.
	LockHeld bool
	LockErr  error

	// Host is Desktop's own view of the network; nil with HostErr when unread.
	Host    *HostView
	HostErr error

	// Worker is Desktop's own last reply from GET /api/status, WorkerAge
	// its age. nil with WorkerErr nil is no call made.
	Worker    *WorkerStatus
	WorkerErr error
	WorkerAge time.Duration
	// Listing is GET /api/containers: whether it was read, and how many
	// containers it shows.
	ListingOK  bool
	ListingErr error
	Managed    int
	// Listing is that listing; nil when it was not read.
	Listing []Container

	// Placements are Desktop's records for this install, and Records how
	// many of them are deploying, placed or removing. RecordsErr is set when they
	// could not be read: then an earner may be expected.
	Placements []store.SecureVMPlacement
	Records    int
	RecordsErr error
	// Apps are the allowlisted earners the page lists.
	Apps []AppSpec

	// The engine's own state. Placing is the slug a Place into the VM works
	// on while Busy is "place".
	Busy, Placing, Step, LastErr string
	Fraction                     float64
	AdminCommand                 string
	// Removal is the result of the sudo line Undo showed for remove, read
	// once the user ran it; nil until then.
	Removal *securevm.RemoveResult
	// RemoveHostCopies is set when Install found host copies Desktop made.
	// HostNote is Install's line about the sockets it skipped.
	RemoveHostCopies bool
	HostNote         string
	// SweepChanges is what the sweep of host copies did for this install.
	SweepChanges []string
}

// Map is the design's table (secure-linux-vm.md "Status on the page"): the
// first row that matches wins. It never reads held unless every fact that
// held needs is fresh and from this boot and this install.
func Map(r Readings) securevm.Status {
	st := mapStatus(r)
	st.Apps = appRows(r)
	return st
}

func mapStatus(r Readings) securevm.Status {
	st := securevm.Status{
		Platform: "linux", Available: true, NoScreen: true,
		Network: securevm.NetAbsent, Fence: securevm.FenceUnproven,
		Cost: linuxCost, Busy: r.Busy, Step: r.Step, Fraction: r.Fraction, LastError: r.LastErr,
		AdminCommand: r.AdminCommand, Removal: r.Removal, Changes: r.SweepChanges,
	}
	if r.Busy == "" {
		st.Fraction = -1
	}
	// Not this computer.
	switch {
	case r.Arch != "amd64":
		st.Available, st.Unavailable = false, i18n.T("go.linuxvm.needX86")
	case !r.KVM:
		st.Available, st.Unavailable = false, i18n.T("go.linuxvm.needKVM")
	case !r.Systemd:
		st.Available, st.Unavailable = false, i18n.T("go.linuxvm.needSystemd")
	case r.ServerUnit && !r.DesktopDir:
		st.Available, st.Unavailable = false, i18n.T("go.linuxvm.serverInstall")
	case r.Install != nil && (r.Install.OwnerUID == nil || *r.Install.OwnerUID != r.UID):
		// A null owner is no owner Desktop can match: fail closed.
		st.Available, st.Unavailable = false, i18n.T("go.linuxvm.otherUser")
	case r.Install == nil && r.InstallErr != nil && r.InstallOwner != nil && *r.InstallOwner != r.UID:
		// A newer script's file that this Desktop cannot parse still names
		// its owner. It is another user's, so no Undo.
		st.Available, st.Unavailable = false, i18n.T("go.linuxvm.otherUser")
	case r.Install == nil && r.InstallErr != nil && r.InstallOwner == nil:
		// No owner can be read: the VM may be another user's. Undo is not
		// offered; the user who owns it can run the sudo line.
		st.Available, st.Unavailable = false, i18n.T("go.linuxvm.installOwnerUnread", "error", r.InstallErr.Error(), "command", SudoCommand(VerbRemove))
	}
	if !st.Available {
		return st
	}
	in := r.Install
	switch {
	case r.InstallErr != nil:
		// A file of this user that cannot be parsed may come from an install
		// that went far: remove reads it as such and runs in full.
		st.Unfinished, st.Network, st.Fence = true, securevm.NetUnknown, securevm.FenceUnknown
		st.Reason = i18n.T("go.linuxvm.installUnread", "error", r.InstallErr.Error())
		st.AdminCommand = adminOnly(r.AdminCommand)
		return st
	case in == nil && !r.DesktopDir:
		// Nothing installed. The install command, once Install has shown
		// it, stays until the next action. A sudo line for the wrapper has
		// nothing left to act on, so it goes.
		if adminOnly(r.AdminCommand) != "" {
			st.AdminCommand = ""
		}
		st.RemoveHostCopies, st.Hint = r.RemoveHostCopies, r.HostNote
		return st
	case in == nil || in.Phase == PhaseRemoved:
		st.Leftovers = true
		st.AdminCommand = adminOnly(r.AdminCommand)
		return st
	}
	st.AdminCommand = adminOnly(r.AdminCommand)
	if in.Phase == PhaseInstalling || in.Phase == PhaseRemoving {
		switch {
		case r.LockErr != nil:
			st.Unfinished = true
			st.Reason = i18n.T("go.linuxvm.lockUnread", "error", r.LockErr.Error())
		case r.LockHeld && in.Phase == PhaseInstalling:
			if st.Busy == "" {
				st.Busy, st.Step, st.Fraction = "install", stepLabel(in.Step), -1
			}
		case r.LockHeld:
			if st.Busy == "" {
				st.Busy, st.Step, st.Fraction = "undo", "", -1
			}
		default:
			st.Unfinished = true
			st.Reason = i18n.T("go.linuxvm.unfinished")
		}
		return st
	}
	st.Installed = true
	st.Network, st.Fence = securevm.NetUnknown, securevm.FenceUnknown
	if in.ScriptSHA != ScriptSHA256 {
		st.UpdateNeeded, st.Reason = true, i18n.T("go.linuxvm.updateNeeded")
		return st
	}

	s := r.Status
	age, why := Freshness(r)
	if why != "" {
		st.Reason = why
		return st
	}

	// Fresh, from this boot and this install.
	st.Checked = i18n.T("go.linuxvm.checkedAgo", "seconds", fmt.Sprintf("%.0f", age.Seconds()))
	st.Cuts = cuts(s)
	st.Proving = s.ProofRunning
	if s.Proof != nil {
		st.ProvedAt = time.Unix(s.Proof.CheckedAt, 0)
		st.Proof = MapProof(s.Proof)
	}
	if s.Stopped {
		// Stop lowers the tap before anything else, and the guard keeps it
		// down. Cut is said only of a tap that reads down.
		st.Network, st.Fence, st.Reason = securevm.NetOff, securevm.FenceCut, i18n.T("go.linuxvm.stopped")
		if s.Tap != TapDown {
			st.Fence, st.Reason = securevm.FenceUnknown, i18n.T("go.linuxvm.cannotCut", "command", "sudo cashpilot-vm stop")
		}
		return st
	}
	pathOK := r.Host != nil && r.HostErr == nil && PathMatches(s.Path, *r.Host)
	base := s.Guard.State == GuardOK && s.HostRules == RulesOK && s.Tap == TapUp && pathOK
	// An earner is expected when the listing shows one or Desktop holds a
	// deploying, placed or removing record (or cannot read its records): then only a
	// proof that saw earners counts.
	noEarner := r.Managed == 0 && r.Records == 0 && r.RecordsErr == nil
	earnersSeen := noEarner || (s.Proof != nil && s.Proof.Earners != nil && *s.Proof.Earners > 0)
	// st.Proof.Green is ok and no leak, and every line parses: a proof
	// Desktop cannot read is not held.
	proven := s.Proof != nil && st.Proof != nil && st.Proof.Green && s.Proof.Gen == s.Gen && r.ListingOK && earnersSeen
	switch {
	case s.Proof != nil && s.Proof.Leak && s.Proof.Gen == s.Gen:
		// The proof's hold lowers the tap but ignores a failure to
		// (leak_hold, :776-786). Cut is said only of a tap that reads down,
		// as for a stopped VM.
		lines := strings.Join(failLines(s.Proof.Lines), "; ")
		st.Fence, st.Reason = securevm.FenceReprove, i18n.T("go.linuxvm.leak", "lines", lines)
		if s.Tap != TapDown {
			st.Fence = securevm.FenceUnknown
			st.Reason = i18n.T("go.linuxvm.leakUncut", "lines", lines, "command", "sudo cashpilot-vm stop")
		}
	case base && proven:
		st.Fence = securevm.FenceHeld
	case base:
		st.Fence = securevm.FenceUnproven
		st.Reason = i18n.T("go.linuxvm.checking")
		switch {
		case s.Guest == GuestUnknown:
			// The worker is not asked while the guest cannot be confirmed,
			// so the listing is never read: say why.
			st.Reason = i18n.T("go.linuxvm.guestUnknown")
		case !r.ListingOK:
			st.Reason = i18n.T("go.linuxvm.listingUnread")
		}
	case s.Tap == TapDown:
		st.Fence = securevm.FenceCut
		st.Reason, st.GuardWords = i18n.T("go.linuxvm.cut"), cutReason(s)
	case s.Tap == TapUnreadable || (s.Guard.State == GuardFailed && s.Tap == TapUp):
		st.Fence = securevm.FenceUnknown
		st.Reason = i18n.T("go.linuxvm.cannotCut", "command", "sudo cashpilot-vm stop")
	case !pathOK && r.HostErr != nil:
		st.Fence = securevm.FenceUnknown
		st.Reason = i18n.T("go.linuxvm.hostUnread", "error", r.HostErr.Error())
	case !pathOK:
		st.Fence = securevm.FenceUnknown
		st.Reason = i18n.T("go.linuxvm.networkChanged")
	default:
		// Guard ok and the tap up, but the host rules failed: not held, and
		// the guard's words say why.
		st.Fence = securevm.FenceUnknown
		st.Reason, st.GuardWords = i18n.T("go.linuxvm.hostRules"), s.Guard.Reason
	}
	if s.Proof != nil && s.Proof.Leak && s.Proof.Gen != s.Gen {
		// gen moved after a leak: Start lifted the hold, or a network change
		// moved gen and kept it. status.json cannot tell which, so the other
		// rows decide, and the page says what Start does.
		st.Hint = i18n.T("go.linuxvm.lastLeak")
	}

	// Network: three facts, each on its own line, and the fence's own state.
	worker, docker, internet := netFacts(r, s)
	st.NetChecks = []securevm.NetCheck{worker, docker, internet}
	var netWhy string
	switch {
	case s.Tap == TapUnreadable || !pathOK:
		st.Network = securevm.NetUnknown
	case s.Tap != TapUp || s.HostRules != RulesOK:
		st.Network = securevm.NetDisconnected
	case s.Guest == GuestUnknown:
		st.Network = securevm.NetUnknown
		netWhy = i18n.T("go.linuxvm.guestUnknown")
	case s.Guest != GuestRunning:
		st.Network = securevm.NetDisconnected
		netWhy = i18n.T("go.linuxvm.guestStopped")
	case worker.State != securevm.Yes:
		st.Network, netWhy = securevm.NetDisconnected, i18n.T("go.linuxvm.workerSilent")
		if worker.Detail != "" {
			netWhy = worker.Detail
		}
	case docker.State != securevm.Yes:
		st.Network, netWhy = securevm.NetDisconnected, i18n.T("go.linuxvm.noDocker")
	case internet.State != securevm.Yes:
		st.Network, netWhy = securevm.NetDisconnected, i18n.T("go.linuxvm.noInternet")
	default:
		st.Network = securevm.NetConnected
	}
	if st.Reason == "" {
		st.Reason = netWhy
	}
	return st
}

// netFacts are Network's three facts: the worker answered Desktop within
// WorkerFresh, its reply said Docker is ready, and the guest's internet
// check is within GuestInternetFresh on the boot clock. Each is set on its
// own, whatever the others say. With no call made, the worker and Docker
// are unknown, never no; with the tap not up or the guest not running, so is
// the internet check.
func netFacts(r Readings, s *GuardStatus) (worker, docker, internet securevm.NetCheck) {
	worker = securevm.NetCheck{ID: "worker", State: securevm.Yes}
	docker = securevm.NetCheck{ID: "docker", State: securevm.Unknown}
	internet = securevm.NetCheck{ID: "internet", State: securevm.Yes}
	switch {
	case r.Worker == nil && r.WorkerErr == nil:
		worker.State = securevm.Unknown
	case r.Worker == nil || r.WorkerErr != nil || r.WorkerAge < 0 || r.WorkerAge > WorkerFresh:
		worker.State = securevm.No
		if errors.Is(r.WorkerErr, errBadKey) {
			worker.Detail = i18n.T("go.linuxvm.badKey")
		}
	}
	if worker.State == securevm.Yes {
		docker.State = securevm.No
		if r.Worker.DockerAvailable {
			docker.State = securevm.Yes
		}
	}
	switch {
	case s.Tap != TapUp || s.Guest != GuestRunning:
		// The guest cannot reach out now, or its state is not confirmed.
		// guest_internet_up keeps its last good reading for up to 150 s
		// after a cut, so it says nothing now.
		internet.State = securevm.Unknown
	case s.GuestInternetUp == nil || upAge(r.Uptime, *s.GuestInternetUp) < 0 || upAge(r.Uptime, *s.GuestInternetUp) > GuestInternetFresh:
		internet.State = securevm.No
	}
	return worker, docker, internet
}

// Freshness is the age of the guard's last result on the boot clock, and
// why the status cannot be trusted ("" when it can): it must be there, from
// this boot and this install, carry a guard result, and be no older than
// StatusFresh nor ahead of Desktop's own uptime.
func Freshness(r Readings) (time.Duration, string) {
	s := r.Status
	switch {
	case r.Install == nil:
		return 0, i18n.T("go.linuxvm.notInstalled")
	case s == nil && (r.StatusErr == nil || errors.Is(r.StatusErr, os.ErrNotExist)):
		return 0, i18n.T("go.linuxvm.noReport")
	case s == nil:
		return 0, i18n.T("go.linuxvm.statusUnread", "error", r.StatusErr.Error())
	case r.BootID == "" || s.BootID != r.BootID:
		return 0, i18n.T("go.linuxvm.otherBoot")
	case s.InstallID != r.Install.InstallID:
		return 0, i18n.T("go.linuxvm.otherInstall")
	case s.CheckedUp == nil || s.Guard.State == GuardUnknown:
		return 0, i18n.T("go.linuxvm.guardSilent")
	case !r.UptimeOK:
		return 0, i18n.T("go.linuxvm.uptimeUnread")
	}
	age := upAge(r.Uptime, *s.CheckedUp)
	switch {
	case age < 0:
		return age, i18n.T("go.linuxvm.clockAhead")
	case age > StatusFresh:
		return age, i18n.T("go.linuxvm.stale", "age", age.Round(time.Second).String())
	}
	return age, ""
}

// adminOnly keeps a sudo fallback line, which applies in any state, and
// drops the install command once an install.json is there.
func adminOnly(cmd string) string {
	if strings.HasPrefix(cmd, "sudo "+Wrapper+" ") {
		return cmd
	}
	return ""
}

func upAge(now, then float64) time.Duration {
	return time.Duration((now - then) * float64(time.Second))
}

// cutReason is the guard's words for a cut: its own reason, or, when a cut
// lowered the tap without the lock and the guard still reads ok, the last
// cut's.
func cutReason(s *GuardStatus) string {
	if s.Guard.State != GuardOK || s.LastCut == nil {
		return s.Guard.Reason
	}
	return s.LastCut.Reason
}

// cuts are the guard's last cuts, newest first. Each reason stays the
// guard's own words; the page adds the time in the user's language.
func cuts(s *GuardStatus) []securevm.Cut {
	out := []securevm.Cut{}
	for i := len(s.Cuts) - 1; i >= 0; i-- {
		out = append(out, securevm.Cut{At: time.Unix(s.Cuts[i].At, 0), Reason: s.Cuts[i].Reason})
	}
	return out
}

func failLines(lines []string) []string {
	var out []string
	for _, l := range lines {
		if strings.HasPrefix(l, "FAIL  ") {
			out = append(out, strings.TrimSpace(l[6:]))
		}
	}
	return out
}

// MapProof is the last proof as the page shows it: the red step first, which
// runs in CI on every change to the fence and never on this computer, then
// one step per line. The lines come from inside the guest, so the verdict
// says the guest reports them.
func MapProof(p *ProofJSON) *securevm.Proof {
	out := &securevm.Proof{At: time.Unix(p.CheckedAt, 0), Green: p.OK && !p.Leak}
	out.Steps = []securevm.ProofStep{{ID: StepRed, Kind: securevm.KindRed, Outcome: securevm.NotApplicable, Detail: i18n.T("go.linuxvm.redInCI")}}
	steps, info, err := ParseProofLines(p.Lines)
	if err != nil {
		out.Green = false
		steps = []securevm.ProofStep{{ID: StepProof, Kind: securevm.KindCheck, Outcome: securevm.Broken, Detail: err.Error()}}
	}
	if len(info) > 0 {
		i := slices.IndexFunc(steps, func(s securevm.ProofStep) bool { return s.ID == StepGuestLANFence })
		if i < 0 {
			i = len(steps) - 1
		}
		if i >= 0 {
			steps[i].Detail += " (" + strings.Join(info, "; ") + ")"
		}
	}
	out.Steps = append(out.Steps, steps...)
	switch {
	case p.Leak:
		// The proof alone cannot see the tap, so it says what answered and
		// not that the guest is cut off; the fence row says that.
		out.Why = i18n.T("go.linuxvm.proofLeak", "lines", strings.Join(failLines(p.Lines), "; "))
	case out.Green:
		out.Why = i18n.T("go.linuxvm.guestReports")
	default:
		out.Why = i18n.T("go.linuxvm.proofRed", "lines", strings.Join(failLines(p.Lines), "; "))
	}
	return out
}

// stepLabel is an install step in words. Each key is a literal, so the i18n
// check sees it used.
func stepLabel(step string) string {
	switch step {
	case "preflight":
		return i18n.T("go.linuxvm.step.preflight")
	case "key":
		return i18n.T("go.linuxvm.step.key")
	case "packages":
		return i18n.T("go.linuxvm.step.packages")
	case "kvm":
		return i18n.T("go.linuxvm.step.kvm")
	case "image":
		return i18n.T("go.linuxvm.step.image")
	case "path-check":
		return i18n.T("go.linuxvm.step.pathCheck")
	case "first-boot":
		return i18n.T("go.linuxvm.step.firstBoot")
	case "worker":
		return i18n.T("go.linuxvm.step.worker")
	case "guard":
		return i18n.T("go.linuxvm.step.guard")
	case "proof":
		return i18n.T("go.linuxvm.step.proof")
	case "ready":
		return i18n.T("go.linuxvm.step.ready")
	}
	return step
}
