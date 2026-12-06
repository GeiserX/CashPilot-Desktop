package linuxvm

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// installScript is the sh -c body of the install command (design "Root").
// Root copies the cached script into a fresh root-only folder, checks that
// copy against the pin and runs that copy, so nothing can swap the file
// between the check and the run. Values come in as positional parameters and
// are never spliced into this string.
const installScript = `set -e && d=$(mktemp -d) && trap "rm -rf \"$d\"" EXIT && cp -- "$1" "$d/cashpilot-vm" && echo "$2  $d/cashpilot-vm" | sha256sum -c --quiet - && bash "$d/cashpilot-vm" install --desktop --owner "$3" --ref "$4" --yes`

// InstallCommand is the one command the page shows for the first install,
// which the user copies and runs with sudo. cachePath is where Desktop wrote
// the embedded script; the user can change it, so a control character (a
// newline would split the pasted command) is refused and everything else is
// single-quoted.
func InstallCommand(cachePath string, uid int, sha, commit string) (string, error) {
	if !strings.HasPrefix(cachePath, "/") {
		return "", fmt.Errorf("the script's cache path %q is not absolute", cachePath)
	}
	for _, r := range cachePath {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return "", fmt.Errorf("the script's cache path %q has a character a pasted command cannot carry", cachePath)
		}
	}
	if !sha256Re.MatchString(sha) {
		return "", fmt.Errorf("%q is not a SHA-256", sha)
	}
	if !commitRe.MatchString(commit) {
		return "", fmt.Errorf("%q is not a full commit", commit)
	}
	// The script refuses uid 0 and any uid with a leading 0 (:3242-3245).
	if uid <= 0 {
		return "", errors.New("the Secure VM's owner cannot be root")
	}
	return "sudo sh -c " + shQuote(installScript) + " sh " + shQuote(cachePath) + " " + shQuote(sha) + " " +
		shQuote(strconv.Itoa(uid)) + " " + shQuote(commit), nil
}

// commitRe is a full lowercase commit; the script refuses a tag, a branch or
// a short hash as --ref (:3241).
var commitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// shQuote single-quotes s for sh: each ' becomes '\”.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// The verbs the wrapper takes; any other word exits 2.
const (
	VerbStart  = "start"
	VerbStop   = "stop"
	VerbRemove = "remove"
)

// WrapperArgv is every root call Desktop makes after the install: pkexec,
// the root-owned wrapper and one word. It never carries the key or its path,
// and never any value from a file the user can write.
func WrapperArgv(verb string) ([]string, error) {
	switch verb {
	case VerbStart, VerbStop, VerbRemove:
		return []string{"pkexec", Wrapper, verb}, nil
	}
	return nil, fmt.Errorf("the wrapper takes start, stop or remove, not %q", verb)
}

// SudoCommand is what the page shows when pkexec cannot ask: no polkit agent,
// no authorization, or no pkexec at all.
func SudoCommand(verb string) string { return "sudo " + Wrapper + " " + verb }

// Exit codes of a wrapper call. 2 and 3 are the wrapper's own (a wrong word;
// no Desktop folder owned by root): the script never ran. 126 and 127 are
// pkexec's: the prompt was dismissed; or no agent, no authorization, or (from
// the wrapper's sh) a script that is not there.
const (
	exitWrapperUsage  = 2
	exitWrapperFolder = 3
	exitCancelled     = 126
	exitNoAgent       = 127
)

// lastLine is the last non-empty line of a command's stderr: the script's
// die() writes its reason there as "cashpilot-vm: <msg>" (:167).
func lastLine(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
