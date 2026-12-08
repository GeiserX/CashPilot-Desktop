package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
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
// listed it, every time. The test proves its own race: the swapping runs
// before the removes start and keeps running through them, and one remove
// made while the swapping waits with A's own socket at the path succeeds.
func TestRemoveHostCopyWhileTheSocketIsRelinked(t *testing.T) {
	l := newRelinkLab(t)
	stop, done := make(chan struct{}), make(chan struct{})
	// pause parks the swapping at the top of a cycle, where A's own socket
	// is at the path, until the channel it carries closes.
	pause := make(chan chan struct{})
	var swaps atomic.Int64
	var mu sync.Mutex
	var swapErr error
	go func() {
		defer close(done)
		link := l.sockA + ".link"
		for {
			select {
			case <-stop:
				return
			case release := <-pause:
				select {
				case <-release:
				case <-stop:
					return
				}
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
			swaps.Add(1)
		}
	}()
	defer func() {
		close(stop)
		<-done
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stopped := func(why string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		t.Fatalf("%s: swaps %d, error %v", why, swaps.Load(), swapErr)
	}
	for swaps.Load() < 1 {
		select {
		case <-done:
			stopped("the swapping stopped before it began")
		case <-ctx.Done():
			stopped("the swapping never began")
		case <-time.After(time.Millisecond):
		}
	}
	reseed := func() string {
		return l.a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
	}
	c := l.c
	// One remove while the swapping waits with A's socket at the path: it
	// must succeed, so a remove that always fails cannot pass this test.
	release := make(chan struct{})
	select {
	case pause <- release:
	case <-done:
		stopped("the swapping stopped before the checkpoint")
	case <-ctx.Done():
		stopped("the swapping never reached the checkpoint")
	}
	if err := RemoveHostCopy(ctx, c); err != nil {
		close(release)
		t.Fatalf("with A's own socket at the path: %v", err)
	}
	if _, ok := l.a.Container(c.ID); ok {
		close(release)
		t.Fatal("with A's own socket at the path, the copy is still there")
	}
	c.ID = reseed()
	close(release)
	before := swaps.Load()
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
		c.ID = reseed()
	}
	t.Logf("%d removes succeeded while the socket was relinked", removed)
	if swaps.Load() == before {
		stopped("no swap ran while the removes ran")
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

// A link to another engine that takes a socket's path after the session
// opened on an engine there does not take the list there: the list reads
// the engine on the session's connection, and its copies carry that
// socket's address. The engine the link names is read under its own
// address, by a later path that resolves to it.
func TestHostCopyListRelinkedAfterTheOpen(t *testing.T) {
	home := hostCopyEnv(t)
	resolved := harness.NewDocker()
	t.Cleanup(resolved.Close)
	t.Setenv("DOCKER_HOST", resolved.Host())
	sockA, sockB := filepath.Join(home, ".colima", "default", "docker.sock"), filepath.Join(home, "b", "docker.sock")
	a, b := unixDocker(t, sockA), unixDocker(t, sockB)
	a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "running"})
	b.Seed(harness.Container{Name: "cashpilot-repocket-2", Image: "repocket/repocket:2.6.0", Labels: desktopLabels, State: "exited"})
	afterEngineOpen = func() {
		afterEngineOpen = nil
		if err := os.Rename(sockA, sockA+".old"); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(sockB, sockA); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterEngineOpen = nil })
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
