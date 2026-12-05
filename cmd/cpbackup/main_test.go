package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/statebackup"
)

func TestCommandWithoutArgsShowsUsage(t *testing.T) {
	const child = "CASHPILOT_TEST_CPBACKUP_CHILD"
	if os.Getenv(child) == "1" {
		os.Args = os.Args[:1]
		main()
		t.Fatal("cpbackup returned without exiting")
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestCommandWithoutArgsShowsUsage$")
	cmd.Env = append(os.Environ(), child+"=1")
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 || !bytes.Contains(out, []byte("usage: cpbackup decrypt FILE --out DIR | cpbackup keygen")) {
		t.Fatalf("cpbackup without arguments: %v, output %q", err, out)
	}
}

func writeWebBackupFixture(t *testing.T, dir string) (string, func(string) (string, error)) {
	t.Helper()
	raw, err := os.ReadFile("../../internal/statebackup/testdata/web_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Passphrase       string `json:"passphrase"`
		PassphraseBundle string `json:"passphrase_bundle"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	bundle, err := base64.StdEncoding.DecodeString(v.PassphraseBundle)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "b.cpbackup")
	if err := os.WriteFile(file, bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	return file, func(string) (string, error) { return v.Passphrase, nil }
}

// The command opens a backup the web app made and writes one tar per mount, and
// refuses to overwrite an earlier restore.
func TestDecryptWritesOneTarPerMount(t *testing.T) {
	dir := t.TempDir()
	file, secret := writeWebBackupFixture(t, dir)
	out := filepath.Join(dir, "out")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"decrypt", file, "--out", out}, &stdout, &stderr, secret, createArchive); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	for _, name := range []string{"identity.tar", "mysterium-node.tar"} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Errorf("%s not written: %v", name, err)
		}
	}
	if !strings.Contains(stdout.String(), "restores /var/lib/mysterium-node") {
		t.Errorf("stdout = %s", stdout.String())
	}

	if code := run([]string{"decrypt", file, "--out", out}, &stdout, &stderr, secret, createArchive); code == 0 {
		t.Fatal("a second decrypt overwrote the first")
	}
	wrong := func(string) (string, error) { return "not the passphrase", nil }
	if code := run([]string{"decrypt", file, "--out", filepath.Join(dir, "o2")}, &stdout, &stderr, wrong, createArchive); code == 0 {
		t.Fatal("a wrong passphrase decrypted")
	}

	mixed := filepath.Join(dir, "mixed")
	if err := os.Mkdir(mixed, 0o700); err != nil {
		t.Fatal(err)
	}
	previous := filepath.Join(mixed, "mysterium-node.tar")
	if err := os.WriteFile(previous, []byte("earlier archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"decrypt", file, "--out", mixed}, &stdout, &stderr, secret, createArchive); code == 0 {
		t.Fatal("the decrypt replaced an earlier archive")
	}
	if _, err := os.Stat(filepath.Join(mixed, "identity.tar")); !os.IsNotExist(err) {
		t.Fatalf("the failed decrypt left a partial archive set: %v", err)
	}
	if data, err := os.ReadFile(previous); err != nil || string(data) != "earlier archive" {
		t.Fatalf("the failed decrypt damaged the earlier archive: %q, %v", data, err)
	}
}

func TestDecryptReportsPrivateArchivePermissionFailure(t *testing.T) {
	dir := t.TempDir()
	file, secret := writeWebBackupFixture(t, dir)
	out := filepath.Join(dir, "out")
	create := func(path string) (*os.File, error) {
		if filepath.Base(path) == "mysterium-node.tar" {
			if _, err := os.Stat(filepath.Join(out, "identity.tar")); err != nil {
				t.Fatalf("the first archive must exist before the second is refused: %v", err)
			}
			return nil, &os.PathError{Op: "secure create", Path: path, Err: errArchivePermissions}
		}
		return createArchive(path)
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"decrypt", file, "--out", out}, &stdout, &stderr, secret, create); code != 1 {
		t.Fatalf("exit = %d, want 1: %s", code, stderr.String())
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "Choose an --out folder on a drive that supports Windows permissions") {
		t.Fatalf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
	entries, err := os.ReadDir(out)
	if err != nil || len(entries) != 0 {
		t.Fatalf("failed decrypt left archives behind: %v, %v", entries, err)
	}
}

func TestDecryptRejectsAnOversizedInput(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "oversized-*.cpbackup")
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(statebackup.MaxBundleBytes + 1); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	secret := func(string) (string, error) {
		t.Fatal("asked for a passphrase for an oversized file")
		return "", nil
	}
	var stdout, stderr bytes.Buffer
	output := filepath.Join(t.TempDir(), "decrypt")
	if code := run([]string{"decrypt", file.Name(), "--out", output}, &stdout, &stderr, secret, createArchive); code != 1 {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "larger than any backup") {
		t.Fatalf("wanted a file-size refusal, got %s", stderr.String())
	}
}
