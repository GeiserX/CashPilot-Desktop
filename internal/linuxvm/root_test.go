package linuxvm

import (
	"bytes"
	"os/exec"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
)

// The command is the design's text, byte for byte.
func TestInstallCommandIsTheDesignsText(t *testing.T) {
	got, err := InstallCommand("/home/user/.cache/cashpilot/cashpilot-vm-"+ScriptSHA256, 1000, ScriptSHA256, ScriptCommit)
	if err != nil {
		t.Fatal(err)
	}
	want := `sudo sh -c 'set -e && d=$(mktemp -d) && trap "rm -rf \"$d\"" EXIT && cp -- "$1" "$d/cashpilot-vm" && echo "$2  $d/cashpilot-vm" | sha256sum -c --quiet - && bash "$d/cashpilot-vm" install --desktop --owner "$3" --ref "$4" --yes' sh '/home/user/.cache/cashpilot/cashpilot-vm-` + ScriptSHA256 + `' '` + ScriptSHA256 + `' '1000' '` + ScriptCommit + `'`
	if got != want {
		t.Fatalf("command\n%s\nwant\n%s", got, want)
	}
}

// A path the user controls reaches root as one argument, whatever it holds:
// sh itself splits the printed command, with sudo replaced by a function
// that prints its arguments.
func TestInstallCommandQuotesOddPaths(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("needs a POSIX sh")
	}
	for _, path := range []string{
		"/home/user/.cache/cashpilot/cashpilot-vm-x",
		"/home/o'brien/.cache/cash pilot/x",
		"/home/u/$(touch pwned)/`id`/\"q\"/x",
		"/home/u/'\\''/x",
		"/home/ü/x;rm -rf ~",
	} {
		cmd, err := InstallCommand(path, 1000, ScriptSHA256, ScriptCommit)
		if err != nil {
			t.Fatalf("%q: %v", path, err)
		}
		out, err := exec.Command("/bin/sh", "-c", `sudo() { for a in "$@"; do printf '%s\000' "$a"; done; }; `+cmd).Output()
		if err != nil {
			t.Fatalf("%q: sh: %v", path, err)
		}
		args := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
		want := []string{"sh", "-c", installScript, "sh", path, ScriptSHA256, "1000", ScriptCommit}
		if !slices.Equal(args, want) {
			t.Errorf("%q reaches root as %q", path, args)
		}
	}
}

func TestInstallCommandRefusesWhatItCannotPrintSafely(t *testing.T) {
	good := "/home/u/.cache/cashpilot/x"
	for name, c := range map[string]struct {
		path        string
		uid         int
		sha, commit string
	}{
		"a newline":      {"/home/u/x\nsudo rm -rf /", 1000, ScriptSHA256, ScriptCommit},
		"a control byte": {"/home/u/\x1b[2Jx", 1000, ScriptSHA256, ScriptCommit},
		"bad utf-8":      {"/home/u/\xffx", 1000, ScriptSHA256, ScriptCommit},
		"relative":       {"cache/x", 1000, ScriptSHA256, ScriptCommit},
		"root":           {good, 0, ScriptSHA256, ScriptCommit},
		"a short sha":    {good, 1000, ScriptSHA256[:20], ScriptCommit},
		"a tag":          {good, 1000, ScriptSHA256, "v3.5.0"},
		"a short commit": {good, 1000, ScriptSHA256, ScriptCommit[:12]},
	} {
		if cmd, err := InstallCommand(c.path, c.uid, c.sha, c.commit); err == nil {
			t.Errorf("%s: printed %q", name, cmd)
		}
	}
}

func TestWrapperArgvIsPkexecWrapperAndOneWord(t *testing.T) {
	for _, verb := range []string{VerbStart, VerbStop, VerbRemove} {
		argv, err := WrapperArgv(verb)
		if err != nil || !slices.Equal(argv, []string{"pkexec", "/usr/local/sbin/cashpilot-vm-desktop", verb}) {
			t.Errorf("%s: %q, %v", verb, argv, err)
		}
	}
	for _, verb := range []string{"verify", "install", "remove --yes", "", "start stop"} {
		if argv, err := WrapperArgv(verb); err == nil {
			t.Errorf("%q gives %q", verb, argv)
		}
	}
	if got := SudoCommand(VerbRemove); got != "sudo /usr/local/sbin/cashpilot-vm-desktop remove" {
		t.Fatalf("SudoCommand = %q", got)
	}
}

func TestLastLineIsTheScriptsReason(t *testing.T) {
	if got := lastLine([]byte("first\ncashpilot-vm: an install is still running\n\n")); got != "cashpilot-vm: an install is still running" {
		t.Fatalf("lastLine = %q", got)
	}
	if got := lastLine(bytes.TrimSpace(nil)); got != "" {
		t.Fatalf("lastLine of nothing = %q", got)
	}
}
