// Package packaging checks that the store packages in this directory point at assets
// the release workflow really publishes, all name the same version, and carry
// well-formed checksums. packaging/render.sh writes them; this keeps a hand edit or a
// renamed release asset from shipping a package that cannot download.
package packaging

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	workflowPath = "../.github/workflows/desktop-release.yml"
	caskPath     = "homebrew/cashpilot-desktop.rb"
	aurDir       = "aur/cashpilot-desktop-bin"
	wingetRoot   = "winget/GeiserX.CashPilotDesktop"
)

var (
	sha256Re  = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	assetRe   = regexp.MustCompile(`releases/download/[^/"'\s]+/(CashPilot-Desktop-[^"'\s]+)`)
	distRe    = regexp.MustCompile(`dist[/\\]CashPilot-Desktop-\$\{\{ matrix\.platform \}\}((?:-setup)?\.[a-z.]+)`)
	runnerOS  = map[string]string{"macos": "macOS", "ubuntu": "Linux", "windows": "Windows"}
	runnerIf  = regexp.MustCompile(`runner\.os == '(\w+)'`)
	urlVerRe  = regexp.MustCompile(`releases/download/v([^/]+)/`)
	caskVerRe = regexp.MustCompile(`(?m)^  version "([^"]+)"$`)
	caskShaRe = regexp.MustCompile(`(?m)^ +(?:sha256 )?(arm|intel): +"([^"]+)",?$`)
	// caskArchRe reads the cask's `arch arm: "arm64", intel: "amd64"` stanza: the
	// value Homebrew puts in #{arch} on each kind of Mac.
	caskArchRe = regexp.MustCompile(`(?m)^  arch arm: "([^"]+)", intel: "([^"]+)"$`)
)

// caskPerMac returns the cask as Homebrew reads it on an Apple silicon Mac and on
// an Intel Mac, with #{arch} filled in. Each must download its own release file.
func caskPerMac(t *testing.T) map[string]string {
	t.Helper()
	cask := read(t, caskPath)
	m := caskArchRe.FindStringSubmatch(cask)
	if m == nil {
		t.Fatal(`homebrew cask has no 'arch arm: "...", intel: "..."' line`)
	}
	return map[string]string{
		"homebrew cask (Apple silicon)": strings.ReplaceAll(cask, "#{arch}", m[1]),
		"homebrew cask (Intel)":         strings.ReplaceAll(cask, "#{arch}", m[2]),
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// downloadOnly are published assets no package installs: the portable Windows
// exes, since winget installs the installer instead, and the Arm64 Linux and
// Windows builds. render.sh renders each package from a published release, and
// no release had the Arm64 files yet when they were added; the AUR package
// (aarch64) and the winget manifest (an arm64 installer) can carry them once one
// does.
var downloadOnly = map[string]bool{
	"CashPilot-Desktop-windows-amd64.exe":       true,
	"CashPilot-Desktop-windows-arm64.exe":       true,
	"CashPilot-Desktop-windows-arm64-setup.exe": true,
	"CashPilot-Desktop-linux-arm64.tar.gz":      true,
}

// publishedAssets returns the asset file names desktop-release.yml uploads, built from
// its matrix and the dist/ names in its per-OS packaging steps. Windows publishes
// two: the installer (-setup.exe) and the portable exe.
func publishedAssets(t *testing.T, workflow string) []string {
	t.Helper()
	var wf struct {
		Jobs struct {
			Build struct {
				Strategy struct {
					Matrix struct {
						Include []struct{ Runner, Platform string }
					}
				}
				Steps []struct {
					If  string
					Run string
				}
			}
		}
	}
	if err := yaml.Unmarshal([]byte(workflow), &wf); err != nil {
		t.Fatal(err)
	}
	extByOS := map[string]map[string]bool{}
	for _, s := range wf.Jobs.Build.Steps {
		for _, m := range distRe.FindAllStringSubmatch(s.Run, -1) {
			osm := runnerIf.FindStringSubmatch(s.If)
			if osm == nil {
				t.Fatalf("packaging step writing %q has no runner.os condition", m[0])
			}
			if extByOS[osm[1]] == nil {
				extByOS[osm[1]] = map[string]bool{}
			}
			extByOS[osm[1]][m[1]] = true
		}
	}
	var out []string
	for _, inc := range wf.Jobs.Build.Strategy.Matrix.Include {
		osName := runnerOS[strings.SplitN(inc.Runner, "-", 2)[0]]
		exts, ok := extByOS[osName]
		if !ok {
			t.Fatalf("matrix platform %s (runner %s) has no packaging step", inc.Platform, inc.Runner)
		}
		for ext := range exts {
			out = append(out, "CashPilot-Desktop-"+inc.Platform+ext)
		}
	}
	if len(out) == 0 {
		t.Fatal("found no published assets in the release workflow")
	}
	sort.Strings(out)
	return out
}

func wingetDir(t *testing.T) string {
	t.Helper()
	entries, err := os.ReadDir(wingetRoot)
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	if len(dirs) != 1 {
		t.Fatalf("want exactly one version directory under %s, got %v", wingetRoot, dirs)
	}
	return filepath.Join(wingetRoot, dirs[0])
}

// srcinfoValues returns every value of `key = value` lines in a .SRCINFO.
func srcinfoValues(srcinfo, key string) []string {
	var out []string
	for _, line := range strings.Split(srcinfo, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), " = "); ok && k == key {
			out = append(out, v)
		}
	}
	return out
}

func TestPackagesPointAtPublishedAssets(t *testing.T) {
	want := publishedAssets(t, read(t, workflowPath))

	bodies := caskPerMac(t)
	for name, path := range map[string]string{
		"AUR PKGBUILD":     filepath.Join(aurDir, "PKGBUILD"),
		"AUR .SRCINFO":     filepath.Join(aurDir, ".SRCINFO"),
		"winget installer": filepath.Join(wingetDir(t), "GeiserX.CashPilotDesktop.installer.yaml"),
	} {
		bodies[name] = read(t, path)
	}
	seen := map[string]bool{}
	for name, body := range bodies {
		matches := assetRe.FindAllStringSubmatch(body, -1)
		if len(matches) != 1 {
			t.Errorf("%s: want exactly one release asset URL, got %d", name, len(matches))
			continue
		}
		asset := matches[0][1]
		if i := sort.SearchStrings(want, asset); i == len(want) || want[i] != asset {
			t.Errorf("%s: asset %q is not one the release publishes %v", name, asset, want)
		}
		seen[asset] = true
	}
	for _, a := range want {
		if !seen[a] && !downloadOnly[a] {
			t.Errorf("no package installs the published asset %q", a)
		}
	}
	for a := range downloadOnly {
		if i := sort.SearchStrings(want, a); i == len(want) || want[i] != a {
			t.Errorf("download-only asset %q is not published any more; drop it from downloadOnly", a)
		}
	}
}

// labelLineRe reads one "file|label" line of the release's labelling step.
var labelLineRe = regexp.MustCompile(`(?m)^\s*(?:labels=')?((?:CashPilot-Desktop-|SHA256SUMS)[^|'\s]*)\|([^'\n]+)'?$`)

// TestEveryPublishedAssetHasALabel checks the release's "Label the release files"
// step names every file the release publishes, and only those, under a label that
// says which system it is for. Without it, a new file would make that step fail
// after the release was already out.
func TestEveryPublishedAssetHasALabel(t *testing.T) {
	workflow := read(t, workflowPath)
	var wf struct {
		Jobs struct {
			Publish struct {
				Steps []struct{ Name, Run string }
			}
		}
	}
	if err := yaml.Unmarshal([]byte(workflow), &wf); err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{}
	for _, step := range wf.Jobs.Publish.Steps {
		if step.Name != "Label the release files" {
			continue
		}
		for _, m := range labelLineRe.FindAllStringSubmatch(step.Run, -1) {
			labels[m[1]] = m[2]
		}
	}
	if len(labels) == 0 {
		t.Fatal(`found no "Label the release files" step with file|label lines in the publish job`)
	}
	want := append(publishedAssets(t, workflow), "SHA256SUMS", provenanceAsset)
	for _, a := range want {
		label, ok := labels[a]
		if !ok {
			t.Errorf("the published file %q has no label", a)
			continue
		}
		var system string
		switch {
		case strings.Contains(a, "-windows-"):
			system = "Windows"
		case strings.Contains(a, "-darwin-"):
			system = "macOS"
		case strings.Contains(a, "-linux-"):
			system = "Linux"
		default:
			continue
		}
		if !strings.HasPrefix(label, "CashPilotClub Desktop for "+system+" ") {
			t.Errorf("%s is labelled %q; want it to start with \"CashPilotClub Desktop for %s\"", a, label, system)
		}
	}
	for a := range labels {
		if !slices.Contains(want, a) {
			t.Errorf("label for %q, which the release does not publish", a)
		}
	}
	if !strings.Contains(labels["CashPilot-Desktop-windows-amd64-setup.exe"], "installer") {
		t.Errorf("the Windows installer's label does not say installer: %q", labels["CashPilot-Desktop-windows-amd64-setup.exe"])
	}
}

// provenanceAsset is the signed build provenance the release publishes beside
// its downloads. OpenSSF Scorecard's Signed-Releases check finds provenance on a
// release by this suffix, .intoto.jsonl, among its assets.
const provenanceAsset = "CashPilot-Desktop-provenance.intoto.jsonl"

// TestTheReleasePublishesItsProvenance reads the publish job and checks that the
// release would carry its provenance: the attestation's bundle is written to
// provenanceAsset, cmd/provenancecheck and gh check that file before the release
// is created, and the release uploads it. The attestation alone lives only in
// GitHub's API, which Scorecard and offline users do not read.
func TestTheReleasePublishesItsProvenance(t *testing.T) {
	if !strings.HasSuffix(provenanceAsset, ".intoto.jsonl") {
		t.Fatalf("%s does not end in .intoto.jsonl, the name Scorecard looks for", provenanceAsset)
	}
	var wf struct {
		Jobs struct {
			Publish struct {
				Permissions map[string]string
				Steps       []struct {
					Name, ID, Uses, Run string
					Env                 map[string]string
					With                map[string]string
				}
			}
		}
	}
	if err := yaml.Unmarshal([]byte(read(t, workflowPath)), &wf); err != nil {
		t.Fatal(err)
	}
	for perm, want := range map[string]string{"contents": "write", "id-token": "write", "attestations": "write"} {
		if got := wf.Jobs.Publish.Permissions[perm]; got != want {
			t.Errorf("the publish job has %s: %q; it needs %q to sign and publish the provenance", perm, got, want)
		}
	}
	path := "artifacts/" + provenanceAsset
	attest, written, release := -1, -1, -1
	attestID := ""
	for i, s := range wf.Jobs.Publish.Steps {
		switch {
		case strings.HasPrefix(s.Uses, "actions/attest-build-provenance@"):
			attest, attestID = i, s.ID
		case attest >= 0 && attestID != "" &&
			strings.Contains(s.Env["BUNDLE"], "steps."+attestID+".outputs.bundle-path") &&
			strings.Contains(s.Run, `> "$prov"`) && strings.Contains(s.Run, "prov="+path) &&
			strings.Contains(s.Run, "go run ./cmd/provenancecheck -sums artifacts/SHA256SUMS \"$prov\"") &&
			strings.Contains(s.Run, `gh attestation verify "$f" --bundle "$prov"`):
			written = i
		case strings.HasPrefix(s.Uses, "softprops/action-gh-release@"):
			release = i
			if !slices.Contains(strings.Fields(s.With["files"]), path) {
				t.Errorf("the release step does not upload %s; its files are:\n%s", path, s.With["files"])
			}
		}
	}
	switch {
	case attest < 0:
		t.Fatal("the publish job has no actions/attest-build-provenance step")
	case attestID == "":
		t.Fatal("the attestation step has no id, so no later step can read its bundle-path")
	case written < 0:
		t.Fatalf("no step after the attestation writes its bundle-path to %s and checks it with cmd/provenancecheck and gh attestation verify", path)
	case release < 0:
		t.Fatal("the publish job has no softprops/action-gh-release step")
	case written > release:
		t.Errorf("the provenance is written and checked after the release is created (step %d > %d)", written, release)
	}
}

func TestPackagesAgreeOnVersion(t *testing.T) {
	cask := read(t, caskPath)
	pkgbuild := read(t, filepath.Join(aurDir, "PKGBUILD"))
	srcinfo := read(t, filepath.Join(aurDir, ".SRCINFO"))
	wdir := wingetDir(t)

	// A URL pinned to a literal tag would install an old release under a new version line.
	if !strings.Contains(cask, "releases/download/v#{version}/") {
		t.Error("homebrew cask URL does not use the version line")
	}
	if !strings.Contains(pkgbuild, "releases/download/v${pkgver}/") {
		t.Error("PKGBUILD source URL does not use pkgver")
	}

	versions := map[string]string{"winget directory": filepath.Base(wdir)}
	if m := caskVerRe.FindStringSubmatch(cask); m != nil {
		versions["homebrew cask"] = m[1]
	} else {
		t.Error("homebrew cask has no version line")
	}
	if m := regexp.MustCompile(`(?m)^pkgver=(\S+)$`).FindStringSubmatch(pkgbuild); m != nil {
		versions["AUR PKGBUILD"] = m[1]
	} else {
		t.Error("PKGBUILD has no pkgver")
	}
	if v := srcinfoValues(srcinfo, "pkgver"); len(v) == 1 {
		versions["AUR .SRCINFO"] = v[0]
	} else {
		t.Errorf(".SRCINFO: want one pkgver, got %v", v)
	}
	for i, src := range srcinfoValues(srcinfo, "source") {
		if m := urlVerRe.FindStringSubmatch(src); m != nil {
			versions[fmt.Sprintf(".SRCINFO source %d", i+1)] = m[1]
		}
	}
	for _, f := range []string{"GeiserX.CashPilotDesktop.yaml", "GeiserX.CashPilotDesktop.installer.yaml", "GeiserX.CashPilotDesktop.locale.en-US.yaml"} {
		body := read(t, filepath.Join(wdir, f))
		var doc struct {
			PackageVersion string `yaml:"PackageVersion"`
		}
		if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatal(err)
		}
		versions["winget "+f] = doc.PackageVersion
		if m := urlVerRe.FindStringSubmatch(body); m != nil {
			versions["winget "+f+" URL"] = m[1]
		}
	}

	ref := versions["winget directory"]
	for name, v := range versions {
		if v != ref {
			t.Errorf("%s says version %q, winget directory says %q", name, v, ref)
		}
	}
}

func TestChecksumsAreWellFormed(t *testing.T) {
	var sums []string
	caskSums := map[string]string{}
	for _, m := range caskShaRe.FindAllStringSubmatch(read(t, caskPath), -1) {
		caskSums[m[1]] = m[2]
	}
	for _, chip := range []string{"arm", "intel"} {
		if caskSums[chip] == "" {
			t.Errorf("homebrew cask has no sha256 for %s Macs", chip)
		}
		sums = append(sums, caskSums[chip])
	}

	var installer struct {
		Installers []struct {
			InstallerSha256 string `yaml:"InstallerSha256"`
		} `yaml:"Installers"`
	}
	if err := yaml.Unmarshal([]byte(read(t, filepath.Join(wingetDir(t), "GeiserX.CashPilotDesktop.installer.yaml"))), &installer); err != nil {
		t.Fatal(err)
	}
	for _, in := range installer.Installers {
		sums = append(sums, in.InstallerSha256)
	}

	pkgbuild := read(t, filepath.Join(aurDir, "PKGBUILD"))
	m := regexp.MustCompile(`(?s)\nsha256sums=\((.*?)\)`).FindStringSubmatch(pkgbuild)
	if m == nil {
		t.Fatal("PKGBUILD has no sha256sums array")
	}
	pkgSums := strings.Fields(strings.NewReplacer("'", " ", `"`, " ").Replace(m[1]))
	srcSums := srcinfoValues(read(t, filepath.Join(aurDir, ".SRCINFO")), "sha256sums")
	if strings.Join(pkgSums, ",") != strings.Join(srcSums, ",") {
		t.Errorf("PKGBUILD sha256sums %v differ from .SRCINFO %v; rerun packaging/render.sh", pkgSums, srcSums)
	}
	sums = append(sums, pkgSums...)

	if len(sums) != 6 {
		t.Errorf("want 6 checksums (cask arm and intel, winget, 3 AUR sources), got %d", len(sums))
	}
	for _, s := range sums {
		if !sha256Re.MatchString(s) {
			t.Errorf("%q is not a sha256", s)
		}
	}

	// The .desktop file ships from this directory, so its checksum must match the file.
	desktop, err := os.ReadFile(filepath.Join(aurDir, "cashpilot-desktop.desktop"))
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(desktop)
	if got := hex.EncodeToString(h[:]); len(pkgSums) != 3 || pkgSums[2] != got {
		t.Errorf("PKGBUILD lists %v for cashpilot-desktop.desktop, file hashes to %s; rerun packaging/render.sh", pkgSums, got)
	}
}

// TestSrcinfoMatchesPKGBUILD checks every array .SRCINFO copies from the PKGBUILD,
// so a hand edit to one file that render.sh did not regenerate into the other fails.
func TestSrcinfoMatchesPKGBUILD(t *testing.T) {
	pkgbuild := read(t, filepath.Join(aurDir, "PKGBUILD"))
	srcinfo := read(t, filepath.Join(aurDir, ".SRCINFO"))
	m := regexp.MustCompile(`(?m)^pkgver=(\S+)$`).FindStringSubmatch(pkgbuild)
	if m == nil {
		t.Fatal("PKGBUILD has no pkgver")
	}
	expand := strings.NewReplacer("${pkgver}", m[1], "$pkgver", m[1])
	quoted := regexp.MustCompile(`'([^']*)'|"([^"]*)"`)
	for _, key := range []string{"arch", "license", "depends", "optdepends", "provides", "conflicts", "options", "source"} {
		arr := regexp.MustCompile(`(?ms)^` + key + `=\((.*?)\)`).FindStringSubmatch(pkgbuild)
		if arr == nil {
			t.Errorf("PKGBUILD has no %s array", key)
			continue
		}
		var want []string
		for _, q := range quoted.FindAllStringSubmatch(arr[1], -1) {
			value := q[1] + q[2]
			if strings.HasPrefix(q[0], `"`) { // bash expands variables in double quotes only
				value = expand.Replace(value)
			}
			want = append(want, value)
		}
		if bare := strings.Fields(quoted.ReplaceAllString(arr[1], " ")); len(bare) > 0 {
			t.Errorf("PKGBUILD %s has unquoted entries %q; quote them so the .SRCINFO comparison covers them", key, bare)
		}
		got := srcinfoValues(srcinfo, key)
		if len(want) == 0 || strings.Join(want, "|") != strings.Join(got, "|") {
			t.Errorf("PKGBUILD %s %q differ from .SRCINFO %q; rerun packaging/render.sh", key, want, got)
		}
	}
}
