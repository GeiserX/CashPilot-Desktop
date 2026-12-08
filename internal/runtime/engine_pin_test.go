package runtime

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// Every call of the removal path, under a context pinned to one engine,
// fails with ErrEngineChanged once DOCKER_HOST names another, and the other
// engine is never asked: the copies, a copy, the proxied copies, a proxied
// copy, the plan and the service itself. Unpinned, the same call reaches
// the engine DOCKER_HOST names, as before.
func TestEnginePinRefusesAnotherEngine(t *testing.T) {
	a := startHarnessDocker(t)
	a.SetEngineID("engine-a", false)
	b := harness.NewDocker()
	t.Cleanup(b.Close)
	b.SetEngineID("engine-b", false)
	t.Setenv("DOCKER_CONTEXT", "")
	addrA, err := ResolvedEngine()
	if err != nil {
		t.Fatal(err)
	}
	a.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running",
		Labels: map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: "repocket"}})
	t.Setenv("DOCKER_HOST", b.Host())
	p := NewDockerProvider()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pinned := OnEngine(ctx, allow.EngineRef{Addr: addrA, Daemon: "engine-a"})
	for name, call := range map[string]func(context.Context) error{
		"Copies":           func(ctx context.Context) error { _, err := p.Copies(ctx, "repocket"); return err },
		"RemoveCopy":       func(ctx context.Context) error { return p.RemoveCopy(ctx, "repocket", 2, 1) },
		"RemoveAllProxied": func(ctx context.Context) error { _, err := p.RemoveAllProxied(ctx, "repocket"); return err },
		"RemoveProxied":    func(ctx context.Context) error { _, err := p.RemoveProxied(ctx, "repocket", 1, 1); return err },
		"PlanRemoval": func(ctx context.Context) error {
			_, err := p.PlanRemoval(ctx, "repocket", map[string]string{})
			return err
		},
		"Remove": func(ctx context.Context) error {
			return p.Remove(ctx, "repocket", RemoveOptions{Critical: map[string]string{}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			b.ResetCalls()
			if err := call(pinned); !errors.Is(err, ErrEngineChanged) {
				t.Fatalf("pinned: %v, want the engine-changed refusal", err)
			}
			if calls := b.Calls(); len(calls) != 0 {
				t.Fatalf("the other engine was asked %q", calls)
			}
			_ = call(ctx)
			if len(b.Calls()) == 0 {
				t.Fatal("unpinned, the call never reached the engine DOCKER_HOST names")
			}
		})
	}
	if _, ok := a.Container("cashpilot-repocket"); !ok {
		t.Fatal("the pinned engine's container went")
	}
	// Pinned to the engine it runs on, the removal goes.
	t.Setenv("DOCKER_HOST", a.Host())
	if err := p.Remove(pinned, "repocket", RemoveOptions{Critical: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Container("cashpilot-repocket"); ok {
		t.Fatal("the container is still there")
	}
}

// tcpPinLab is a client of a fake engine over tcp that gives engine-a on
// /info, with one container on it, and that engine as a list names it.
type tcpPinLab struct {
	d   *harness.Docker
	id  string
	ref allow.EngineRef
	ctx context.Context
}

func newTCPPinLab(t *testing.T) *tcpPinLab {
	t.Helper()
	d := startHarnessDocker(t)
	t.Setenv("DOCKER_CONTEXT", "")
	d.SetEngineID("engine-a", false)
	addr, err := ResolvedEngine()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return &tcpPinLab{d: d, id: d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"}),
		ref: allow.EngineRef{Addr: addr, Daemon: "engine-a"}, ctx: ctx}
}

// remove is a pinned remove of the lab's container through cli.
func (l *tcpPinLab) remove(cli *client.Client, ref allow.EngineRef) error {
	_, err := cli.ContainerRemove(OnEngine(l.ctx, ref), l.id, client.ContainerRemoveOptions{Force: true})
	return err
}

// deleted reports a DELETE the fake was sent.
func (l *tcpPinLab) deleted() bool {
	return slices.ContainsFunc(l.d.Calls(), func(c string) bool { return strings.HasPrefix(c, "DELETE ") })
}

// Each connection a client of the pin opens over tcp, for a pinned request
// as for any other, is made by the dial the client's own transport makes
// for its host (clientDial). So a dial to an engine that does not answer
// gives up when any client's would, and no later.
func TestPinDialsThroughTheClientsOwnDial(t *testing.T) {
	l := newTCPPinLab(t)
	var mu sync.Mutex
	var dials []string
	saved := clientDial
	t.Cleanup(func() { clientDial = saved })
	clientDial = func(host string) (dialFunc, error) {
		dial, err := saved(host)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			mu.Lock()
			dials = append(dials, network+" "+addr)
			mu.Unlock()
			return dial(ctx, network, addr)
		}, nil
	}
	cli, err := dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	if _, err := cli.ContainerList(l.ctx, client.ContainerListOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	if err := l.remove(cli, l.ref); err != nil {
		t.Fatal(err)
	}
	want := "tcp " + strings.TrimPrefix(l.ref.Addr, "tcp://")
	mu.Lock()
	defer mu.Unlock()
	if len(dials) != 2 || l.d.Conns() != 2 || dials[0] != want || dials[1] != want {
		t.Fatalf("dials %q for %d connections, want one %q for each", dials, l.d.Conns(), want)
	}
}

// Over tcp only the ID the engine gives tells two engines at one address
// apart. A pinned request goes only once the engine gave the ref's ID on
// /info, on the connection the request then goes on. Another ID there, or a
// ref with no ID to check, fails with ErrEngineChanged and the engine is
// sent nothing but /info. With the ref's ID, /info and the remove share one
// connection.
func TestPinnedTCPRequestNeedsTheRecordedDaemonID(t *testing.T) {
	for name, ref := range map[string]func(l *tcpPinLab) allow.EngineRef{
		"another engine at the address": func(l *tcpPinLab) allow.EngineRef { l.d.SetEngineID("engine-b", false); return l.ref },
		"a ref with no ID":              func(l *tcpPinLab) allow.EngineRef { return allow.EngineRef{Addr: l.ref.Addr} },
	} {
		t.Run(name, func(t *testing.T) {
			l := newTCPPinLab(t)
			cli, err := dockerClient()
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()
			pin := ref(l)
			if err := l.remove(cli, pin); !errors.Is(err, ErrEngineChanged) {
				t.Fatalf("pinned to %+v: %v, want the engine-changed refusal", pin, err)
			}
			for _, c := range l.d.Calls() {
				if c != "GET /info" {
					t.Fatalf("the engine was asked %q", l.d.Calls())
				}
			}
			if _, ok := l.d.Container(l.id); !ok {
				t.Fatal("the container went")
			}
		})
	}
	t.Run("the engine the ref names", func(t *testing.T) {
		l := newTCPPinLab(t)
		cli, err := dockerClient()
		if err != nil {
			t.Fatal(err)
		}
		defer cli.Close()
		if err := l.remove(cli, l.ref); err != nil {
			t.Fatal(err)
		}
		if _, ok := l.d.Container(l.id); ok {
			t.Fatal("the container is still there")
		}
		if calls := l.d.Calls(); len(calls) == 0 || calls[0] != "GET /info" || !l.deleted() || l.d.Conns() != 1 {
			t.Fatalf("calls %q on %d connections, want /info first and all on one", calls, l.d.Conns())
		}
	})
}

// A pinned request never goes on a connection the client opened for
// another request: the pool's idle connection, from an unpinned list, was
// never checked. The pinned request opens its own and checks the engine
// there, so an engine that changed since the list is refused, and an
// engine that did not gets a second connection.
func TestPinnedRequestSkipsAnUncheckedIdleConnection(t *testing.T) {
	for name, then := range map[string]string{"another engine": "engine-b", "the same engine": "engine-a"} {
		t.Run(name, func(t *testing.T) {
			l := newTCPPinLab(t)
			cli, err := dockerClient()
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()
			if _, err := cli.ContainerList(l.ctx, client.ContainerListOptions{All: true}); err != nil {
				t.Fatal(err)
			}
			if n := l.d.Conns(); n != 1 {
				t.Fatalf("%d connections after the list", n)
			}
			l.d.SetEngineID(then, false)
			err = l.remove(cli, l.ref)
			if then != "engine-a" {
				if !errors.Is(err, ErrEngineChanged) || l.deleted() {
					t.Fatalf("pinned on a changed engine: %v, calls %q", err, l.d.Calls())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if n := l.d.Conns(); n != 2 {
				t.Fatalf("the pinned remove went on %d connections in all, want one of its own", n)
			}
		})
	}
}

// An engine that restarts on its listener closes the connections the pin
// checked. Each new one is checked again, so a pinned request after the
// restart reaches the engine only if it still gives the ref's ID. The
// first remove may still meet the closed connection and fail on it; the
// next opens a new one, which the check refuses.
func TestPinnedRequestChecksEachNewConnection(t *testing.T) {
	l := newTCPPinLab(t)
	cli, err := dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	if _, err := cli.ContainerInspect(OnEngine(l.ctx, l.ref), l.id, client.ContainerInspectOptions{}); err != nil {
		t.Fatal(err)
	}
	l.d.Restart("engine-b")
	l.d.ResetCalls()
	err = l.remove(cli, l.ref)
	if err != nil && !errors.Is(err, ErrEngineChanged) {
		err = l.remove(cli, l.ref)
	}
	if !errors.Is(err, ErrEngineChanged) {
		t.Fatalf("after a restart as another engine: %v, want the engine-changed refusal", err)
	}
	if l.deleted() {
		t.Fatalf("the restarted engine was asked %q", l.d.Calls())
	}
}
