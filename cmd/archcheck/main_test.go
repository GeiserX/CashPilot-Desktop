package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// build compiles a tiny program for goos/goarch, so each check runs on a real
// file of every kind the release ships, on any host.
func build(t *testing.T, goos, goarch string) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "prog-"+goos+"-"+goarch)
	cmd := exec.Command("go", "build", "-o", out, src)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch, "GOFLAGS=", "GO111MODULE=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s/%s: %v\n%s", goos, goarch, err, b)
	}
	return out
}

func TestEachReleasedKindIsReadAsItsOwnTarget(t *testing.T) {
	targets := [][2]string{{"linux", "amd64"}, {"linux", "arm64"}, {"windows", "amd64"}, {"windows", "arm64"}}
	files := map[[2]string]string{}
	for _, tg := range targets {
		files[tg] = build(t, tg[0], tg[1])
	}
	for _, file := range targets {
		for _, want := range targets {
			err := check(files[file], want[0], want[1])
			if file == want && err != nil {
				t.Errorf("a %s/%s file was refused as %s/%s: %v", file[0], file[1], want[0], want[1], err)
			}
			if file != want && err == nil {
				t.Errorf("a %s/%s file passed as %s/%s", file[0], file[1], want[0], want[1])
			}
		}
	}
}

func TestAFileThatIsNoProgramIsRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(p, []byte("not a program\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, goos := range []string{"linux", "windows"} {
		if err := check(p, goos, "arm64"); err == nil {
			t.Errorf("a text file passed as %s/arm64", goos)
		}
	}
	if err := check(filepath.Join(t.TempDir(), "missing"), "linux", "arm64"); err == nil {
		t.Error("a missing file passed")
	}
}

func TestAnUnknownTargetIsRefused(t *testing.T) {
	f := build(t, "linux", "arm64")
	for _, tg := range [][2]string{{"darwin", "arm64"}, {"linux", "riscv64"}, {"windows", "386"}} {
		err := check(f, tg[0], tg[1])
		if err == nil || !strings.Contains(err.Error(), "knows no") {
			t.Errorf("%s/%s: want a refusal for a target it knows no machine for, got %v", tg[0], tg[1], err)
		}
	}
}

func TestRunChecksEveryFileAndFailsOnAny(t *testing.T) {
	good := build(t, "linux", "arm64")
	bad := build(t, "linux", "amd64")
	if err := run([]string{"-os", "linux", "-arch", "arm64", good}); err != nil {
		t.Fatalf("one right file: %v", err)
	}
	if err := run([]string{"-os", "linux", "-arch", "arm64", good, bad}); err == nil {
		t.Fatal("a wrong second file passed")
	}
	if err := run([]string{"-os", "linux", "-arch", "arm64"}); err == nil {
		t.Fatal("no file passed")
	}
}
