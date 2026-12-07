package allow

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strconv"
)

// The folder and file root writes in the script's Desktop mode. They live here
// and not in linuxvm, because internal/runtime reads install.json for the gate
// and cannot import linuxvm.
const (
	DesktopDir  = "/var/lib/cashpilot-vm-desktop"
	InstallFile = DesktopDir + "/install.json"
)

// maxInstallBytes caps the read, as linuxvm does for every root file.
const maxInstallBytes = 256 << 10

var installIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// GateState is what install.json says about the gate.
type GateState struct {
	// Closed means Desktop must not start an allowlisted earner on this
	// computer.
	Closed bool
	// InstallID is the install's id when it is 32 hex digits, else "".
	InstallID string
	// Phase is the phase install.json names, "" for none. The gate is closed
	// in every phase but "removed"; the host-copy sweep reads it to act only
	// while the install is going in or is in.
	Phase string
	// Owned is true only when owner_uid is an integer equal to the uid read
	// for: an install.json this user's sweep may act on.
	Owned bool
	// Why says what closed or opened it, in English, for logs and tests.
	Why string
}

// ReadGate reads install.json at path for the user uid. It is lenient where
// leniency opens nothing, and closed where the file cannot be trusted:
//
//  1. No file: open.
//  2. Any other error, not a regular file (a symlink counts), or over
//     256 KiB: closed.
//  3. owner_uid missing, null or not an integer, which covers a file that is
//     not a JSON object: closed.
//  4. owner_uid of another user: open.
//  5. phase "removed": open.
//  6. Anything else, an unknown phase included: closed.
func ReadGate(path string, uid int) GateState {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return GateState{Why: "no install.json"}
	case err != nil:
		return GateState{Closed: true, Why: "install.json: " + err.Error()}
	case !info.Mode().IsRegular():
		return GateState{Closed: true, Why: "install.json is not a regular file"}
	}
	raw, err := readCapped(path)
	if err != nil {
		return GateState{Closed: true, Why: "install.json: " + err.Error()}
	}
	// A file that is not a JSON object leaves doc empty, so it names no
	// owner_uid and the gate stays closed below.
	var doc map[string]json.RawMessage
	_ = json.Unmarshal(raw, &doc)
	var st GateState
	var id string
	if json.Unmarshal(doc["install_id"], &id) == nil && installIDRe.MatchString(id) {
		st.InstallID = id
	}
	var phase string
	_ = json.Unmarshal(doc["phase"], &phase)
	st.Phase = phase
	owner, ok := integer(doc["owner_uid"])
	if !ok {
		st.Closed, st.Why = true, "install.json names no owner_uid"
		return st
	}
	if owner != int64(uid) {
		st.Why = "install.json is another user's"
		return st
	}
	st.Owned = true
	if phase == "removed" {
		st.Why = "phase removed"
		return st
	}
	st.Closed, st.Why = true, "phase "+strconv.Quote(phase)
	return st
}

// readCapped reads at most maxInstallBytes, and fails on a file that grew
// past it since the stat.
func readCapped(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxInstallBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxInstallBytes {
		return nil, errors.New("too big")
	}
	return b, nil
}

// integer is a JSON integer: no null, no string, no fraction, no exponent.
func integer(raw json.RawMessage) (int64, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	return n, err == nil
}
