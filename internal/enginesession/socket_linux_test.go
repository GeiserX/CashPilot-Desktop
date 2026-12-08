package enginesession

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/engineid"
)

// #15. A session on a held socket file reaches the engine that listened
// there when the Target was made, whatever takes the path after: another
// engine's socket renamed onto it, a link to another engine, or another
// engine bound at the path. Its Ref names the held file by fstat.
func TestHeldSocketPathSwap(t *testing.T) {
	for _, swap := range []string{"rename", "symlink", "rebind"} {
		t.Run(swap, func(t *testing.T) {
			dir := shortDir(t)
			pathA, pathB := filepath.Join(dir, "a.sock"), filepath.Join(dir, "b.sock")
			a, err := harness.NewDockerUnix(pathA)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			a.SetEngineID("engine-a", false)
			b, err := harness.NewDockerUnix(pathB)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			b.SetEngineID("engine-b", false)
			real, err := realPath(pathA)
			if err != nil {
				t.Fatal(err)
			}
			tg, err := SocketTarget(pathA)
			if err != nil {
				t.Fatal(err)
			}
			defer tg.Close()
			var st unix.Stat_t
			if err := unix.Stat(real, &st); err != nil {
				t.Fatal(err)
			}
			want := engineid.SocketID{Dev: uint64(st.Dev), Ino: st.Ino}
			if err := os.Rename(pathA, pathA+".old"); err != nil {
				t.Fatal(err)
			}
			switch swap {
			case "rename":
				err = os.Rename(pathB, pathA)
			case "symlink":
				err = os.Symlink(pathB, pathA)
			case "rebind":
				var c *harness.Docker
				c, err = harness.NewDockerUnix(pathA)
				if err == nil {
					defer c.Close()
					c.SetEngineID("engine-c", false)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			s := open(t, tg)
			if got := s.Ref(); got.Daemon != "engine-a" || got.Socket != want || got.Addr != "unix://"+real {
				t.Fatalf("ref %+v, want engine-a on %+v", got, want)
			}
			if n := b.Conns(); n != 0 {
				t.Fatalf("engine-b got %d connections", n)
			}
			if n := a.Conns(); n != 1 {
				t.Fatalf("engine-a got %d connections, want 1", n)
			}
		})
	}
}
