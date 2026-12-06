package linuxvm

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strconv"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// The embedded script is the pinned one byte for byte, and the constants the
// engine uses are the ones written in it. A checkout with CRLF line endings
// (see .gitattributes) or an edited copy fails here.
func TestEmbeddedScriptMatchesPin(t *testing.T) {
	sum := sha256.Sum256(script)
	if got := hex.EncodeToString(sum[:]); got != ScriptSHA256 {
		t.Fatalf("the embedded script's SHA-256 is %s, the pin is %s", got, ScriptSHA256)
	}
	if err := checkPin(Script()); err != nil {
		t.Fatalf("checkPin refuses the embedded script: %v", err)
	}
	for _, pos := range []int{0, len(script) / 2, len(script) - 1} {
		flipped := Script()
		flipped[pos] ^= 0x01
		if checkPin(flipped) == nil {
			t.Fatalf("a script with byte %d flipped passes the pin", pos)
		}
	}
	if !bytes.Equal(Script(), script) || &Script()[0] == &script[0] {
		t.Fatal("Script must return a copy of the embedded bytes")
	}

	image := regexp.MustCompile(`(?m)^readonly WORKER_IMAGE="([^"]+)"$`).FindAllSubmatch(script, -1)
	if len(image) != 1 || string(image[0][1]) != WorkerImage {
		t.Fatalf("the script's WORKER_IMAGE lines are %q, the Go constant is %s", image, WorkerImage)
	}
	version := regexp.MustCompile(`(?m)^readonly CPVM_VERSION=([0-9]+)$`).FindAllSubmatch(script, -1)
	if len(version) != 1 || string(version[0][1]) != strconv.Itoa(ScriptVersion) {
		t.Fatalf("the script's CPVM_VERSION lines are %q, the Go constant is %d", version, ScriptVersion)
	}
	for _, want := range []string{
		"DESKTOP_DIR=" + DesktopDir, "WRAPPER=" + Wrapper, "STATUS_DIR=" + StatusDir,
		"readonly VETH_HOST=" + VethHost, "readonly GUEST_WORKER_PORT=" + strconv.Itoa(WorkerPort),
	} {
		if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(want) + `$`).Match(script) {
			t.Errorf("the script has no line %q", want)
		}
	}
	if !commitRe.MatchString(ScriptCommit) {
		t.Fatalf("ScriptCommit %q is not a full commit", ScriptCommit)
	}
}

// The gate in internal/runtime reads install.json through the allow package.
// The engine must read the same file, in the folder the script writes.
func TestPinsUseAllowPaths(t *testing.T) {
	if InstallFile != allow.InstallFile || DesktopDir != allow.DesktopDir {
		t.Fatalf("the engine reads %s in %s, the gate reads %s in %s", InstallFile, DesktopDir, allow.InstallFile, allow.DesktopDir)
	}
	if allow.InstallFile != allow.DesktopDir+"/install.json" {
		t.Fatalf("the gate reads %s, outside %s", allow.InstallFile, allow.DesktopDir)
	}
	if !regexp.MustCompile(`(?m)^DESKTOP_DIR=` + regexp.QuoteMeta(allow.DesktopDir) + `$`).Match(script) {
		t.Fatalf("the script's DESKTOP_DIR is not %s", allow.DesktopDir)
	}
}
