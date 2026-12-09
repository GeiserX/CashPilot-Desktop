package main

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The v2.3.0 release's real SHA256SUMS, and the build provenance GitHub holds
// for it (gh api repos/GeiserX/CashPilot-Desktop/attestations/sha256:<digest>),
// written one bundle per line as the release now publishes it.
const (
	fixtureSums       = "testdata/v2.3.0.SHA256SUMS"
	fixtureProvenance = "testdata/v2.3.0.intoto.jsonl"
)

func write(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func fixture(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// mutate decodes the fixture bundle, lets f change it, and writes it back as
// one line.
func mutate(t *testing.T, f func(b map[string]any, st map[string]any)) string {
	t.Helper()
	var b map[string]any
	if err := json.Unmarshal([]byte(fixture(t, fixtureProvenance)), &b); err != nil {
		t.Fatal(err)
	}
	env := b["dsseEnvelope"].(map[string]any)
	payload, err := base64.StdEncoding.DecodeString(env["payload"].(string))
	if err != nil {
		t.Fatal(err)
	}
	var st map[string]any
	if err := json.Unmarshal(payload, &st); err != nil {
		t.Fatal(err)
	}
	f(b, st)
	p, _ := json.Marshal(st)
	env["payload"] = base64.StdEncoding.EncodeToString(p)
	out, _ := json.Marshal(b)
	return write(t, "p.intoto.jsonl", string(out)+"\n")
}

func TestTheReleasedProvenancePasses(t *testing.T) {
	if err := run([]string{"-sums", fixtureSums, fixtureProvenance}, io.Discard); err != nil {
		t.Fatalf("the v2.3.0 provenance should pass: %v", err)
	}
}

func TestProvenanceThatWouldNotProveTheReleaseFails(t *testing.T) {
	sums := fixture(t, fixtureSums)
	cases := []struct {
		name       string
		provenance string
		sums       string
		want       string
	}{
		{
			name:       "the provenance file was never written",
			provenance: filepath.Join(t.TempDir(), "missing.intoto.jsonl"),
			want:       "no such file",
		},
		{
			name:       "the provenance file is empty",
			provenance: write(t, "empty.intoto.jsonl", "\n"),
			want:       "empty",
		},
		{
			name:       "a download the provenance does not name",
			provenance: fixtureProvenance,
			sums:       sums + strings.Repeat("ab", 32) + "  CashPilot-Desktop-darwin-amd64.zip\n",
			want:       "no provenance for CashPilot-Desktop-darwin-amd64.zip",
		},
		{
			name: "a subject whose digest is not the file's",
			provenance: mutate(t, func(_, st map[string]any) {
				subj := st["subject"].([]any)
				subj[1].(map[string]any)["digest"] = map[string]any{"sha256": strings.Repeat("0", 64)}
			}),
			want: "no provenance for CashPilot-Desktop-linux-amd64.tar.gz",
		},
		{
			name: "an unsigned envelope",
			provenance: mutate(t, func(b, _ map[string]any) {
				b["dsseEnvelope"].(map[string]any)["signatures"] = []any{}
			}),
			want: "not signed",
		},
		{
			name: "no certificate or log entry to verify against",
			provenance: mutate(t, func(b, _ map[string]any) {
				delete(b, "verificationMaterial")
			}),
			want: "no verification material",
		},
		{
			name: "not a provenance statement",
			provenance: mutate(t, func(_, st map[string]any) {
				st["predicateType"] = "https://spdx.dev/Document/v2.3"
			}),
			want: "want SLSA provenance",
		},
		{
			name:       "a plain checksum file under the provenance name",
			provenance: write(t, "p.intoto.jsonl", sums),
			want:       "not JSON",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sumsPath := fixtureSums
			if c.sums != "" {
				sumsPath = write(t, "SHA256SUMS", c.sums)
			}
			err := run([]string{"-sums", sumsPath, c.provenance}, io.Discard)
			if err == nil {
				t.Fatal("passed; want it to fail")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q; want it to say %q", err, c.want)
			}
		})
	}
}
