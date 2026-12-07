package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// relinkLab is engine A with a copy of Desktop's, listed through its socket,
// and engine B with none, on another socket.
type relinkLab struct {
	sockA, sockB string
	a, b         *harness.Docker
	c            allow.HostCopy
}

func newRelinkLab(t *testing.T) *relinkLab {
	t.Helper()
	home := hostCopyEnv(t)
	l := &relinkLab{sockA: filepath.Join(home, "a", "docker.sock"), sockB: filepath.Join(home, "b", "docker.sock")}
	l.a, l.b = unixDocker(t, l.sockA), unixDocker(t, l.sockB)
	l.a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
	t.Setenv("DOCKER_HOST", "unix://"+l.sockA)
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Copies) != 1 || scan.Copies[0].Addr != "unix://"+l.sockA {
		t.Fatalf("copies %+v", scan.Copies)
	}
	l.c = scan.Copies[0]
	return l
}

// relink puts a link to B's socket at A's path, and keeps A listening on
// its moved socket.
func (l *relinkLab) relink() error {
	if err := os.Rename(l.sockA, l.sockA+".old"); err != nil {
		return err
	}
	return os.Symlink(l.sockB, l.sockA)
}

// A link to another engine that takes the socket's path after the remove
// checked it does not take the remove there: the remove goes to the socket
// file it checked, and removes the copy on the engine that listed it.
func TestRemoveHostCopyRelinkedAfterTheCheck(t *testing.T) {
	for _, engine := range []string{"", "address"} {
		t.Run("engine "+engine, func(t *testing.T) {
			l := newRelinkLab(t)
			c := l.c
			if engine != "" {
				c.Engine = c.Addr
			}
			beforeHostCopyRemove = func() {
				beforeHostCopyRemove = nil
				if err := l.relink(); err != nil {
					t.Error(err)
				}
			}
			t.Cleanup(func() { beforeHostCopyRemove = nil })
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := RemoveHostCopy(ctx, c); err != nil {
				t.Fatal(err)
			}
			if _, ok := l.a.Container(c.ID); ok {
				t.Fatal("the copy is still on the engine that listed it")
			}
			if got := deletes(l.b); len(got) != 0 {
				t.Fatalf("the engine the link names got %q", got)
			}
		})
	}
}

// While a link to another engine comes and goes at the socket's path, a
// remove that reports success has removed the copy on the engine that
// listed it, every time.
func TestRemoveHostCopyWhileTheSocketIsRelinked(t *testing.T) {
	l := newRelinkLab(t)
	stop, done := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var swapErr error
	go func() {
		defer close(done)
		link := l.sockA + ".link"
		for {
			select {
			case <-stop:
				return
			default:
			}
			err := os.Rename(l.sockA, l.sockA+".old")
			if err == nil {
				err = os.Symlink(l.sockB, link)
			}
			if err == nil {
				err = os.Rename(link, l.sockA)
			}
			if err == nil {
				err = os.Rename(l.sockA+".old", l.sockA)
			}
			if err != nil {
				mu.Lock()
				swapErr = err
				mu.Unlock()
				return
			}
		}
	}()
	defer func() {
		close(stop)
		<-done
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := l.c
	removed := 0
	for i := 0; i < 300 && removed < 20; i++ {
		err := RemoveHostCopy(ctx, c)
		if err != nil {
			continue
		}
		if _, ok := l.a.Container(c.ID); ok {
			t.Fatalf("attempt %d: the remove reported success and the copy is still there", i)
		}
		removed++
		c.ID = l.a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
	}
	mu.Lock()
	defer mu.Unlock()
	if swapErr != nil && !errors.Is(swapErr, os.ErrNotExist) {
		t.Fatal(swapErr)
	}
	if got := deletes(l.b); len(got) != 0 {
		t.Fatalf("the engine the link names got %q", got)
	}
}

// A link to another engine that takes a socket's path after the dial found
// an engine there does not take the list there: the list reads the socket
// file the dial reached, and its copies carry that file's address. The
// engine the link names is read under its own address, by a later path
// that resolves to it.
func TestHostCopyListRelinkedAfterTheDial(t *testing.T) {
	home := hostCopyEnv(t)
	resolved := harness.NewDocker()
	t.Cleanup(resolved.Close)
	t.Setenv("DOCKER_HOST", resolved.Host())
	sockA, sockB := filepath.Join(home, ".colima", "default", "docker.sock"), filepath.Join(home, "b", "docker.sock")
	a, b := unixDocker(t, sockA), unixDocker(t, sockB)
	a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
	b.Seed(harness.Container{Name: "cashpilot-repocket-2", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "exited"})
	afterSocketProbe = func() {
		afterSocketProbe = nil
		if err := os.Rename(sockA, sockA+".old"); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(sockB, sockA); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterSocketProbe = nil })
	scan, err := listHostCopies(t)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"unix://" + sockA + " cashpilot-repocket repocket running ours",
		"unix://" + sockB + " cashpilot-repocket-2 repocket exited ours",
	}
	if got := copyKeys(scan); !slices.Equal(got, want) {
		t.Fatalf("copies %q, want %q", got, want)
	}
}
