package packaging

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// These run render.sh itself on a copy of packaging/ against a fake release in a
// temp folder (CASHPILOT_RENDER_ASSETS), so the script is proved on the next
// release's asset set before that release exists. Nothing here touches the
// committed packages.

const renderTag, renderVer = "v9.8.7", "9.8.7"

var releaseAssets = []string{
	"CashPilot-Desktop-darwin-arm64.zip",
	"CashPilot-Desktop-darwin-amd64.zip",
	"CashPilot-Desktop-linux-amd64.tar.gz",
	"CashPilot-Desktop-windows-amd64-setup.exe",
	"CashPilot-Desktop-windows-amd64.exe",
}

func needRenderTools(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("render.sh is a bash script; the release machine is macOS or Linux")
	}
	for _, tool := range []string{"bash", "unzip", "perl", "tar", "awk"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		if _, err := exec.LookPath("shasum"); err != nil {
			t.Skip("neither sha256sum nor shasum is installed")
		}
	}
}

func zipWith(t *testing.T, entries ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		f, err := w.Create(e)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(e, "/") {
			fmt.Fprintf(f, "fake %s\n", e)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func tarGzWith(t *testing.T, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("fake binary\n")
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func shaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// fakeRelease writes the next release's assets, the icon and a SHA256SUMS in
// sha256sum's format. mutate may change the files before the sums are written;
// sumsMutate may change the sums text after.
func fakeRelease(t *testing.T, mutate func(files map[string][]byte), sumsMutate func(string) string) (string, map[string]string) {
	t.Helper()
	files := map[string][]byte{
		"CashPilot-Desktop-darwin-arm64.zip":        zipWith(t, "cashpilot-desktop.app/", "cashpilot-desktop.app/Contents/Info.plist"),
		"CashPilot-Desktop-darwin-amd64.zip":        zipWith(t, "cashpilot-desktop.app/", "cashpilot-desktop.app/Contents/Info.plist", "intel"),
		"CashPilot-Desktop-linux-amd64.tar.gz":      tarGzWith(t, "CashPilot Desktop"),
		"CashPilot-Desktop-windows-amd64-setup.exe": []byte("fake NSIS installer\n"),
		"CashPilot-Desktop-windows-amd64.exe":       []byte("fake portable exe\n"),
	}
	if mutate != nil {
		mutate(files)
	}
	dir := t.TempDir()
	shas := map[string]string{}
	var sums strings.Builder
	for _, name := range releaseAssets {
		b, ok := files[name]
		if !ok {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
		shas[name] = shaHex(b)
		fmt.Fprintf(&sums, "%s  %s\n", shas[name], name)
	}
	text := sums.String()
	if sumsMutate != nil {
		text = sumsMutate(text)
	}
	icon := []byte("fake png\n")
	shas["appicon.png"] = shaHex(icon)
	for name, b := range map[string][]byte{"SHA256SUMS": []byte(text), "appicon.png": icon} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, shas
}

// copyPackaging copies this folder into a temp folder, so render.sh rewrites the copy.
func copyPackaging(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		target := filepath.Join(dst, path)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

func runRender(t *testing.T, root, assets string) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", filepath.Join(root, "render.sh"), renderTag)
	cmd.Env = append(os.Environ(), "CASHPILOT_RENDER_ASSETS="+assets)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestRenderDryRunOnTheNextReleasesAssets(t *testing.T) {
	needRenderTools(t)
	assets, shas := fakeRelease(t, nil, nil)
	root := copyPackaging(t)
	out, err := runRender(t, root, assets)
	if err != nil {
		t.Fatalf("render.sh failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "LOCAL ASSETS from") {
		t.Errorf("a dry run did not say so:\n%s", out)
	}
	readRoot := func(p string) string {
		b, err := os.ReadFile(filepath.Join(root, p))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	cask := readRoot(caskPath)
	checkCaskKeepsTheHelperOnUpgrade(t, "rendered cask", cask)
	if m := caskVerRe.FindStringSubmatch(cask); m == nil || m[1] != renderVer {
		t.Errorf("cask version %v; want %s", m, renderVer)
	}
	got := map[string]string{}
	for _, m := range caskShaRe.FindAllStringSubmatch(cask, -1) {
		got[m[1]] = m[2]
	}
	if got["arm"] != shas["CashPilot-Desktop-darwin-arm64.zip"] || got["intel"] != shas["CashPilot-Desktop-darwin-amd64.zip"] {
		t.Errorf("cask sha256 arm %s intel %s; want the two zips' %s and %s", got["arm"], got["intel"], shas["CashPilot-Desktop-darwin-arm64.zip"], shas["CashPilot-Desktop-darwin-amd64.zip"])
	}

	pkgbuild := readRoot(filepath.Join(aurDir, "PKGBUILD"))
	desktopSha := shaHex([]byte(readRoot(filepath.Join(aurDir, "cashpilot-desktop.desktop"))))
	for _, want := range []string{"pkgver=" + renderVer, "pkgrel=1", shas["CashPilot-Desktop-linux-amd64.tar.gz"], shas["appicon.png"], desktopSha} {
		if !strings.Contains(pkgbuild, want) {
			t.Errorf("PKGBUILD lacks %q", want)
		}
	}
	srcinfo := readRoot(filepath.Join(aurDir, ".SRCINFO"))
	if got := srcinfoValues(srcinfo, "pkgver"); len(got) != 1 || got[0] != renderVer {
		t.Errorf(".SRCINFO pkgver %v", got)
	}
	if got := srcinfoValues(srcinfo, "sha256sums"); len(got) != 3 || got[0] != shas["CashPilot-Desktop-linux-amd64.tar.gz"] {
		t.Errorf(".SRCINFO sha256sums %v", got)
	}

	dirs, _ := filepath.Glob(filepath.Join(root, wingetRoot, "*"))
	if len(dirs) != 1 || filepath.Base(dirs[0]) != renderVer {
		t.Fatalf("winget folders %v; want one named %s", dirs, renderVer)
	}
	installer, err := os.ReadFile(filepath.Join(dirs[0], "GeiserX.CashPilotDesktop.installer.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"PackageVersion: " + renderVer,
		"releases/download/" + renderTag + "/CashPilot-Desktop-windows-amd64-setup.exe",
		"InstallerSha256: " + strings.ToUpper(shas["CashPilot-Desktop-windows-amd64-setup.exe"]),
	} {
		if !strings.Contains(string(installer), want) {
			t.Errorf("winget installer lacks %q", want)
		}
	}

	// The committed packages are untouched.
	if _, err := os.Stat(filepath.Join(wingetRoot, renderVer)); err == nil {
		t.Fatal("the dry run wrote into the committed winget folder")
	}
}

func TestRenderRefusesABrokenRelease(t *testing.T) {
	needRenderTools(t)
	cases := []struct {
		name   string
		files  func(map[string][]byte)
		sums   func(string) string
		reason string
	}{
		{"no Intel zip", func(f map[string][]byte) { delete(f, "CashPilot-Desktop-darwin-amd64.zip") }, nil, "CashPilot-Desktop-darwin-amd64.zip is not in"},
		{"zip without the app", func(f map[string][]byte) { f["CashPilot-Desktop-darwin-arm64.zip"] = zipWith(t, "Other.app/") }, nil, "has no cashpilot-desktop.app/"},
		{"tarball without the binary", func(f map[string][]byte) { f["CashPilot-Desktop-linux-amd64.tar.gz"] = tarGzWith(t, "cashpilot") }, nil, "has no 'CashPilot Desktop' file"},
		{"asset missing from SHA256SUMS", nil, func(s string) string {
			var keep []string
			for _, line := range strings.Split(s, "\n") {
				if !strings.HasSuffix(line, "linux-amd64.tar.gz") {
					keep = append(keep, line)
				}
			}
			return strings.Join(keep, "\n")
		}, "CashPilot-Desktop-linux-amd64.tar.gz is not in SHA256SUMS"},
		{"wrong digest in SHA256SUMS", nil, func(s string) string {
			return strings.Replace(s, s[:64], strings.Repeat("a", 64), 1)
		}, "!= SHA256SUMS"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assets, _ := fakeRelease(t, c.files, c.sums)
			out, err := runRender(t, copyPackaging(t), assets)
			if err == nil {
				t.Fatalf("render.sh accepted a release with %s:\n%s", c.name, out)
			}
			if !strings.Contains(out, c.reason) {
				t.Fatalf("render.sh failed without saying %q:\n%s", c.reason, out)
			}
		})
	}
}

func TestStoreDisplayNamesSayCashPilotClub(t *testing.T) {
	cask := read(t, caskPath)
	for _, want := range []string{`name "CashPilotClub Desktop"`, `cask "cashpilot-desktop"`, `app "cashpilot-desktop.app"`} {
		if !strings.Contains(cask, want) {
			t.Errorf("cask lacks %s", want)
		}
	}
	dir := wingetDir(t)
	locale := read(t, filepath.Join(dir, "GeiserX.CashPilotDesktop.locale.en-US.yaml"))
	installer := read(t, filepath.Join(dir, "GeiserX.CashPilotDesktop.installer.yaml"))
	if !strings.Contains(locale, "PackageName: CashPilotClub Desktop") || !strings.Contains(locale, "PackageIdentifier: GeiserX.CashPilotDesktop") {
		t.Errorf("winget locale must show CashPilotClub Desktop and keep its identifier")
	}
	if !strings.Contains(installer, "ProductCode: CashPilotDesktop") {
		t.Errorf("winget ProductCode changed; it is the Windows uninstall key of every install")
	}
	if desktop := read(t, filepath.Join(aurDir, "cashpilot-desktop.desktop")); !strings.Contains(desktop, "Name=CashPilotClub Desktop") {
		t.Errorf(".desktop Name is not CashPilotClub Desktop")
	}
}
