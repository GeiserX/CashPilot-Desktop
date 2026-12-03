//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Outside Windows the archive keeps mode 0600.
func TestCreateArchiveIsOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.tar")
	f, err := createArchive(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("mode = %v, want 0600", mode)
	}
}
