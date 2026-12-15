// Package linuxvm is the Linux Secure VM as the app sees it
// (docs/design/secure-linux-vm.md). The VM, its fence and its guard are the
// CashPilot server's own script, scripts/cashpilot-vm, run in its Desktop
// mode. Desktop embeds one pinned copy of that script, prints the one command
// that installs it as root, and from then on only reads the files root writes
// (install.json, status.json, remove.json) and calls the guest's worker over
// the veth. Start, Stop and Undo go through the root-owned one-word wrapper
// behind pkexec.
//
// Placement, the gate and the allowlist are step 5 of the design; Place
// refuses in this version.
package linuxvm

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"

	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// The script, byte for byte as GeiserX/CashPilot has it at ScriptCommit.
// .gitattributes keeps it LF on every checkout, or the pin would not match.
//
//go:embed script/cashpilot-vm
var script []byte

const (
	// ScriptSHA256 is the SHA-256 of the embedded script. The install command
	// checks the copy root runs against it, and install.json's script_sha
	// must equal it, or the page asks for Undo, then Install.
	ScriptSHA256 = "7475a214e71146250ca5ccc6c087e3eb1b361ec5956d478b7f960c1fd52a71e9"
	// ScriptCommit is the full commit the script comes from, passed as
	// --ref. The guest downloads docker-compose.worker.yml at this commit
	// and checks it against the script's COMPOSE_SHA256, so it must be a
	// commit that serves that file (a0355038 or later, never the v3.5.0
	// tag 9a2bebdc).
	ScriptCommit = "cc98a41bb238b4b9d7c1372da03e743f6f46aad4"
	// WorkerImage is the script's WORKER_IMAGE (its line 76): the one image
	// both worker services in the guest run. The guest's architecture,
	// amd64, comes from this pin; /api/status does not report one.
	WorkerImage = "drumsergio/cashpilot-worker:3.7.0@sha256:19a4f7df51e4f6ae5acb0a9c5156a7ee0a8c6c607312d03b4d7e5318f907719d"
	// ScriptVersion is the script's CPVM_VERSION.
	ScriptVersion = 1
)

// Script returns a copy of the embedded script.
func Script() []byte { return bytes.Clone(script) }

// checkPin is whether b is the pinned script, byte for byte.
func checkPin(b []byte) error {
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != ScriptSHA256 {
		return errors.New("the embedded script does not match its pin")
	}
	return nil
}

// Fixed paths the script uses in Desktop mode. Every read goes through
// Deps.Root, so tests put them under a temporary folder.
const (
	DesktopDir  = allow.DesktopDir
	InstallFile = allow.InstallFile
	KeyFile     = DesktopDir + "/worker.key"
	// ForwardPolicyMarker beside install.json also says the install closed
	// the FORWARD policy (ledger forward_policy_set, :2437).
	ForwardPolicyMarker = DesktopDir + "/forward_policy_set"
	Wrapper             = "/usr/local/sbin/cashpilot-vm-desktop"
	InstalledScript     = "/usr/local/sbin/cashpilot-vm" // the script's BIN
	StatusDir           = "/run/cashpilot-vm-status"
	StatusFile          = StatusDir + "/status.json"
	RemoveFile          = StatusDir + "/remove.json"
	// ServerUnit is the guest unit; with no DesktopDir it is a server-mode
	// install, which Desktop leaves alone.
	ServerUnit = "/etc/systemd/system/cashpilot-vm.service"
	// InstallLock is held (flock) by an install or a remove for as long as
	// it runs, and shared by a Start. It is root 0600, so Desktop reads /proc/locks.
	InstallLock = "/run/cashpilot-vm.install.lock"
	KVMDevice   = "/dev/kvm"
	SystemdDir  = "/run/systemd/system"

	// VethHost is the host end of the veth; the client binds to it.
	VethHost   = "cpvm-host"
	WorkerPort = 8081
)

// The script's fixed size in Desktop mode (cmd_install defaults): the page
// shows it before Install.
const (
	GuestRAMMB  = 2048
	GuestCPUs   = 2
	GuestDiskGB = 20
)
