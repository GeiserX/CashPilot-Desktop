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
			"keygen", "--out DIR", "Example:", "decrypt worker.cpbackup --out restored",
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
