package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func noSecret(t *testing.T) func(string) (string, error) {
	return func(string) (string, error) {
		t.Fatal("asked for a secret")
		return "", nil
	}
}

// Asking for help is not an error: the full help goes to stdout and the exit is 0.
func TestHelpPrintsTheFullUsageOnStdout(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"-help"}, {"help"}, {"decrypt", "--help"}, {"decrypt", "-h"}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr, noSecret(t), createArchive); code != 0 {
			t.Errorf("%q: exit %d, want 0 (stderr %q)", args, code, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Errorf("%q: stderr %q, want empty", args, stderr.String())
		}
		for _, want := range []string{
			"usage: cpbackup decrypt FILE --out DIR | cpbackup keygen",
			"keygen", "--out DIR", "Example:", "decrypt ../worker.cpbackup --out restored",
			"git clone --branch", "go run ./cmd/cpbackup", "docs/backup.md",
		} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("%q: help lacks %q:\n%s", args, want, stdout.String())
			}
		}
	}
}

// A wrong command line names what is wrong before the usage, on stderr, exit 2.
func TestUsageErrorsSayWhatIsWrong(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"decrpyt", "file", "--out", "dir"}, `error: unknown command "decrpyt"`},
		{[]string{"decrypt", "file"}, "error: --out is required: name the folder for the tar files"},
		{[]string{"decrypt", "--out", "dir"}, "error: decrypt needs the backup FILE"},
		{[]string{"decrypt", "file", "--outt", "dir"}, "error: flag provided but not defined: -outt"},
		{[]string{"decrypt", "file", "extra", "--out", "dir"}, `error: unexpected argument "extra"`},
	}
	for _, c := range cases {
		var stdout, stderr bytes.Buffer
		if code := run(c.args, &stdout, &stderr, noSecret(t), createArchive); code != 2 {
			t.Errorf("%q: exit %d, want 2", c.args, code)
		}
		if stdout.Len() != 0 {
			t.Errorf("%q: stdout %q, want empty", c.args, stdout.String())
		}
		got := stderr.String()
		if !strings.HasPrefix(got, c.want+"\n") {
			t.Errorf("%q: stderr starts %q, want %q first", c.args, got, c.want)
		}
		if !strings.Contains(got, "usage: cpbackup decrypt FILE --out DIR | cpbackup keygen") || !strings.Contains(got, "cpbackup help") {
			t.Errorf("%q: stderr %q lacks the usage line or the pointer to help", c.args, got)
		}
	}
}

// `go run …/cmd/cpbackup@latest` resolves to v1.7.0 and `@v2.x` is refused, because
// the module path has no /v2. Every install line must use a release checkout instead.
func TestNoInstallLineUsesAModuleVersion(t *testing.T) {
	files := []string{"main.go"}
	docs, err := filepath.Glob("../../docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, docs...)
	files = append(files, "../../README.md")
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte("cmd/cpbackup@")) {
			t.Errorf("%s runs cpbackup at a module version; use a checkout of the release (docs/backup.md)", f)
		}
	}
	var stdout, stderr bytes.Buffer
	run([]string{"help"}, &stdout, &stderr, noSecret(t), createArchive)
	if strings.Contains(stdout.String(), "cmd/cpbackup@") {
		t.Errorf("help runs cpbackup at a module version:\n%s", stdout.String())
	}
}

// The help's release-checkout example runs as written: the backup sits in the folder
// where the user ran git clone, and the decrypt line runs inside the clone after cd.
func TestHelpCheckoutExampleFindsTheBackupAfterCd(t *testing.T) {
	var help, stderr bytes.Buffer
	run([]string{"help"}, &help, &stderr, noSecret(t), createArchive)
	var cloneDir string
	var decryptArgs []string
	for _, line := range strings.Split(help.String(), "\n") {
		fields := strings.Fields(line)
		switch {
		case len(fields) == 2 && fields[0] == "cd":
			cloneDir = fields[1]
		case len(fields) > 3 && fields[0] == "go" && fields[1] == "run" && fields[2] == "./cmd/cpbackup" && fields[3] == "decrypt":
			decryptArgs = fields[3:]
		}
	}
	if cloneDir == "" || len(decryptArgs) == 0 {
		t.Fatalf("help has no cd and decrypt lines in its checkout example:\n%s", help.String())
	}
	if !strings.Contains(help.String(), "where you run git clone") {
		t.Errorf("help does not say where to put the backup file:\n%s", help.String())
	}

	// The folder where git clone ran, holding the backup and, after the clone, the checkout.
	parent := t.TempDir()
	fixture, secret := writeWebBackupFixture(t, t.TempDir())
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "worker.cpbackup"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(parent, cloneDir), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(parent, cloneDir))

	var stdout bytes.Buffer
	stderr.Reset()
	if code := run(decryptArgs, &stdout, &stderr, secret, createArchive); code != 0 {
		t.Fatalf("help example %q from inside the clone: exit %d, stderr %q", decryptArgs, code, stderr.String())
	}
}

// keygen takes no arguments: help is help, anything else is a usage error, and
// neither makes a key.
func TestKeygenArguments(t *testing.T) {
	for _, args := range [][]string{{"keygen", "--help"}, {"keygen", "-h"}} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr, noSecret(t), createArchive); code != 0 {
			t.Errorf("%q: exit %d, want 0 (stderr %q)", args, code, stderr.String())
		}
		if stdout.String() != helpText || stderr.Len() != 0 {
			t.Errorf("%q: stdout %q stderr %q, want only the help on stdout", args, stdout.String(), stderr.String())
		}
	}
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"keygen", "--oops"}, `error: keygen takes no arguments, got "--oops"`},
		{[]string{"keygen", "extra"}, `error: keygen takes no arguments, got "extra"`},
		{[]string{"keygen", "--"}, `error: keygen takes no arguments, got "--"`},
		{[]string{"keygen", "--help=bogus"}, `error: keygen takes no arguments, got "--help=bogus"`},
		{[]string{"keygen", "--help", "extra"}, `error: keygen takes no arguments, got "--help"`},
		{[]string{"keygen", "-h", "-h"}, `error: keygen takes no arguments, got "-h"`},
	}
	for _, c := range cases {
		var stdout, stderr bytes.Buffer
		if code := run(c.args, &stdout, &stderr, noSecret(t), createArchive); code != 2 {
			t.Errorf("%q: exit %d, want 2", c.args, code)
		}
		if stdout.Len() != 0 {
			t.Errorf("%q: made a key or wrote stdout: %q", c.args, stdout.String())
		}
		if got := stderr.String(); !strings.HasPrefix(got, c.want+"\n") || !strings.Contains(got, usageLine) {
			t.Errorf("%q: stderr %q, want %q then the usage line", c.args, got, c.want)
		}
	}
}
