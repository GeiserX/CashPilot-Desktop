package catalogsync

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// liveEntry is a minimal but realistic upstream entry: live status, a floating image,
// and enough shape around docker.image that a rewrite has to find the right line.
const liveEntry = `name: Example
slug: example
category: bandwidth
status: active

referral:
  signup_url: "https://example.com/?ref=abc"
  code: "abc"

docker:
  # An image: mentioned in a comment, which a text search would hit first.
  image: example/thing
  platforms: [linux/amd64]
  env:
    - key: TOKEN
      label: "Token"
      description: "Paste the image: token from the dashboard"
`

func overlayDir(t *testing.T, pins string, appends map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if pins != "" {
		if err := os.WriteFile(filepath.Join(dir, "image-pins.yml"), []byte(pins), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for rel, body := range appends {
		full := filepath.Join(dir, "append", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func applyWith(t *testing.T, upstream map[string][]byte, pins string, appends map[string]string) (map[string][]byte, error) {
	t.Helper()
	ov, err := LoadOverlay(overlayDir(t, pins, appends))
	if err != nil {
		t.Fatalf("LoadOverlay: %v", err)
	}
	return Apply(upstream, ov)
}

const examplePin = `pins:
  example:
    image: "example/thing@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
    why: "test"
`

// TestApplyPinsOnlyTheImageLine is the core promise of the sync: the vendored file is
// upstream's bytes with one line changed. Everything else — comments, blank lines,
// the word "image:" inside a comment and inside a description — must survive
// untouched, because a sync that reflows the file hides the one change that matters
// inside hundreds that do not.
func TestApplyPinsOnlyTheImageLine(t *testing.T) {
	upstream := map[string][]byte{"bandwidth/example.yml": []byte(liveEntry)}

	out, err := applyWith(t, upstream, examplePin, nil)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	got := string(out["bandwidth/example.yml"])

	wantLines := strings.Split(liveEntry, "\n")
	gotLines := strings.Split(got, "\n")
	if len(gotLines) != len(wantLines) {
		t.Fatalf("line count changed: %d -> %d\n%s", len(wantLines), len(gotLines), got)
	}
	changed := 0
	for i := range wantLines {
		if wantLines[i] != gotLines[i] {
			changed++
			if gotLines[i] != `  image: "example/thing@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"` {
				t.Errorf("line %d changed to %q, which is not the pin", i+1, gotLines[i])
			}
		}
	}
	if changed != 1 {
		t.Errorf("%d lines changed, want exactly 1\n%s", changed, got)
	}
}

// TestApplyRejectsPinForAMovedImage is the guard that earns the overlay its keep. The
// ProxyBase migration moved an image to a different repository; holding the old
// digest under the new entry would leave Desktop deploying a retired image that looks
// healthy and earns nothing.
func TestApplyRejectsPinForAMovedImage(t *testing.T) {
	upstream := map[string][]byte{
		"bandwidth/example.yml": []byte(strings.Replace(liveEntry, "image: example/thing", "image: ghcr.io/elsewhere/thing", 1)),
	}

	_, err := applyWith(t, upstream, examplePin, nil)
	if err == nil {
		t.Fatal("Apply accepted a pin for a different repository; the sync must refuse")
	}
	if !strings.Contains(err.Error(), "ghcr.io/elsewhere/thing") {
		t.Errorf("error should name the image upstream now uses, got: %v", err)
	}
}

// TestApplyRejectsPinForARetaggedImage: a tag change is how upstream ships a new
// generation of a client. Keeping the old digest under the new tag is the same
// failure as keeping it under an old repository, and is easier to miss.
func TestApplyRejectsPinForARetaggedImage(t *testing.T) {
	upstream := map[string][]byte{
		"bandwidth/example.yml": []byte(strings.Replace(liveEntry, "image: example/thing", "image: example/thing:g4-latest", 1)),
	}

	if _, err := applyWith(t, upstream, examplePin, nil); err == nil {
		t.Fatal("Apply accepted a pin whose tag differs from upstream; the sync must refuse")
	}
}

// TestApplyRejectsAnUnpinnedLiveImage keeps the digest-pin rule from being dropped by
// omission: a new live entry arriving from upstream with a floating image stops the
// sync rather than landing unpinned and failing a different test later.
func TestApplyRejectsAnUnpinnedLiveImage(t *testing.T) {
	upstream := map[string][]byte{"bandwidth/example.yml": []byte(liveEntry)}

	_, err := applyWith(t, upstream, "", nil)
	if err == nil {
		t.Fatal("Apply accepted a live entry with a floating image and no pin")
	}
	if !strings.Contains(err.Error(), "example") {
		t.Errorf("error should name the unpinned service, got: %v", err)
	}
}

// TestApplyExemptsRetiredEntriesFromPinning: a dead entry's image may no longer
// resolve and it is never deployed, so demanding a digest for it would block the sync
// on a question nobody can answer.
func TestApplyExemptsRetiredEntriesFromPinning(t *testing.T) {
	for _, status := range []string{"dead", "broken", "dropped"} {
		body := strings.Replace(liveEntry, "status: active", "status: "+status, 1)
		out, err := applyWith(t, map[string][]byte{"bandwidth/example.yml": []byte(body)}, "", nil)
		if err != nil {
			t.Fatalf("status %s: Apply returned %v, want the entry to pass through unpinned", status, err)
		}
		if string(out["bandwidth/example.yml"]) != body {
			t.Errorf("status %s: a retired entry must be copied verbatim", status)
		}
	}
}

// TestApplyRejectsAStalePin: a pin left behind after upstream dropped or retired the
// service pins nothing, and left in place it reads as a live guarantee.
func TestApplyRejectsAStalePin(t *testing.T) {
	t.Run("service gone", func(t *testing.T) {
		upstream := map[string][]byte{"bandwidth/other.yml": []byte(strings.NewReplacer(
			"slug: example", "slug: other",
			"image: example/thing", "image: other/thing@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		).Replace(liveEntry))}
		if _, err := applyWith(t, upstream, examplePin, nil); err == nil {
			t.Fatal("Apply accepted a pin for a slug upstream no longer ships")
		}
	})

	t.Run("upstream pins it itself", func(t *testing.T) {
		upstream := map[string][]byte{"bandwidth/example.yml": []byte(strings.Replace(
			liveEntry, "image: example/thing", "image: example/thing@sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", 1))}
		if _, err := applyWith(t, upstream, examplePin, nil); err == nil {
			t.Fatal("Apply accepted a pin for an entry upstream already pins")
		}
	})
}

// TestApplyAppendsDesktopOnlyBlocks: the second overlay operation. The upstream bytes
// stay first and unchanged, the Desktop block follows.
func TestApplyAppendsDesktopOnlyBlocks(t *testing.T) {
	upstream := map[string][]byte{"bandwidth/example.yml": []byte(liveEntry)}
	extra := "native:\n  command: \"run\"\n"

	out, err := applyWith(t, upstream, examplePin, map[string]string{"bandwidth/example.yml": extra})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	got := string(out["bandwidth/example.yml"])
	if !strings.HasSuffix(got, "\n\n"+extra) {
		t.Errorf("appended block missing or misplaced:\n%s", got)
	}
	if !strings.Contains(got, `image: "example/thing@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`) {
		t.Error("the pin must still be applied to a file that also carries an append")
	}
}

// TestApplyWritesOverlayOnlyEntries: an overlay file with no upstream counterpart
// becomes the entry, which is how a Desktop-only service would be carried.
func TestApplyAcceptsOverlayOnlyEntries(t *testing.T) {
	upstream := map[string][]byte{"bandwidth/example.yml": []byte(liveEntry)}
	only := "name: Desktop Only\nslug: desktop-only\nstatus: active\n"

	out, err := applyWith(t, upstream, examplePin, map[string]string{"bandwidth/desktop-only.yml": only})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := string(out["bandwidth/desktop-only.yml"]); got != only {
		t.Errorf("overlay-only entry = %q, want it written verbatim", got)
	}
}

// TestApplyIsIdempotent: running the sync twice on unchanged inputs must produce the
// same bytes, or every sync would show a diff and the drift check would never be
// quiet.
func TestApplyIsIdempotent(t *testing.T) {
	upstream := map[string][]byte{"bandwidth/example.yml": []byte(liveEntry)}
	appends := map[string]string{"bandwidth/example.yml": "native:\n  command: \"run\"\n"}

	first, err := applyWith(t, upstream, examplePin, appends)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	second, err := applyWith(t, upstream, examplePin, appends)
	if err != nil {
		t.Fatalf("Apply (second run): %v", err)
	}
	if len(Diff(first, second)) != 0 {
		t.Error("two runs over identical inputs produced different output")
	}
}

// TestDiffReportsEveryKindOfDrift covers what the weekly check reports: an entry
// upstream added, one it removed, and one whose content moved.
func TestDiffReportsEveryKindOfDrift(t *testing.T) {
	want := map[string][]byte{
		"a.yml": []byte("one"),
		"b.yml": []byte("two"),
	}
	have := map[string][]byte{
		"a.yml": []byte("one"),
		"b.yml": []byte("CHANGED"),
		"c.yml": []byte("three"),
	}

	got := Diff(want, have)
	if len(got) != 2 {
		t.Fatalf("Diff reported %d drifts, want 2: %+v", len(got), got)
	}
	if got[0].Path != "b.yml" || got[0].Kind != DriftChanged {
		t.Errorf("first drift = %+v, want b.yml changed", got[0])
	}
	if got[1].Path != "c.yml" || got[1].Kind != DriftExtra {
		t.Errorf("second drift = %+v, want c.yml extra", got[1])
	}

	if got := Diff(want, map[string][]byte{"a.yml": []byte("one")}); len(got) != 1 || got[0].Kind != DriftMissing {
		t.Errorf("a file upstream has and the vendored tree lacks = %+v, want one missing", got)
	}
	if len(Diff(want, want)) != 0 {
		t.Error("identical trees must report no drift")
	}
}

// TestLoadOverlayOnAMissingDirectory: no overlay is a legitimate state, not an error.
func TestLoadOverlayOnAMissingDirectory(t *testing.T) {
	ov, err := LoadOverlay(filepath.Join(t.TempDir(), "absent"))
	if err != nil {
		t.Fatalf("LoadOverlay on a missing directory returned %v, want an empty overlay", err)
	}
	if len(ov.ImagePins) != 0 || len(ov.Appends) != 0 {
		t.Errorf("empty overlay = %+v", ov)
	}
}

// THE RULE: a CRLF working tree is a checkout artefact, never drift.
//
// Git for Windows checks every file out through core.autocrlf=true by default, so the
// working tree holds CRLF while the repository holds LF. A byte-for-byte comparison
// there reported the whole catalog as drifted, and a CRLF overlay file appended CRLF
// into an LF document, which made the result differ from the vendored copy no matter
// how many times the sync ran. .gitattributes pins these paths to LF for a fresh
// clone; this is what keeps an already-CRLF tree honest.
func TestCRLFIsNotDrift(t *testing.T) {
	lf := []byte(liveEntry)
	crlf := []byte(strings.ReplaceAll(liveEntry, "\n", "\r\n"))

	if drift := Diff(map[string][]byte{"a.yml": lf}, map[string][]byte{"a.yml": crlf}); len(drift) != 0 {
		t.Errorf("a CRLF copy of the same file was reported as drift: %+v", drift)
	}
	changed := append(append([]byte{}, crlf...), []byte("notes: edited\r\n")...)
	if drift := Diff(map[string][]byte{"a.yml": lf}, map[string][]byte{"a.yml": changed}); len(drift) != 1 {
		t.Errorf("real drift through a CRLF file was missed: %+v", drift)
	}
}

// An overlay file checked out with CRLF must append the same bytes as the LF original,
// or every sync produces a file that -check then rejects.
func TestOverlayAppendsAreLineEndingAgnostic(t *testing.T) {
	upstream := map[string][]byte{"bandwidth/example.yml": []byte(liveEntry)}
	extra := "native:\n  command: \"run\"\n"

	lfOut, err := applyWith(t, upstream, examplePin, map[string]string{"bandwidth/example.yml": extra})
	if err != nil {
		t.Fatalf("Apply (LF overlay): %v", err)
	}
	crlfOut, err := applyWith(t, upstream, examplePin, map[string]string{
		"bandwidth/example.yml": strings.ReplaceAll(extra, "\n", "\r\n"),
	})
	if err != nil {
		t.Fatalf("Apply (CRLF overlay): %v", err)
	}
	if !bytes.Equal(lfOut["bandwidth/example.yml"], crlfOut["bandwidth/example.yml"]) {
		t.Errorf("a CRLF overlay file produced different bytes:\nLF:   %q\nCRLF: %q",
			lfOut["bandwidth/example.yml"], crlfOut["bandwidth/example.yml"])
	}
}

// THE RULE: the pin has to name the tag upstream actually uses, wherever upstream
// keeps it.
//
// A pin holds Desktop on one immutable build. When upstream re-tags a client (a new
// generation, a rename), the pinned digest is the previous generation, and it keeps
// running and looking healthy. The guard catches that by comparing the tag — but one
// entry (anyone-protocol) carries its tag in the legacy `docker.tag` key beside an
// untagged image, and a guard that reads only the image string sees no tag on either
// side and waves it through.
func TestPinGuardReadsTheLegacyDockerTagKey(t *testing.T) {
	entry := func(tag string) []byte {
		return []byte(`name: Legacy
slug: example
category: depin
status: active
docker:
  image: "ghcr.io/example/thing"
  tag: ` + tag + `
`)
	}
	pin := func(image string) string {
		return "pins:\n  example:\n    image: \"" + image + "\"\n    why: \"test\"\n"
	}

	upstream := map[string][]byte{"depin/example.yml": entry("latest")}

	out, err := applyWith(t, upstream, pin("ghcr.io/example/thing:latest@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), nil)
	if err != nil {
		t.Fatalf("a pin naming the entry's own tag was rejected: %v", err)
	}
	if !strings.Contains(string(out["depin/example.yml"]), `image: "ghcr.io/example/thing:latest@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`) {
		t.Errorf("pin not applied:\n%s", out["depin/example.yml"])
	}

	if _, err := applyWith(t, map[string][]byte{"depin/example.yml": entry("g5-latest")},
		pin("ghcr.io/example/thing:latest@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), nil); err == nil {
		t.Error("upstream re-tagged the image and the stale pin was accepted; Desktop would keep running the old build")
	}

	if _, err := applyWith(t, upstream, pin("ghcr.io/example/thing@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), nil); err == nil {
		t.Error("a pin that names no tag was accepted against an entry that has one, so a re-tag would go unnoticed")
	}
}

// THE RULE: a digest that cannot resolve is not a pin, on either side of the sync.
//
// Both pin checks used to be substring tests for "@sha256:". A pin of
// "example/thing@sha256:aaaa" satisfied that and pins nothing: the sync would land a
// vendored entry claiming an immutable image, and the deploy would fail at pull time
// with the overlay still reporting the service as pinned. The same substring test on
// the upstream side made a malformed digest arriving from the web catalog read as
// "upstream already pins this", so the entry needed no pin and quietly stayed
// floating. Both are now refused.
func TestApplyRefusesADigestThatCannotResolve(t *testing.T) {
	t.Run("the overlay pin is malformed", func(t *testing.T) {
		upstream := map[string][]byte{"bandwidth/example.yml": []byte(liveEntry)}
		pins := "pins:\n  example:\n    image: \"example/thing@sha256:aaaa\"\n    why: \"test\"\n"

		_, err := applyWith(t, upstream, pins, nil)
		if err == nil {
			t.Fatal("Apply accepted a pin whose digest is four characters long; it pins nothing")
		}
		if !strings.Contains(err.Error(), "64 lowercase hex") {
			t.Errorf("the refusal does not say what a digest has to look like: %v", err)
		}
	})

	t.Run("upstream's own digest is malformed", func(t *testing.T) {
		body := strings.Replace(liveEntry, "image: example/thing", "image: example/thing@sha256:aaaa", 1)
		upstream := map[string][]byte{"bandwidth/example.yml": []byte(body)}

		_, err := applyWith(t, upstream, "", nil)
		if err == nil {
			t.Fatal("a live entry whose digest cannot resolve was treated as already pinned")
		}
		if !strings.Contains(err.Error(), "example") {
			t.Errorf("the refusal does not name the service: %v", err)
		}
	})

	t.Run("a real digest is still accepted", func(t *testing.T) {
		upstream := map[string][]byte{"bandwidth/example.yml": []byte(liveEntry)}
		if _, err := applyWith(t, upstream, examplePin, nil); err != nil {
			t.Fatalf("a well-formed pin was refused: %v", err)
		}
	})
}

// TestApplyVendorsUnderscoreFoldersAsTheyAre: services/_i18n/<locale>.yml holds the
// catalog's translations, not a service. Apply must copy it byte for byte and never
// read it as an entry, whatever shape it has. The body below is a YAML list, which
// would fail to parse as a service.
func TestApplyVendorsUnderscoreFoldersAsTheyAre(t *testing.T) {
	body := []byte("- not a service\n- docker: image: x\n")
	upstream := map[string][]byte{
		"_i18n/es.yml":       body,
		"_i18n/en.yml":       []byte("example.description: \"Shares bandwidth\"\n"),
		"_ratings.yml":       []byte("example: 3\n"),
		"bandwidth/live.yml": []byte(strings.Replace(liveEntry, "status: active", "status: dead", 1)),
	}
	out, err := applyWith(t, upstream, "", nil)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	for rel, want := range upstream {
		if rel == "bandwidth/live.yml" {
			continue
		}
		if !bytes.Equal(out[rel], want) {
			t.Errorf("%s changed: got %q, want %q", rel, out[rel], want)
		}
	}
}

func holdOverlay(t *testing.T, webPath, webSHA, held string) string {
	t.Helper()
	dir := t.TempDir()
	decl := "holds:\n  " + webPath + ":\n    web_sha256: " + webSHA + "\n    pr: https://example.com/pull/1\n"
	if err := os.WriteFile(filepath.Join(dir, "holds.yml"), []byte(decl), 0o644); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(dir, "hold", filepath.FromSlash(webPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(held), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func sha(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// THE RULE: a hold replaces exactly the web file it was made against, and stops the
// sync the moment that web file changes, so a held copy can never hide a later web
// change or outlive the web fix it waits for.
func TestHoldReplacesOnlyTheWebFileItAnswers(t *testing.T) {
	const path = "services/bandwidth/example.yml"
	held := liveEntry + "notes: held\n"

	ov, err := LoadOverlay(holdOverlay(t, path, sha(liveEntry), held))
	if err != nil {
		t.Fatalf("LoadOverlay: %v", err)
	}
	web := map[string][]byte{path: []byte(liveEntry), "services/other.yml": []byte("x: 1\n")}
	if err := ApplyHolds(web, ov.Holds); err != nil {
		t.Fatalf("ApplyHolds: %v", err)
	}
	if string(web[path]) != held {
		t.Errorf("held file not applied:\n%s", web[path])
	}
	if string(web["services/other.yml"]) != "x: 1\n" {
		t.Errorf("an unheld file changed: %q", web["services/other.yml"])
	}

	t.Run("a changed web file stops the sync", func(t *testing.T) {
		moved := map[string][]byte{path: []byte(liveEntry + "notes: web moved\n")}
		err := ApplyHolds(moved, ov.Holds)
		if err == nil || !strings.Contains(err.Error(), "changed since the hold") || !strings.Contains(err.Error(), "https://example.com/pull/1") {
			t.Fatalf("want a refusal naming the change and the PR, got %v", err)
		}
		if string(moved[path]) != liveEntry+"notes: web moved\n" {
			t.Errorf("a refused hold still rewrote the file")
		}
	})
	t.Run("a hold equal to the web file is refused", func(t *testing.T) {
		same, err := LoadOverlay(holdOverlay(t, path, sha(liveEntry), liveEntry))
		if err != nil {
			t.Fatal(err)
		}
		if err := ApplyHolds(map[string][]byte{path: []byte(liveEntry)}, same.Holds); err == nil || !strings.Contains(err.Error(), "equals the web file") {
			t.Fatalf("want a refusal, got %v", err)
		}
	})
	t.Run("a hold for a file the web dropped is refused", func(t *testing.T) {
		if err := ApplyHolds(map[string][]byte{}, ov.Holds); err == nil || !strings.Contains(err.Error(), "no such file") {
			t.Fatalf("want a refusal, got %v", err)
		}
	})
	t.Run("CRLF in the web file is not a change", func(t *testing.T) {
		crlf := map[string][]byte{path: []byte(strings.ReplaceAll(liveEntry, "\n", "\r\n"))}
		if err := ApplyHolds(crlf, ov.Holds); err != nil {
			t.Fatalf("ApplyHolds: %v", err)
		}
	})
}

func TestLoadOverlayRefusesAHoldWithoutItsOtherHalf(t *testing.T) {
	const path = "services/bandwidth/example.yml"

	undeclared := holdOverlay(t, path, sha(liveEntry), "x: 1\n")
	if err := os.Remove(filepath.Join(undeclared, "holds.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOverlay(undeclared); err == nil || !strings.Contains(err.Error(), "does not declare") {
		t.Errorf("a held file with no declaration: got %v", err)
	}

	fileless := holdOverlay(t, path, sha(liveEntry), "x: 1\n")
	if err := os.RemoveAll(filepath.Join(fileless, "hold")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOverlay(fileless); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Errorf("a declaration with no held file: got %v", err)
	}

	if _, err := LoadOverlay(holdOverlay(t, path, "abc", "x: 1\n")); err == nil || !strings.Contains(err.Error(), "web_sha256") {
		t.Errorf("a hold without a full sha256: got %v", err)
	}
}

// THE RULE: web_sha256 is the hash of the web file with CRLF read as LF, so a hold
// recorded from a CRLF checkout (core.autocrlf=true) and one recorded from an LF
// checkout are the same hold, and both pass against either checkout.
func TestHoldHashIgnoresLineEndings(t *testing.T) {
	const path = "services/bandwidth/example.yml"
	lf := liveEntry
	crlf := strings.ReplaceAll(liveEntry, "\n", "\r\n")
	if HoldSHA256([]byte(lf)) != HoldSHA256([]byte(crlf)) {
		t.Fatalf("LF and CRLF copies hash differently: %s vs %s", HoldSHA256([]byte(lf)), HoldSHA256([]byte(crlf)))
	}
	for recordedFrom, body := range map[string]string{"LF": lf, "CRLF": crlf} {
		ov, err := LoadOverlay(holdOverlay(t, path, HoldSHA256([]byte(body)), liveEntry+"notes: held\n"))
		if err != nil {
			t.Fatalf("LoadOverlay: %v", err)
		}
		for checkout, web := range map[string]string{"LF": lf, "CRLF": crlf} {
			if err := ApplyHolds(map[string][]byte{path: []byte(web)}, ov.Holds); err != nil {
				t.Errorf("hold recorded from %s, %s checkout: %v", recordedFrom, checkout, err)
			}
		}
	}
}
