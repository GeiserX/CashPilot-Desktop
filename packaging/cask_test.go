package packaging

import (
	"path"
	"regexp"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/bgservice"
	"github.com/GeiserX/CashPilot-Desktop/internal/macvm"
)

// helperLabel is the background helper's launchd label.
const helperLabel = bgservice.DefaultLabel

// caskCode is the cask without heredocs (the caveats text) and comment lines,
// so a stanza search never matches words in prose.
func caskCode(cask string) string {
	cask = regexp.MustCompile(`(?s)<<~EOS\n.*?\n\s*EOS\n`).ReplaceAllString(cask, "<<~EOS\n")
	return regexp.MustCompile(`(?m)^\s*#.*\n`).ReplaceAllString(cask, "")
}

// uninstallStanzas returns every uninstall stanza, nested ones included, each
// up to the next line indented the same or less.
func uninstallStanzas(cask string) []string {
	lines := strings.Split(caskCode(cask), "\n")
	var out []string
	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		if !regexp.MustCompile(`^uninstall\b`).MatchString(trimmed) {
			continue
		}
		indent := len(line) - len(trimmed)
		stanza := []string{line}
		for _, next := range lines[i+1:] {
			rest := strings.TrimLeft(next, " ")
			if rest != "" && len(next)-len(rest) <= indent {
				break
			}
			stanza = append(stanza, next)
		}
		out = append(out, strings.Join(stanza, "\n"))
	}
	return out
}

// caskStanza returns the text of the stanza that starts with `  <name> ` up to
// the next top-level stanza or the end of the cask.
func caskStanza(cask, name string) string {
	start := regexp.MustCompile(`(?m)^  ` + name + `\b`).FindStringIndex(cask)
	if start == nil {
		return ""
	}
	rest := cask[start[1]:]
	next := regexp.MustCompile(`(?m)^  [a-z_]+[ \n]|^end$`).FindStringIndex(rest)
	if next == nil {
		return cask[start[0]:]
	}
	return cask[start[0] : start[1]+next[0]]
}

// checkCaskKeepsTheHelperOnUpgrade holds the rule behind a bug: Homebrew runs a
// cask's `uninstall` stanza on every `brew upgrade`, not only on `brew
// uninstall`. A `launchctl:` or a LaunchAgent `delete:` there unloads and
// removes the user's opt-in background helper at each upgrade, and the app
// never registers a helper that is not there (helper_follow.go). So the helper
// belongs in `zap` only.
func checkCaskKeepsTheHelperOnUpgrade(t *testing.T, where, cask string) {
	t.Helper()
	// Every uninstall stanza counts, nested ones (on_arm, on_intel) too: brew
	// accepts more than one, and each runs on upgrade.
	for _, stanza := range uninstallStanzas(cask) {
		if regexp.MustCompile(`launchctl|cloud\.cashpilot|LaunchAgents`).MatchString(stanza) {
			t.Errorf("%s: an uninstall stanza touches the helper, so every brew upgrade removes it:\n%s", where, stanza)
		}
	}
	zap := caskStanza(cask, "zap")
	if !regexp.MustCompile(`launchctl:\s+"` + regexp.QuoteMeta(helperLabel) + `"`).MatchString(zap) {
		t.Errorf("%s: zap does not unload the helper %s:\n%s", where, helperLabel, zap)
	}
	if !strings.Contains(zap, "~/Library/LaunchAgents/"+helperLabel+".plist") {
		t.Errorf("%s: zap does not delete the helper's LaunchAgent plist", where)
	}
	caveats := caskStanza(cask, "caveats")
	// A plain uninstall leaves the helper, so the caveat must name the command that removes it.
	if !strings.Contains(caveats, "--zap") {
		t.Errorf("%s: no caveat names `--zap`, the way to remove the helper:\n%s", where, caveats)
	}
}

func TestCaskKeepsTheHelperOnUpgrade(t *testing.T) {
	checkCaskKeepsTheHelperOnUpgrade(t, caskPath, read(t, caskPath))
}

func TestCaskPassesBrewStyleRules(t *testing.T) {
	cask := read(t, caskPath)
	// brew style (Cask/...): a macOS requirement is a bare symbol, `>= ` is an offense.
	if regexp.MustCompile(`depends_on macos: ">=`).MatchString(cask) {
		t.Error(`depends_on macos uses a ">= :name" string; brew style wants the bare symbol (depends_on macos: :monterey)`)
	}
}

func TestCaskZapCleansWhatTheAppWrites(t *testing.T) {
	zap := caskStanza(read(t, caskPath), "zap")
	for _, path := range []string{
		"~/.tart/vms/" + macvm.VMName,
		// The app's own Secure VM removal deletes the restore image and its partial download.
		"~/.tart/cache/IPSWs/" + path.Base(macvm.IPSWPin.URL),
		"~/.tart/cache/IPSWs/" + path.Base(macvm.IPSWPin.URL) + ".part",
		"~/Library/Application Support/com.cashpilot.desktop",
		"~/Library/Caches/CashPilot",
		"~/Library/Caches/com.wails.cashpilot-desktop",
		"~/Library/HTTPStorages/com.wails.cashpilot-desktop",
		"~/Library/LaunchAgents/" + helperLabel + ".plist",
		"~/Library/Preferences/com.wails.cashpilot-desktop.plist",
		"~/Library/Saved Application State/com.wails.cashpilot-desktop.savedState",
		"~/Library/WebKit/com.wails.cashpilot-desktop",
	} {
		if !strings.Contains(zap, `"`+path+`"`) {
			t.Errorf("zap does not remove %s", path)
		}
	}
	// The Secure VM's root-owned files are removed from the app, never by a zap.
	if strings.Contains(zap, `"/Library/`) {
		t.Error("zap reaches into /Library; the Secure VM's system files are removed from the app's Security page")
	}
}
