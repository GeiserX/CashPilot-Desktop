package linuxvm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
)

// maxFileBytes caps every root file Desktop reads. status.json holds at most
// five cuts and one proof, so this is far above any real file.
const maxFileBytes = 256 << 10

// Install is install.json, as write_install_json writes it (scripts/cashpilot-vm
// :2451-2487). Root writes it 0644; Desktop only reads it.
type Install struct {
	Schema     int    `json:"schema"`
	InstallID  string `json:"install_id"`
	OwnerUID   *int   `json:"owner_uid"`
	Phase      string `json:"phase"`
	Step       string `json:"step"`
	InstallPID *int   `json:"install_pid"`
	BootID     string `json:"boot_id"`
	ScriptSHA  string `json:"script_sha"`
	WorkerURL  string `json:"worker_url"`
	NetBase    string `json:"net_base"`
	RAMMB      *int   `json:"ram_mb"`
	CPUs       *int   `json:"cpus"`
	DiskGB     *int   `json:"disk_gb"`
	Ledger     Ledger `json:"ledger"`
}

// Ledger is what the install changed on this computer, written before each
// change. Undo's kept list comes from it.
type Ledger struct {
	PkgManager             string   `json:"pkg_manager"`
	Pkgs                   []string `json:"pkgs"`
	KernelModulesExtra     string   `json:"kernel_modules_extra"`
	IPForwardWas           *int     `json:"ip_forward_was"`
	ForwardPolicySet       bool     `json:"forward_policy_set"`
	FirewalldTrustedBefore bool     `json:"firewalld_trusted_before"`
	UserCreated            bool     `json:"user_created"`
	HostFirewallStarted    *bool    `json:"host_firewall_started"`
}

// Phases of install.json.
const (
	PhaseInstalling = "installing"
	PhaseReady      = "ready"
	PhaseRemoving   = "removing"
	PhaseRemoved    = "removed"
)

// InstallSteps are the steps install_step writes, in order
// (scripts/cashpilot-vm :2586-3474).
var InstallSteps = []string{"preflight", "key", "packages", "kvm", "image", "path-check", "first-boot", "worker", "guard", "proof", "ready"}

// GuardStatus is status.json, as status_json writes it (:1270-1310).
type GuardStatus struct {
	Schema    int      `json:"schema"`
	InstallID string   `json:"install_id"`
	BootID    string   `json:"boot_id"`
	CheckedAt int64    `json:"checked_at"`
	CheckedUp *float64 `json:"checked_up"`
	Gen       int64    `json:"gen"`
	Guard     struct {
		State  string `json:"state"`
		Reason string `json:"reason"`
	} `json:"guard"`
	Tap             string     `json:"tap"`
	Guest           string     `json:"guest"`
	Stopped         bool       `json:"stopped"`
	HostRules       string     `json:"host_rules"`
	InternetOKUp    *float64   `json:"internet_ok_up"`
	GuestInternetUp *float64   `json:"guest_internet_up"`
	Path            GuestPath  `json:"path"`
	Cuts            []Cut      `json:"cuts"`
	LastCut         *Cut       `json:"last_cut"`
	ProofRunning    bool       `json:"proof_running"`
	Proof           *ProofJSON `json:"proof"`
}

// GuestPath is the guest's path as root read it at the write, and the host's
// own main default route and IPv4 addresses, which Desktop compares with its
// own view.
type GuestPath struct {
	Uplink      string   `json:"uplink"`
	Gateway     string   `json:"gateway"`
	MainDefault *Route   `json:"main_default"`
	Addrs       []string `json:"addrs"`
}

// Route is a default route: its device and its gateway ("" with no via).
type Route struct {
	Dev     string `json:"dev"`
	Gateway string `json:"gateway"`
}

// Cut is one cut of the guest, in wall-clock seconds, with the guard's words.
type Cut struct {
	At     int64  `json:"at"`
	Reason string `json:"reason"`
}

// ProofJSON is the last proof (proof_desktop, :2059-2061).
type ProofJSON struct {
	CheckedAt int64    `json:"checked_at"`
	Gen       int64    `json:"gen"`
	OK        bool     `json:"ok"`
	Leak      bool     `json:"leak"`
	Earners   *int     `json:"earners"`
	Lines     []string `json:"lines"`
}

// Values status.json may carry.
const (
	GuardOK      = "ok"
	GuardFailed  = "failed"
	GuardUnknown = "unknown"

	TapUp         = "up"
	TapDown       = "down"
	TapUnreadable = "unreadable"

	GuestRunning = "running"
	GuestStopped = "stopped"
	GuestUnknown = "unknown"

	RulesOK     = "ok"
	RulesFailed = "failed"
)

// RemoveJSON is remove.json, and remove --json's stdout
// (desktop_remove_result, :4121-4135).
type RemoveJSON struct {
	Removed []string   `json:"removed"`
	Kept    []KeptItem `json:"kept"`
	Left    []string   `json:"left"`
}

// KeptItem is one change Undo leaves on purpose, with the command that undoes
// it by hand.
type KeptItem struct {
	What string `json:"what"`
	Undo string `json:"undo"`
}

var (
	installIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
	sha256Re    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ParseInstall decodes install.json strictly: schema 1 first, then no unknown
// field, nothing after the document, and only known phases and steps.
func ParseInstall(b []byte) (Install, error) {
	var in Install
	if err := decodeSchema1(b, "install.json", &in); err != nil {
		return Install{}, err
	}
	if !installIDRe.MatchString(in.InstallID) {
		return Install{}, fmt.Errorf("install.json: install_id %q is not 32 hex digits", in.InstallID)
	}
	if !slices.Contains([]string{PhaseInstalling, PhaseReady, PhaseRemoving, PhaseRemoved}, in.Phase) {
		return Install{}, fmt.Errorf("install.json: unknown phase %q", in.Phase)
	}
	if in.Step != "" && !slices.Contains(InstallSteps, in.Step) {
		return Install{}, fmt.Errorf("install.json: unknown step %q", in.Step)
	}
	if in.ScriptSHA != "" && !sha256Re.MatchString(in.ScriptSHA) {
		return Install{}, fmt.Errorf("install.json: script_sha %q is not a SHA-256", in.ScriptSHA)
	}
	if in.Ledger.Pkgs == nil {
		return Install{}, errors.New("install.json: the ledger has no pkgs list")
	}
	return in, nil
}

// ProbeOwner reads only owner_uid from an install.json that ParseInstall
// refused, for example one a newer script wrote with a field more. Any
// schema and any other field pass. It returns nil when the owner cannot be
// read as a whole number, or is null: an owner Desktop cannot match.
func ProbeOwner(b []byte) *int {
	var probe struct {
		OwnerUID *int `json:"owner_uid"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return nil
	}
	return probe.OwnerUID
}

// ParseStatus decodes status.json strictly: schema 1 first, then no unknown
// field, nothing after the document, and only the values the script writes.
func ParseStatus(b []byte) (GuardStatus, error) {
	var s GuardStatus
	if err := decodeSchema1(b, "status.json", &s); err != nil {
		return GuardStatus{}, err
	}
	checks := []struct {
		name, v string
		ok      []string
	}{
		{"guard.state", s.Guard.State, []string{GuardOK, GuardFailed, GuardUnknown}},
		{"tap", s.Tap, []string{TapUp, TapDown, TapUnreadable}},
		{"guest", s.Guest, []string{GuestRunning, GuestStopped, GuestUnknown}},
		{"host_rules", s.HostRules, []string{RulesOK, RulesFailed}},
	}
	for _, c := range checks {
		if !slices.Contains(c.ok, c.v) {
			return GuardStatus{}, fmt.Errorf("status.json: unknown %s %q", c.name, c.v)
		}
	}
	if s.Cuts == nil || s.Path.Addrs == nil {
		return GuardStatus{}, errors.New("status.json: cuts or path.addrs is missing")
	}
	if s.Proof != nil && s.Proof.Lines == nil {
		return GuardStatus{}, errors.New("status.json: the proof has no lines")
	}
	return s, nil
}

// ParseRemove decodes remove.json, or remove --json's stdout, strictly: the
// three lists, each present, and nothing else.
func ParseRemove(b []byte) (RemoveJSON, error) {
	if len(b) > maxFileBytes {
		return RemoveJSON{}, fmt.Errorf("remove result is over %d bytes", maxFileBytes)
	}
	var r RemoveJSON
	if err := decodeStrict(b, &r); err != nil {
		return RemoveJSON{}, fmt.Errorf("remove result: %w", err)
	}
	if r.Removed == nil || r.Kept == nil || r.Left == nil {
		return RemoveJSON{}, errors.New("remove result: removed, kept or left is missing")
	}
	for _, k := range r.Kept {
		if k.What == "" {
			return RemoveJSON{}, errors.New("remove result: a kept item says nothing")
		}
	}
	return r, nil
}

// decodeSchema1 checks the size and the schema before it decodes strictly, so
// a file of another schema is refused as that, not as an odd field.
func decodeSchema1(b []byte, name string, v any) error {
	if len(b) > maxFileBytes {
		return fmt.Errorf("%s is over %d bytes", name, maxFileBytes)
	}
	var probe struct {
		Schema *int `json:"schema"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if probe.Schema == nil || *probe.Schema != 1 {
		return fmt.Errorf("%s: unknown schema", name)
	}
	if err := decodeStrict(b, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func decodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data after the document")
	}
	return nil
}

// readRoot reads a regular file of at most maxFileBytes. A symlink, a folder
// or a device is refused: root writes these files whole through a rename.
// A missing file returns an error that satisfies errors.Is(err, os.ErrNotExist).
func readRoot(path string) ([]byte, os.FileInfo, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(b) > maxFileBytes {
		return nil, nil, fmt.Errorf("%s is over %d bytes", path, maxFileBytes)
	}
	return b, fi, nil
}

// The ids of the proof's target lines (all_probe_targets, :3537-3568). Each
// repeats once per address and port, so step ids are not unique.
var targetIDs = []string{"host", "host-veth", "namespace-gateway", "lan-gateway", "lan-device", "tailnet-dns", "metadata", "home-public-ip"}

// Step ids of the proof's check lines. A FAIL that names no step is StepProof.
const (
	StepRed           = "red"
	StepDesktopWorker = "desktop-worker"
	StepInternet      = "internet"
	StepGVisor        = "gvisor"
	StepGuestLANFence = "guest-lan-fence"
	StepProof         = "proof"
)

// leakLine is the script's own match for a leak (selftest_leak_line, :3619).
var leakLine = regexp.MustCompile(`^FAIL .* answered the guest \((reached|refused)\)$`)

var managedWithoutFence = regexp.MustCompile(`^[0-9]+ managed containers run `)

// ParseProofLines turns proof.lines into steps. Each line is a 6-character
// status ("ok    ", "FAIL  ", "skip  ", "note  ", or six spaces) and text
// (:3645-3734). The lines with six spaces ("managed containers: N", "worker
// health: X") are information, not steps, and come back as info. A line with
// any other status is an error: the file is root's, so it is not ours to
// guess at.
func ParseProofLines(lines []string) (steps []securevm.ProofStep, info []string, err error) {
	for _, line := range lines {
		if len(line) < 6 {
			return nil, nil, fmt.Errorf("proof line %q has no status", line)
		}
		head, text := line[:6], line[6:]
		var status string
		switch head {
		case "ok    ":
			status = "ok"
		case "FAIL  ":
			status = "FAIL"
		case "skip  ":
			status = "skip"
		case "note  ":
			status = "note"
		case "      ":
			info = append(info, strings.TrimSpace(text))
			continue
		default:
			return nil, nil, fmt.Errorf("proof line %q has an unknown status", line)
		}
		fields := strings.Fields(text)
		first := ""
		if len(fields) > 0 {
			first = fields[0]
		}
		st := securevm.ProofStep{Kind: securevm.KindCheck, Detail: text}
		switch {
		case slices.Contains(targetIDs, first) && len(fields) > 1 && strings.Contains(fields[1], ":"):
			st.ID, st.Kind = first, securevm.KindGreen
			switch status {
			case "ok":
				st.Outcome = securevm.StayedGreen
			case "skip":
				st.Outcome = securevm.NotProven
			case "note":
				st.Outcome = securevm.NotApplicable
			default:
				st.Outcome = securevm.Broken
				if leakLine.MatchString(line) {
					st.Outcome = securevm.Leak
				}
			}
			steps = append(steps, st)
			continue
		case first == StepDesktopWorker || first == StepInternet:
			st.ID = first
		case strings.HasPrefix(text, "gVisor "):
			st.ID = StepGVisor
		case strings.HasPrefix(text, "the guest's own LAN fence") || managedWithoutFence.MatchString(text):
			st.ID = StepGuestLANFence
		default:
			st.ID = StepProof
		}
		switch status {
		case "ok":
			st.Outcome = securevm.Held
		case "skip":
			st.Outcome = securevm.NotProven
		case "note":
			st.Outcome = securevm.NotApplicable
		default:
			st.Outcome = securevm.Broken
		}
		steps = append(steps, st)
	}
	return steps, info, nil
}
