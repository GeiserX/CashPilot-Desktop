package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A minimal but complete web catalog: one live, digest-pinned entry needs no overlay
// pin, so Apply has nothing to complain about and the test is about drift alone.
const upstreamEntry = `name: Example
slug: example
category: bandwidth
status: active
docker:
  image: "example/image@sha256:0000000000000000000000000000000000000000000000000000000000000000"
`

func writeCatalog(t *testing.T, root string, files map[string]string) string {
	t.Helper()
	for rel, body := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return root
}

// webCheckout lays out a local CashPilot checkout (-src) with one entry.
func webCheckout(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	writeCatalog(t, root, map[string]string{"services/bandwidth/example.yml": body})
	return root
}

// THE RULE: only real drift is drift.
//
// -check answers three different questions with three different exit codes, because
// the weekly workflow acts on them differently. A comparison that never happened —
// codeload down, a ref that does not exist, an overlay that will not parse — used to
// exit 1 exactly like drift, and the workflow then printed "services/ no longer
// matches the CashPilot web catalog" over a network error, naming files nobody had
// touched.
func TestCheckSeparatesDriftFromFailureToCompare(t *testing.T) {
	src := webCheckout(t, upstreamEntry)
	overlay := t.TempDir()

	t.Run("agreeing catalogs exit 0", func(t *testing.T) {
		out := t.TempDir()
		writeCatalog(t, out, map[string]string{"bandwidth/example.yml": upstreamEntry})
		err := run(src, "main", out, overlay, true)
		if code := exitCodeFor(err); code != 0 {
			t.Fatalf("exit %d (%v); want 0", code, err)
		}
	})

	t.Run("real drift exits 1", func(t *testing.T) {
		out := t.TempDir()
		writeCatalog(t, out, map[string]string{"bandwidth/example.yml": upstreamEntry + "notes: edited by hand\n"})
		err := run(src, "main", out, overlay, true)
		if code := exitCodeFor(err); code != exitDrift {
			t.Fatalf("exit %d (%v); want %d", code, err, exitDrift)
		}
		if !strings.Contains(err.Error(), "bandwidth/example.yml") {
			t.Fatalf("drift error does not name the file: %v", err)
		}
	})

	t.Run("a fetch that fails exits 2, not drift", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "nope", http.StatusNotFound)
		}))
		defer server.Close()
		restore := pointFetchAt(t, server.URL)
		defer restore()

		out := t.TempDir()
		writeCatalog(t, out, map[string]string{"bandwidth/example.yml": upstreamEntry})
		err := run("", "no-such-ref", out, overlay, true)
		if code := exitCodeFor(err); code != exitFailure {
			t.Fatalf("exit %d (%v); want %d", code, err, exitFailure)
		}
		if strings.Contains(err.Error(), "drifted") {
			t.Fatalf("a fetch failure was reported as drift: %v", err)
		}
	})

	t.Run("an unreadable overlay exits 2, not drift", func(t *testing.T) {
		broken := t.TempDir()
		writeCatalog(t, broken, map[string]string{"image-pins.yml": "pins: [this is not a map\n"})
		out := t.TempDir()
		writeCatalog(t, out, map[string]string{"bandwidth/example.yml": upstreamEntry})
		err := run(src, "main", out, broken, true)
		if code := exitCodeFor(err); code != exitFailure {
			t.Fatalf("exit %d (%v); want %d", code, err, exitFailure)
		}
	})
}

// pointFetchAt redirects the codeload fetch at a test server and removes the retry
// pause. Returns the restore function; the caller defers it.
func pointFetchAt(t *testing.T, base string) func() {
	t.Helper()
	oldBase, oldSleep := codeloadBase, fetchSleep
	codeloadBase = base
	fetchSleep = func(time.Duration) {}
	return func() { codeloadBase, fetchSleep = oldBase, oldSleep }
}

// tarball builds a gzipped tar shaped like codeload's, with the usual
// CashPilot-<ref>/ top-level directory.
func tarball(t *testing.T, top string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for rel, body := range files {
		hdr := &tar.Header{Name: top + "/" + rel, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header: %v", err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("tar body: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

// A transient failure is worth another go: the drift job runs once a week, and one
// dropped connection used to cost the whole week's answer — reported as drift.
func TestFetchRetriesATransientFailure(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			http.Error(w, "upstream hiccup", http.StatusBadGateway)
			return
		}
		_, _ = w.Write(tarball(t, "CashPilot-main", map[string]string{"services/bandwidth/example.yml": upstreamEntry}))
	}))
	defer server.Close()
	defer pointFetchAt(t, server.URL)()

	files, _, err := fetchUpstream("main")
	if err != nil {
		t.Fatalf("fetch gave up on a transient failure: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("made %d attempts; want 3", calls.Load())
	}
	if _, ok := files["bandwidth/example.yml"]; !ok {
		t.Fatalf("catalog not extracted: %v", files)
	}
}

// A ref that does not exist will not start existing: retrying a 404 only makes the
// job take three times as long to give the same answer.
func TestFetchDoesNotRetryAMissingRef(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer server.Close()
	defer pointFetchAt(t, server.URL)()

	if _, _, err := fetchUpstream("no-such-ref"); err == nil {
		t.Fatal("a 404 was reported as success")
	}
	if calls.Load() != 1 {
		t.Fatalf("made %d attempts at a 404; want 1", calls.Load())
	}
}

// THE RULE: -ref takes any ref, because the workflow input says so.
//
// codeload resolves a branch, a tag or a commit SHA under /tar.gz/<ref>, while the
// refs/heads/ form resolves branches ONLY. With the prefix, `-ref v1.37.0` answered
// 404 — which, before the exit codes above, the workflow announced as drift.
func TestFetchResolvesTagsAndCommitSHAs(t *testing.T) {
	for _, ref := range []string{"main", "v1.37.0", "51a1f6c0d0f3f2a1b9c8d7e6f5a4b3c2d1e0f9a8"} {
		t.Run(ref, func(t *testing.T) {
			var requested atomic.Value
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requested.Store(r.URL.Path)
				_, _ = w.Write(tarball(t, "CashPilot-"+ref, map[string]string{"services/bandwidth/example.yml": upstreamEntry}))
			}))
			defer server.Close()
			defer pointFetchAt(t, server.URL)()

			files, _, err := fetchUpstream(ref)
			if err != nil {
				t.Fatalf("fetch %s: %v", ref, err)
			}
			if got, want := requested.Load(), "/tar.gz/"+ref; got != want {
				t.Fatalf("requested %v; want %v", got, want)
			}
			if _, ok := files["bandwidth/example.yml"]; !ok {
				t.Fatalf("catalog not extracted for %s: %v", ref, files)
			}
		})
	}
}

// THE RULE: a Windows checkout is not drift.
//
// Git for Windows checks files out with CRLF by default (core.autocrlf=true), so a
// byte-for-byte comparison there reported every single file as changed on a clone
// nobody had touched. .gitattributes pins these paths to LF for a fresh clone; this
// is the other half, for a working tree that is already CRLF.
func TestACRLFWorkingTreeIsNotDrift(t *testing.T) {
	src := webCheckout(t, upstreamEntry)
	out := t.TempDir()
	writeCatalog(t, out, map[string]string{
		"bandwidth/example.yml": strings.ReplaceAll(upstreamEntry, "\n", "\r\n"),
	})
	if err := run(src, "main", out, t.TempDir(), true); err != nil {
		t.Fatalf("a CRLF checkout was reported as drift: %v", err)
	}
	// And the real thing is still caught through the CRLF.
	writeCatalog(t, out, map[string]string{
		"bandwidth/example.yml": strings.ReplaceAll(upstreamEntry+"notes: edited\n", "\n", "\r\n"),
	})
	err := run(src, "main", out, t.TempDir(), true)
	if code := exitCodeFor(err); code != exitDrift {
		t.Fatalf("real drift through a CRLF checkout exited %d (%v); want %d", code, err, exitDrift)
	}
}

// Writing the catalog out is the other half of -check: it must produce exactly what
// -check then accepts, including on a tree that was CRLF before.
func TestSyncWritesWhatCheckAccepts(t *testing.T) {
	src := webCheckout(t, upstreamEntry)
	out := t.TempDir()
	writeCatalog(t, out, map[string]string{
		"bandwidth/example.yml": strings.ReplaceAll(upstreamEntry, "\n", "\r\n"),
		"bandwidth/gone.yml":    "name: Gone\nslug: gone\n",
	})
	overlay := t.TempDir()

	if err := run(src, "main", out, overlay, false); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "bandwidth", "gone.yml")); !os.IsNotExist(err) {
		t.Fatalf("an entry the web catalog no longer ships survived the sync (err=%v)", err)
	}
	written, err := os.ReadFile(filepath.Join(out, "bandwidth", "example.yml"))
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if bytes.Contains(written, []byte("\r\n")) {
		t.Fatal("the sync wrote CRLF line endings")
	}
	if err := run(src, "main", out, overlay, true); err != nil {
		t.Fatalf("-check rejected what the sync just wrote: %v", err)
	}
}

// THE RULE: the Activity helper is the web repository's app/procnet.py, byte for byte,
// and the same check that guards the catalog guards it. Before, only a Go test that
// skipped without a web checkout beside this one compared them, so CI never could.
func TestProcnetIsVendoredAndChecked(t *testing.T) {
	const script = "print('helper v2')\n"
	src := webCheckout(t, upstreamEntry)
	writeCatalog(t, src, map[string]string{"app/procnet.py": script})
	out := t.TempDir()
	writeCatalog(t, out, map[string]string{"bandwidth/example.yml": upstreamEntry})
	old := procnetPath
	procnetPath = filepath.Join(t.TempDir(), "procnet.py")
	defer func() { procnetPath = old }()

	err := run(src, "main", out, t.TempDir(), true)
	if code := exitCodeFor(err); code != exitDrift || !strings.Contains(err.Error(), "procnet.py") {
		t.Fatalf("a missing helper copy exited %d (%v); want drift naming procnet.py", code, err)
	}
	if err := os.WriteFile(procnetPath, []byte("print('helper v1')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := exitCodeFor(run(src, "main", out, t.TempDir(), true)); code != exitDrift {
		t.Fatalf("a stale helper copy exited %d; want %d", code, exitDrift)
	}
	if err := run(src, "main", out, t.TempDir(), false); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got, _ := os.ReadFile(procnetPath); string(got) != script {
		t.Fatalf("sync wrote %q; want the web copy", got)
	}
	if err := run(src, "main", out, t.TempDir(), true); err != nil {
		t.Fatalf("-check rejected the helper the sync just wrote: %v", err)
	}
}

// A helper path under a missing directory is created, as the catalog's is.
func TestProcnetSyncCreatesItsDirectory(t *testing.T) {
	src := webCheckout(t, upstreamEntry)
	writeCatalog(t, src, map[string]string{"app/procnet.py": "print('h')\n"})
	out := t.TempDir()
	old := procnetPath
	procnetPath = filepath.Join(t.TempDir(), "not", "yet", "procnet.py")
	defer func() { procnetPath = old }()
	if err := run(src, "main", out, t.TempDir(), false); err != nil {
		t.Fatalf("sync into a missing directory: %v", err)
	}
	if got, _ := os.ReadFile(procnetPath); string(got) != "print('h')\n" {
		t.Fatalf("wrote %q", got)
	}
}

// With -procnet empty the helper is not read at all, so an unreadable one
// cannot fail a catalog-only run.
func TestAnEmptyProcnetPathSkipsTheHelper(t *testing.T) {
	src := webCheckout(t, upstreamEntry)
	// A directory where the file should be: reading it fails, and must not be tried.
	if err := os.MkdirAll(filepath.Join(src, "app", "procnet.py"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	old := procnetPath
	procnetPath = ""
	defer func() { procnetPath = old }()
	if err := run(src, "main", out, t.TempDir(), false); err != nil {
		t.Fatalf("a catalog-only run failed on the helper: %v", err)
	}
}

// The fetched tarball carries the helper too, so the weekly drift run compares it.
func TestFetchExtractsTheHelper(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(tarball(t, "CashPilot-main", map[string]string{
			"services/bandwidth/example.yml": upstreamEntry,
			"app/procnet.py":                 "print('x')\n",
			"app/importers/sources.yml":      "tools: {}\n",
			"scripts/referral_text_lint.py":  "print('lint')\n",
			"app/main.py":                    "ignored\n",
		}))
	}))
	defer server.Close()
	defer pointFetchAt(t, server.URL)()

	files, extra, err := fetchUpstream("main")
	if err != nil {
		t.Fatal(err)
	}
	// Every single vendored file comes out of the tarball: one singles() leaves
	// out never reaches the default `make catalog-sync` or the drift job.
	want := map[string]string{
		"app/procnet.py":                "print('x')\n",
		"app/importers/sources.yml":     "tools: {}\n",
		"scripts/referral_text_lint.py": "print('lint')\n",
	}
	for _, s := range singles() {
		if _, ok := want[s.web]; !ok {
			t.Fatalf("singles() has %s; add it to this tarball", s.web)
		}
	}
	for name, body := range want {
		if string(extra[name]) != body {
			t.Errorf("%s: got %q, want %q", name, extra[name], body)
		}
	}
	if len(extra) != len(want) || len(files) != 1 {
		t.Fatalf("extra=%q files=%v", extra, files)
	}
}

// THE RULE: the import mapping is the web repository's app/importers/sources.yml,
// byte for byte, under the same check as the catalog. A hand copy used to be the
// only thing keeping the two importers reading files the same way.
func TestImportMappingIsVendoredAndChecked(t *testing.T) {
	const mapping = "tools: {money4band: {}}\n"
	src := webCheckout(t, upstreamEntry)
	writeCatalog(t, src, map[string]string{"app/importers/sources.yml": mapping})
	out := t.TempDir()
	writeCatalog(t, out, map[string]string{"bandwidth/example.yml": upstreamEntry})
	oldP, oldS := procnetPath, sourcesPath
	procnetPath, sourcesPath = "", filepath.Join(t.TempDir(), "sources.yml")
	defer func() { procnetPath, sourcesPath = oldP, oldS }()

	if err := os.WriteFile(sourcesPath, []byte("tools: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := run(src, "main", out, t.TempDir(), true)
	if code := exitCodeFor(err); code != exitDrift || !strings.Contains(err.Error(), "sources.yml") {
		t.Fatalf("a stale mapping exited %d (%v); want drift naming sources.yml", code, err)
	}
	if err := run(src, "main", out, t.TempDir(), false); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got, _ := os.ReadFile(sourcesPath); string(got) != mapping {
		t.Fatalf("sync wrote %q; want the web copy", got)
	}
	if err := run(src, "main", out, t.TempDir(), true); err != nil {
		t.Fatalf("-check rejected the mapping the sync just wrote: %v", err)
	}
}

// THE RULE: a hold reaches both kinds of vendored file, the catalog entries and the
// singles, and -check then accepts the held copy and nothing else.
func TestHoldsApplyToEntriesAndSingles(t *testing.T) {
	const mapping = "tools: {money4band: {}}\n"
	const heldMapping = "tools: {money4band: {held: true}}\n"
	heldEntry := upstreamEntry + "notes: held\n"
	src := webCheckout(t, upstreamEntry)
	writeCatalog(t, src, map[string]string{"app/importers/sources.yml": mapping})

	shaOf := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	overlay := writeCatalog(t, t.TempDir(), map[string]string{
		"holds.yml": "holds:\n" +
			"  services/bandwidth/example.yml: {web_sha256: " + shaOf(upstreamEntry) + ", pr: p1}\n" +
			"  app/importers/sources.yml: {web_sha256: " + shaOf(mapping) + ", pr: p1}\n",
		"hold/services/bandwidth/example.yml": heldEntry,
		"hold/app/importers/sources.yml":      heldMapping,
	})
	out := t.TempDir()
	oldP, oldS := procnetPath, sourcesPath
	procnetPath, sourcesPath = "", filepath.Join(t.TempDir(), "sources.yml")
	defer func() { procnetPath, sourcesPath = oldP, oldS }()

	if err := run(src, "main", out, overlay, false); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(out, "bandwidth", "example.yml")); string(got) != heldEntry {
		t.Errorf("entry = %q; want the held copy", got)
	}
	if got, _ := os.ReadFile(sourcesPath); string(got) != heldMapping {
		t.Errorf("mapping = %q; want the held copy", got)
	}
	if err := run(src, "main", out, overlay, true); err != nil {
		t.Fatalf("-check rejected the held copies: %v", err)
	}

	// The web fix lands: the web file changes, and the hold must stop the sync.
	writeCatalog(t, src, map[string]string{"app/importers/sources.yml": heldMapping})
	err := run(src, "main", out, overlay, true)
	if err == nil || !strings.Contains(err.Error(), "app/importers/sources.yml") {
		t.Fatalf("a hold on a changed web file passed: %v", err)
	}
}

// THE RULE: turning a single off (-sources "") turns its hold off too. A hold only
// answers a file the sync vendors; an enabled single whose web file is missing is
// still refused.
func TestHoldOnADisabledSingleIsLeftOut(t *testing.T) {
	const mapping = "tools: {money4band: {}}\n"
	shaOf := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	overlay := writeCatalog(t, t.TempDir(), map[string]string{
		"holds.yml":                      "holds:\n  app/importers/sources.yml: {web_sha256: " + shaOf(mapping) + ", pr: p1}\n",
		"hold/app/importers/sources.yml": "tools: {money4band: {held: true}}\n",
	})
	src := webCheckout(t, upstreamEntry)
	writeCatalog(t, src, map[string]string{"app/importers/sources.yml": mapping})
	out := t.TempDir()
	oldP, oldS := procnetPath, sourcesPath
	defer func() { procnetPath, sourcesPath = oldP, oldS }()

	procnetPath, sourcesPath = "", ""
	if err := run(src, "main", out, overlay, false); err != nil {
		t.Fatalf("sync with -sources \"\": %v", err)
	}
	if err := run(src, "main", out, overlay, true); err != nil {
		t.Fatalf("-check with -sources \"\": %v", err)
	}

	sourcesPath = filepath.Join(t.TempDir(), "sources.yml")
	bare := webCheckout(t, upstreamEntry) // no app/importers/sources.yml
	err := run(bare, "main", out, overlay, true)
	if err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("an enabled single with no web file: got %v; want the missing-file refusal", err)
	}
}

// THE RULE: services/_desktop/ in the web repository holds Desktop's own sync
// metadata (holds.yml, image-pins.yml, append/**, hold/**) and is never vendored
// into Desktop's services/ tree or reported as drift — in either -src or tarball
// mode — while _i18n/, _schema.yml, _ratings.yml and category YAMLs still sync.
func TestDesktopMetadataDirIsIgnored(t *testing.T) {
	catalogFiles := map[string]string{
		"services/bandwidth/example.yml":                     upstreamEntry,
		"services/_schema.yml":                               "# schema\n",
		"services/_ratings.yml":                              "criteria: {}\n",
		"services/_i18n/en.yml":                              "example.desc: hi\n",
		"services/_desktop/holds.yml":                        "holds: {}\n",
		"services/_desktop/image-pins.yml":                   "pins: {}\n",
		"services/_desktop/append/bandwidth/extra.yml":       "native:\n  command: run\n",
		"services/_desktop/hold/services/bandwidth/held.yml": "name: Held\nslug: held\n",
		// Look-alikes of _desktop are not Desktop metadata and must still sync.
		"services/_desktop-foo/x.yml": "x: 1\n",
		"services/_desktop.yml":       "y: 1\n",
	}
	desktopFiles := map[string]string{
		"bandwidth/example.yml": upstreamEntry,
		"_schema.yml":           "# schema\n",
		"_ratings.yml":          "criteria: {}\n",
		"_i18n/en.yml":          "example.desc: hi\n",
		"_desktop-foo/x.yml":    "x: 1\n",
		"_desktop.yml":          "y: 1\n",
	}

	assertSyncedCleanly := func(t *testing.T, out string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(out, "_desktop")); !os.IsNotExist(err) {
			t.Fatalf("_desktop/ was copied into %s (err=%v)", out, err)
		}
		for rel := range desktopFiles {
			if _, err := os.Stat(filepath.Join(out, filepath.FromSlash(rel))); err != nil {
				t.Fatalf("expected %s to be synced: %v", rel, err)
			}
		}
	}

	t.Run("local -src", func(t *testing.T) {
		src := writeCatalog(t, t.TempDir(), catalogFiles)
		overlay := t.TempDir()
		oldP, oldS, oldL := procnetPath, sourcesPath, lintPath
		procnetPath, sourcesPath, lintPath = "", "", ""
		defer func() { procnetPath, sourcesPath, lintPath = oldP, oldS, oldL }()

		checkedOut := writeCatalog(t, t.TempDir(), desktopFiles)
		if err := run(src, "main", checkedOut, overlay, true); err != nil {
			t.Fatalf("-check against existing Desktop catalog reported drift: %v", err)
		}

		out := t.TempDir()
		if err := run(src, "main", out, overlay, false); err != nil {
			t.Fatalf("sync: %v", err)
		}
		assertSyncedCleanly(t, out)
		if err := run(src, "main", out, overlay, true); err != nil {
			t.Fatalf("-check after sync reported drift: %v", err)
		}
	})

	t.Run("tarball", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(tarball(t, "CashPilot-main", catalogFiles))
		}))
		defer server.Close()
		defer pointFetchAt(t, server.URL)()

		overlay := t.TempDir()
		oldP, oldS, oldL := procnetPath, sourcesPath, lintPath
		procnetPath, sourcesPath, lintPath = "", "", ""
		defer func() { procnetPath, sourcesPath, lintPath = oldP, oldS, oldL }()

		checkedOut := writeCatalog(t, t.TempDir(), desktopFiles)
		if err := run("", "main", checkedOut, overlay, true); err != nil {
			t.Fatalf("-check against existing Desktop catalog reported drift: %v", err)
		}

		out := t.TempDir()
		if err := run("", "main", out, overlay, false); err != nil {
			t.Fatalf("sync: %v", err)
		}
		assertSyncedCleanly(t, out)
		if err := run("", "main", out, overlay, true); err != nil {
			t.Fatalf("-check after sync reported drift: %v", err)
		}
	})
}

// THE RULE: a _desktop/ file inside Desktop's own services/ (left by an older sync)
// is not web metadata. -check reports it as drift, and a sync deletes it, so a
// successful sync leaves only the vendored files.
func TestStaleDesktopDirInDestinationIsDriftAndIsRemoved(t *testing.T) {
	src := writeCatalog(t, t.TempDir(), map[string]string{
		"services/bandwidth/example.yml":   upstreamEntry,
		"services/_desktop/image-pins.yml": "pins: {}\n",
	})
	overlay := t.TempDir()
	oldP, oldS, oldL := procnetPath, sourcesPath, lintPath
	procnetPath, sourcesPath, lintPath = "", "", ""
	defer func() { procnetPath, sourcesPath, lintPath = oldP, oldS, oldL }()

	out := writeCatalog(t, t.TempDir(), map[string]string{
		"bandwidth/example.yml": upstreamEntry,
		"_desktop/holds.yml":    "holds: {}\n",
	})
	err := run(src, "main", out, overlay, true)
	if err == nil || !strings.Contains(err.Error(), "_desktop/holds.yml") {
		t.Fatalf("-check must report the stale _desktop/holds.yml in the destination, got %v", err)
	}

	if err := run(src, "main", out, overlay, false); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "_desktop", "holds.yml")); !os.IsNotExist(err) {
		t.Fatalf("sync left the stale _desktop/holds.yml behind (err=%v)", err)
	}
	if err := run(src, "main", out, overlay, true); err != nil {
		t.Fatalf("-check after sync reported drift: %v", err)
	}
}
