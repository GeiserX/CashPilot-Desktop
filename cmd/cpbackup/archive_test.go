package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A new archive never replaces a file that is already there.
func TestCreateArchiveRefusesAnExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "identity.tar")
	if err := os.WriteFile(path, []byte("earlier archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := createArchive(path); err == nil {
		_ = f.Close()
		t.Fatal("createArchive opened a file that already exists")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "earlier archive" {
		t.Fatalf("the earlier archive changed: %q, %v", data, err)
	}
}
