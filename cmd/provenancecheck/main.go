// Command provenancecheck checks the build provenance file a release publishes
// beside its downloads, before the release goes out:
//
//	go run ./cmd/provenancecheck -sums artifacts/SHA256SUMS artifacts/CashPilot-Desktop-provenance.intoto.jsonl
//
// The file holds one Sigstore bundle per line, the format
// `gh attestation verify <file> --bundle <this file> -R GeiserX/CashPilot-Desktop`
// reads. It passes only when every line is a signed bundle around an in-toto
// SLSA provenance statement, and every file listed in SHA256SUMS is a subject of
// one of them with the same digest. So a release cannot publish a provenance
// file that is missing, empty, unsigned, or silent about one of its downloads.
//
// It checks the shape and the coverage, not the signature itself: the release
// job runs `gh attestation verify` for that.
package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
)

const (
	bundleMediaPrefix = "application/vnd.dev.sigstore.bundle"
	inTotoPayloadType = "application/vnd.in-toto+json"
	statementType     = "https://in-toto.io/Statement/v1"
	slsaProvenance    = "https://slsa.dev/provenance/v1"
)

type bundle struct {
	MediaType            string          `json:"mediaType"`
	VerificationMaterial json.RawMessage `json:"verificationMaterial"`
	DSSEEnvelope         *struct {
		Payload     string            `json:"payload"`
		PayloadType string            `json:"payloadType"`
		Signatures  []json.RawMessage `json:"signatures"`
	} `json:"dsseEnvelope"`
}

type statement struct {
	Type          string `json:"_type"`
	PredicateType string `json:"predicateType"`
	Subject       []struct {
		Name   string            `json:"name"`
		Digest map[string]string `json:"digest"`
	} `json:"subject"`
}

// readSums returns file name -> sha256 from a `sha256sum` output.
func readSums(r io.Reader) (map[string]string, error) {
	sums := map[string]string{}
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		digest, name, ok := strings.Cut(line, "  ")
		if !ok || len(digest) != 64 || name == "" {
			return nil, fmt.Errorf("SHA256SUMS line %d is not \"<sha256>  <file>\": %q", n, line)
		}
		sums[strings.TrimPrefix(name, "*")] = strings.ToLower(digest)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(sums) == 0 {
		return nil, errors.New("SHA256SUMS lists no files")
	}
	return sums, nil
}

// subjects reads every bundle in a JSON Lines provenance file and returns the
// sha256 of each subject it signs, keyed by digest, valued by subject name.
func subjects(r io.Reader) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	lines := 0
	for n := 1; sc.Scan(); n++ {
		raw := bytes.TrimSpace(sc.Bytes())
		if len(raw) == 0 {
			continue
		}
		lines++
		var b bundle
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, fmt.Errorf("line %d is not JSON: %v", n, err)
		}
		if !strings.HasPrefix(b.MediaType, bundleMediaPrefix) {
			return nil, fmt.Errorf("line %d is not a Sigstore bundle (mediaType %q)", n, b.MediaType)
		}
		if len(b.VerificationMaterial) == 0 || string(b.VerificationMaterial) == "null" {
			return nil, fmt.Errorf("line %d has no verification material", n)
		}
		if b.DSSEEnvelope == nil {
			return nil, fmt.Errorf("line %d has no DSSE envelope", n)
		}
		if b.DSSEEnvelope.PayloadType != inTotoPayloadType {
			return nil, fmt.Errorf("line %d carries %q, not an in-toto statement", n, b.DSSEEnvelope.PayloadType)
		}
		if len(b.DSSEEnvelope.Signatures) == 0 {
			return nil, fmt.Errorf("line %d is not signed", n)
		}
		payload, err := base64.StdEncoding.DecodeString(b.DSSEEnvelope.Payload)
		if err != nil {
			return nil, fmt.Errorf("line %d: payload is not base64: %v", n, err)
		}
		var st statement
		if err := json.Unmarshal(payload, &st); err != nil {
			return nil, fmt.Errorf("line %d: payload is not a JSON statement: %v", n, err)
		}
		if st.Type != statementType {
			return nil, fmt.Errorf("line %d: statement type %q, want %q", n, st.Type, statementType)
		}
		if st.PredicateType != slsaProvenance {
			return nil, fmt.Errorf("line %d: predicate %q, want SLSA provenance %q", n, st.PredicateType, slsaProvenance)
		}
		for _, s := range st.Subject {
			if d := strings.ToLower(s.Digest["sha256"]); d != "" {
				out[d] = s.Name
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if lines == 0 {
		return nil, errors.New("the provenance file is empty")
	}
	return out, nil
}

func check(provenancePath, sumsPath string) error {
	sf, err := os.Open(sumsPath)
	if err != nil {
		return err
	}
	defer sf.Close()
	sums, err := readSums(sf)
	if err != nil {
		return err
	}
	pf, err := os.Open(provenancePath)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s does not exist: the release would ship without its provenance", provenancePath)
	}
	if err != nil {
		return err
	}
	defer pf.Close()
	signed, err := subjects(pf)
	if err != nil {
		return fmt.Errorf("%s: %w", provenancePath, err)
	}
	var missing []string
	for name, digest := range sums {
		if _, ok := signed[digest]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("%s has no provenance for %s", provenancePath, strings.Join(missing, ", "))
	}
	return nil
}

func run(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("provenancecheck", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	sums := flags.String("sums", "", "the release's SHA256SUMS (required)")
	if err := flags.Parse(args); err != nil || *sums == "" || flags.NArg() != 1 {
		return errors.New("usage: provenancecheck -sums SHA256SUMS <provenance.intoto.jsonl>")
	}
	if err := check(flags.Arg(0), *sums); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s covers every file in %s\n", flags.Arg(0), *sums)
	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "provenancecheck:", err)
		os.Exit(1)
	}
}
