package runtime

import (
	"errors"
	"fmt"
	"testing"

	cerrdefs "github.com/containerd/errdefs"
)

// Only a volume that no longer exists counts as removed. The Engine answers 404
// for a missing volume driver too, and then the volume's data is still on disk,
// so the user must hear that the delete failed.
func TestOnlyAMissingVolumeCountsAsRemoved(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"the volume is gone", fmt.Errorf("Error response from daemon: get cashpilot-data: no such volume: %w", cerrdefs.ErrNotFound), true},
		{"the driver is missing", fmt.Errorf("Error response from daemon: plugin \"rexray\" not found: %w", cerrdefs.ErrNotFound), false},
		{"another failure", errors.New("Error response from daemon: remove cashpilot-data: volume is in use"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := volumeGone(c.err); got != c.want {
				t.Fatalf("volumeGone(%q) = %v, want %v", c.err, got, c.want)
			}
		})
	}
}
