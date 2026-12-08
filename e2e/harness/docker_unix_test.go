//go:build !windows

package harness

import (
	"os"
	"path/filepath"
	"testing"
)

// openFiles is the number of files this process holds open.
func openFiles(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		t.Skip("this system lists no /dev/fd:", err)
	}
	return len(entries)
}

// A fake on a unix socket holds only that socket: once it is closed, the
// process holds no more files than before it started. httptest opens a
// loopback listener for every server it makes, which the unix fake never
// serves on.
func TestDockerUnixHoldsOnlyItsSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "hx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	before := openFiles(t)
	d, err := NewDockerUnix(filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if after := openFiles(t); after != before {
		t.Fatalf("%d files open after the fake closed, %d before", after, before)
	}
}
