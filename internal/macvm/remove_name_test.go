// Remove takes a Unix file lock; on Windows the package only has to build.
//go:build !windows

package macvm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// When the install lock cannot be taken, Remove removes nothing and says so,
// under the product's name.
func TestRemoveWithoutTheLockRemovesNothingAndSaysWhy(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The parent of Root is below a regular file, so it cannot be made.
	d := &Daemon{P: Paths{Root: filepath.Join(file, "parent", "root")}}
	rep := d.Remove(context.Background(), RemoveRequest{})
	if len(rep.Removed) != 0 || len(rep.Left) != 1 ||
		!strings.HasPrefix(rep.Left[0], "CashPilotClub could not take the install lock, so it removed nothing: ") {
		t.Fatalf("Remove = %+v, want nothing removed and the lock refusal that names CashPilotClub", rep)
	}
}
