package linuxvm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
)

// installJSONFixture is install.json as the script's heredoc writes it.
func installJSONFixture(t *testing.T) string {
	t.Helper()
	return `{
  "schema": 1,
  "install_id": "` + fixtureInstallID + `",
  "owner_uid": 1000,
  "phase": "ready",
  "step": "ready",
  "install_pid": 4242,
  "boot_id": "` + fixtureBootID + `",
  "script_sha": "` + ScriptSHA256 + `",
  "worker_url": "http://10.213.0.6:8081",
  "net_base": "10.213.0",
  "ram_mb": 2048,
  "cpus": 2,
  "disk_gb": 20,
  "ledger": {
    "pkg_manager": "apt",
    "pkgs": ["qemu-system-x86", "qemu-utils"],
    "kernel_modules_extra": "",
    "ip_forward_was": 0,
    "forward_policy_set": false,
    "firewalld_trusted_before": false,
    "user_created": true,
    "host_firewall_started": null
  }
}
`
}

func TestInstallJSONIsReadStrictly(t *testing.T) {
	in, err := ParseInstall([]byte(installJSONFixture(t)))
	if err != nil {
		t.Fatalf("the script's own install.json is refused: %v", err)
	}
	if *in.OwnerUID != 1000 || in.Phase != PhaseReady || in.Ledger.HostFirewallStarted != nil || len(in.Ledger.Pkgs) != 2 {
		t.Fatalf("parsed %+v", in)
	}
	bad := map[string]func(string) string{
		"unknown field": func(s string) string { return strings.Replace(s, `"schema": 1,`, `"schema": 1, "extra": 1,`, 1) },
		"unknown ledger field": func(s string) string {
			return strings.Replace(s, `"pkg_manager": "apt",`, `"pkg_manager": "apt", "x": 1,`, 1)
		},
		"schema 2":          func(s string) string { return strings.Replace(s, `"schema": 1`, `"schema": 2`, 1) },
		"no schema":         func(s string) string { return strings.Replace(s, `"schema": 1,`, ``, 1) },
		"trailing document": func(s string) string { return s + "{}" },
		"unknown phase":     func(s string) string { return strings.Replace(s, `"phase": "ready"`, `"phase": "done"`, 1) },
		"unknown step":      func(s string) string { return strings.Replace(s, `"step": "ready"`, `"step": "reboot"`, 1) },
		"short install id": func(s string) string {
			return strings.Replace(s, fixtureInstallID, fixtureInstallID[:30], 1)
		},
		"owner as text":    func(s string) string { return strings.Replace(s, `"owner_uid": 1000`, `"owner_uid": "1000"`, 1) },
		"no pkgs":          func(s string) string { return strings.Replace(s, `"pkgs": ["qemu-system-x86", "qemu-utils"],`, ``, 1) },
		"short script sha": func(s string) string { return strings.Replace(s, ScriptSHA256, ScriptSHA256[:63], 1) },
	}
	for name, edit := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseInstall([]byte(edit(installJSONFixture(t)))); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

// The size cap is exact: trailing whitespace is valid JSON, so a file padded
// to the cap parses and one byte more is refused by the cap alone.
func TestRootJSONCapIsExact(t *testing.T) {
	status, err := json.Marshal(statusFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		doc   string
		parse func([]byte) error
	}{
		{"install.json", installJSONFixture(t), func(b []byte) error { _, err := ParseInstall(b); return err }},
		{"status.json", string(status), func(b []byte) error { _, err := ParseStatus(b); return err }},
	} {
		t.Run(c.name, func(t *testing.T) {
			atCap := c.doc + strings.Repeat(" ", maxFileBytes-len(c.doc))
			if len(atCap) != maxFileBytes {
				t.Fatalf("padded to %d bytes, want %d", len(atCap), maxFileBytes)
			}
			if err := c.parse([]byte(atCap)); err != nil {
				t.Fatalf("a file at the cap is refused: %v", err)
			}
			if err := c.parse([]byte(atCap + " ")); err == nil || !strings.Contains(err.Error(), "over") {
				t.Fatalf("one byte over the cap: %v", err)
			}
		})
	}
}

func TestStatusJSONIsReadStrictly(t *testing.T) {
	good, err := json.Marshal(statusFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseStatus(good); err != nil {
		t.Fatalf("the fixture is refused: %v", err)
	}
	// The script's own text, byte for byte as status_json prints it, with no
	// guard result yet and no proof.
	script := `{"schema": 1, "install_id": "` + fixtureInstallID + `", "boot_id": "` + fixtureBootID + `", "checked_at": 1796000000, "checked_up": null, "gen": 0,
 "guard": {"state": "unknown", "reason": ""}, "tap": "down", "guest": "stopped", "stopped": false, "host_rules": "failed",
 "internet_ok_up": null, "guest_internet_up": null, "path": {"uplink": "", "gateway": "", "main_default": null, "addrs": []},
 "cuts": [], "last_cut": null, "proof_running": false, "proof": null}
`
	s, err := ParseStatus([]byte(script))
	if err != nil {
		t.Fatalf("the script's own status.json is refused: %v", err)
	}
	if s.CheckedUp != nil || s.Guard.State != GuardUnknown || s.Proof != nil {
		t.Fatalf("parsed %+v", s)
	}
	bad := map[string]func(string) string{
		"unknown field": func(s string) string { return strings.Replace(s, `"gen": 0,`, `"gen": 0, "held": true,`, 1) },
		"unknown guard": func(s string) string { return strings.Replace(s, `"state": "unknown"`, `"state": "held"`, 1) },
		"unknown tap":   func(s string) string { return strings.Replace(s, `"tap": "down"`, `"tap": "cut"`, 1) },
		"unknown guest": func(s string) string { return strings.Replace(s, `"guest": "stopped"`, `"guest": "paused"`, 1) },
		"unknown host rules": func(s string) string {
			return strings.Replace(s, `"host_rules": "failed"`, `"host_rules": "partial"`, 1)
		},
		"schema 2": func(s string) string { return strings.Replace(s, `"schema": 1`, `"schema": 2`, 1) },
		"no cuts":  func(s string) string { return strings.Replace(s, `"cuts": [], `, ``, 1) },
		"a cut with more": func(s string) string {
			return strings.Replace(s, `"cuts": []`, `"cuts": [{"at": 1, "reason": "x", "by": "y"}]`, 1)
		},
		"trailing data": func(s string) string { return s + "x" },
	}
	for name, edit := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseStatus([]byte(edit(script))); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestRemoveResultIsReadStrictly(t *testing.T) {
	good := `{"removed": ["the guest", "folder /var/lib/cashpilot-vm-desktop"], "kept": [{"what": "IPv4 forwarding, which the install turned on", "undo": "sudo sysctl -w net.ipv4.ip_forward=0"}], "left": []}`
	r, err := ParseRemove([]byte(good))
	if err != nil || len(r.Removed) != 2 || len(r.Kept) != 1 || r.Left == nil {
		t.Fatalf("ParseRemove = %+v, %v", r, err)
	}
	for name, raw := range map[string]string{
		"no left":       `{"removed": [], "kept": []}`,
		"unknown field": `{"removed": [], "kept": [], "left": [], "when": 1}`,
		"kept as text":  `{"removed": [], "kept": ["x"], "left": []}`,
		"empty kept":    `{"removed": [], "kept": [{"what": "", "undo": ""}], "left": []}`,
		"two documents": `{"removed": [], "kept": [], "left": []}{}`,
		"not json":      `cashpilot-vm: an install is still running`,
	} {
		if _, err := ParseRemove([]byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestReadRootReadsRegularFilesOnly(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "status.json")
	if err := os.WriteFile(f, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readRoot(f); err != nil {
		t.Fatalf("a regular file is refused: %v", err)
	}
	if _, _, err := readRoot(dir); err == nil {
		t.Fatal("a folder is read")
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(f, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if _, _, err := readRoot(link); err == nil {
		t.Fatal("a symlink is followed")
	}
}

func TestProofLinesBecomeSteps(t *testing.T) {
	steps, info, err := ParseProofLines(proofLinesFixture())
	if err != nil {
		t.Fatal(err)
	}
	type s struct{ id, kind, outcome string }
	var got []s
	for _, st := range steps {
		got = append(got, s{st.ID, st.Kind, st.Outcome})
	}
	want := []s{
		{"host", securevm.KindGreen, securevm.StayedGreen},
		{"host", securevm.KindGreen, securevm.StayedGreen},
		{"host-veth", securevm.KindGreen, securevm.StayedGreen},
		{"namespace-gateway", securevm.KindGreen, securevm.StayedGreen},
		{"lan-gateway", securevm.KindGreen, securevm.StayedGreen},
		{"lan-device", securevm.KindGreen, securevm.NotProven},
		{"metadata", securevm.KindGreen, securevm.StayedGreen},
		{StepDesktopWorker, securevm.KindCheck, securevm.Held},
		{StepInternet, securevm.KindCheck, securevm.Held},
		{StepGVisor, securevm.KindCheck, securevm.Held},
		{StepGuestLANFence, securevm.KindCheck, securevm.Held},
	}
	if len(got) != len(want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("step %d = %v, want %v", i, got[i], want[i])
		}
	}
	if len(info) != 2 || info[0] != "managed containers: 1" || info[1] != "worker health: ok" {
		t.Fatalf("info %q", info)
	}

	red := []string{
		"FAIL  lan-device 192.0.2.20:22 answered the guest (reached)",
		"FAIL  home-public-ip 203.0.113.9:443 answered the guest (refused)",
		"FAIL  lan-gateway 192.0.2.1:80 answered the guest (Network_is_unreachable)",
		"FAIL  host 192.0.2.10:47801 no result from the guest",
		"FAIL  desktop-worker http://10.213.0.6:8081/api/status did not answer with a client id",
		"FAIL  internet by name does not work",
		"FAIL  gVisor is not registered in the guest",
		"FAIL  2 managed containers run in the guest without its own LAN fence (table ip cashpilot)",
		"note  the guest's own LAN fence appears with the first earner",
		"FAIL  the proof took 90 s or more, so it proves nothing",
		"FAIL  the managed containers in the guest could not be counted",
	}
	steps, _, err = ParseProofLines(red)
	if err != nil {
		t.Fatal(err)
	}
	wantRed := []s{
		{"lan-device", securevm.KindGreen, securevm.Leak},
		{"home-public-ip", securevm.KindGreen, securevm.Leak},
		{"lan-gateway", securevm.KindGreen, securevm.Broken},
		{"host", securevm.KindGreen, securevm.Broken},
		{StepDesktopWorker, securevm.KindCheck, securevm.Broken},
		{StepInternet, securevm.KindCheck, securevm.Broken},
		{StepGVisor, securevm.KindCheck, securevm.Broken},
		{StepGuestLANFence, securevm.KindCheck, securevm.Broken},
		{StepGuestLANFence, securevm.KindCheck, securevm.NotApplicable},
		{StepProof, securevm.KindCheck, securevm.Broken},
		{StepProof, securevm.KindCheck, securevm.Broken},
	}
	for i := range wantRed {
		if g := (s{steps[i].ID, steps[i].Kind, steps[i].Outcome}); g != wantRed[i] {
			t.Errorf("%q = %v, want %v", red[i], g, wantRed[i])
		}
	}

	for _, line := range []string{"ok", "WARN  something", "ok   host 192.0.2.1:22", "\tmanaged containers: 1"} {
		if _, _, err := ParseProofLines([]string{line}); err == nil {
			t.Errorf("%q has no known status, but was read", line)
		}
	}
}

// ProbeOwner reads owner_uid from any install.json, a newer schema too, and
// gives nil for an owner Desktop cannot match.
func TestProbeOwnerReadsOnlyTheOwner(t *testing.T) {
	if got := ProbeOwner([]byte(`{"schema": 2, "owner_uid": 1001, "a_newer_field": {"x": 1}}`)); got == nil || *got != 1001 {
		t.Fatalf("ProbeOwner = %v, want 1001", got)
	}
	for _, b := range []string{`{`, `{"owner_uid": null}`, `{"owner_uid": "1001"}`, `{"owner_uid": 1001.5}`, `{"schema": 2}`, `[]`} {
		if got := ProbeOwner([]byte(b)); got != nil {
			t.Errorf("%s: owner %d, want none", b, *got)
		}
	}
}
