package enginesession

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/dockerhost"
	"github.com/GeiserX/CashPilot-Desktop/internal/engineid"
)

// A session reads the engine's ID twice on its one connection and names
// the engine by its address, the socket file it dialled on a unix socket,
// and that ID. The request hook runs on every request.
func TestOpenReadsTheEngine(t *testing.T) {
	for _, e := range engines {
		t.Run(e.name, func(t *testing.T) {
			d, tg := e.open(t, "engine-a")
			var hooked []string
			var mu sync.Mutex
			hook := func(r *http.Request) error {
				mu.Lock()
				defer mu.Unlock()
				hooked = append(hooked, r.Method+" "+r.URL.Path)
				return nil
			}
			s, err := Open(testCtx(t), tg, hook)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			want := engineid.Ref{Addr: tg.Host, Socket: tg.Socket(), Daemon: "engine-a"}
			if s.Ref() != want {
				t.Fatalf("ref %+v, want %+v", s.Ref(), want)
			}
			if (e.name == "unix") != (want.Socket != engineid.SocketID{}) {
				t.Fatalf("socket %+v on %s", want.Socket, e.name)
			}
			sameCalls(t, d, openCalls...)
			if len(hooked) != len(openCalls) {
				t.Fatalf("the hook saw %q", hooked)
			}
			if _, err := Open(testCtx(t), tg, nil); err == nil {
				t.Fatal("a session opened with no request hook")
			}
		})
	}
}

// #2. The SDK builds every request: under a base path every request,
// /info included, goes to /docker/..., and the root's /info, which names
// another engine, is never read. The Host header is the engine's address
// over tcp and the SDK's dummy host on a unix socket.
func TestBasePathAndHost(t *testing.T) {
	cleanEnv(t)
	d := harness.NewDocker()
	defer d.Close()
	d.SetEngineID("engine-a", false)
	d.SetBasePath("/docker")
	id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
	t.Setenv("DOCKER_HOST", d.Host()+"/docker/")
	tg, err := ResolveTarget()
	if err != nil {
		t.Fatal(err)
	}
	if want := d.Host() + "/docker"; tg.Host != want {
		t.Fatalf("host %s, want %s", tg.Host, want)
	}
	s := open(t, tg)
	if s.Ref().Daemon != "engine-a" {
		t.Fatalf("the session read engine %q", s.Ref().Daemon)
	}
	ctx := testCtx(t)
	if _, err := s.Client().ContainerList(ctx, client.ContainerListOptions{All: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Client().ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	for _, c := range d.Calls() {
		if strings.HasPrefix(c, "OUTSIDE") {
			t.Fatalf("a request outside the base path: %q", d.Calls())
		}
	}
	addr := strings.TrimPrefix(d.Host(), "tcp://")
	for _, h := range d.Hosts() {
		if h != addr {
			t.Fatalf("Host headers %q, want %s", d.Hosts(), addr)
		}
	}
	t.Run("unix", func(t *testing.T) {
		u, tu := unixEngine(t, "engine-u")
		open(t, tu)
		for _, h := range u.Hosts() {
			if h != client.DummyHost {
				t.Fatalf("Host headers on a unix socket %q", u.Hosts())
			}
		}
	})
}

// #3. Ping, both reads of /info, a list, an inspect, a stop, a remove and
// eight lists at once all ride one connection.
func TestOneConnection(t *testing.T) {
	for _, e := range engines {
		t.Run(e.name, func(t *testing.T) {
			d, tg := e.open(t, "engine-a")
			id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
			s := open(t, tg)
			cli, ctx := s.Client(), testCtx(t)
			if _, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{}); err != nil {
				t.Fatal(err)
			}
			if _, err := cli.ContainerStop(ctx, id, client.ContainerStopOptions{}); err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			errs := make(chan error, 8)
			for range 8 {
				wg.Go(func() {
					_, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true})
					errs <- err
				})
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil {
					t.Fatalf("a concurrent list: %v", err)
				}
			}
			if _, err := cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true}); err != nil {
				t.Fatal(err)
			}
			if n := d.Conns(); n != 1 {
				t.Fatalf("%d connections, want 1", n)
			}
			if _, ok := d.Container(id); ok {
				t.Fatal("the container is still there")
			}
		})
	}
}

// #4. A client whose options set up the session's transport with a dial of
// their own (WithHost after WithHTTPClient) fails Open with ErrLost: at
// most the ping reaches the engine, and /info never does.
func TestOptionOrderFailsClosed(t *testing.T) {
	saved := clientOptions
	t.Cleanup(func() { clientOptions = saved })
	clientOptions = func(host string, hc *http.Client, hook client.RequestHook, version string) []client.Opt {
		return []client.Opt{client.WithHTTPClient(hc), client.WithHost(host), client.WithHTTPRequestHook(hook), client.WithAPIVersion(version)}
	}
	for _, e := range engines[:2] {
		t.Run(e.name, func(t *testing.T) {
			d, tg := e.open(t, "engine-a")
			s, err := Open(testCtx(t), tg, pass)
			if !errors.Is(err, ErrLost) {
				if s != nil {
					s.Close()
				}
				t.Fatalf("Open: %v, want ErrLost", err)
			}
			calls := d.Calls()
			if len(calls) > 1 || slices.Contains(calls, "GET /info") {
				t.Fatalf("calls %q, want at most the ping", calls)
			}
		})
	}
}

// #5. A session whose connection is gone fails every later request with
// ErrLost, which is no "not found" and no net.Error, and dials nothing:
// the engine closing after an answer, the engine dropping its connections,
// the engine closing the connection a request went out on, and a request
// cancelled while the engine answers.
func TestLostConnFailsClosed(t *testing.T) {
	var ne net.Error
	if errors.As(ErrLost, &ne) || cerrdefs.IsNotFound(ErrLost) {
		t.Fatal("ErrLost reads as a net.Error or a not found")
	}
	for _, e := range engines {
		for _, c := range []struct {
			name string
			lose func(t *testing.T, d *harness.Docker, cli *client.Client)
		}{
			{"the engine closes after the list", func(t *testing.T, d *harness.Docker, cli *client.Client) {
				d.CloseAfter("GET /containers/json")
				if _, err := cli.ContainerList(testCtx(t), client.ContainerListOptions{All: true}); err != nil {
					t.Fatal(err)
				}
			}},
			{"the engine drops its connections", func(t *testing.T, d *harness.Docker, cli *client.Client) {
				d.CloseClientConnections()
				seeClose()
			}},
			{"the engine drops a request unanswered", func(t *testing.T, d *harness.Docker, cli *client.Client) {
				// The remove goes out on the open connection and the engine
				// closes it instead of answering.
				d.SetDown(true)
			}},
			{"a request cancelled mid-answer", func(t *testing.T, d *harness.Docker, cli *client.Client) {
				ctx, cancel := context.WithCancel(context.Background())
				release := make(chan struct{})
				d.BeforeCall("GET /containers/json", func() {
					cancel()
					<-release
				})
				_, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true})
				close(release)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("the cancelled list: %v", err)
				}
			}},
		} {
			t.Run(e.name+"/"+c.name, func(t *testing.T) {
				d, tg := e.open(t, "engine-a")
				id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
				s := open(t, tg)
				c.lose(t, d, s.Client())
				_, err := s.Client().ContainerRemove(testCtx(t), id, client.ContainerRemoveOptions{Force: true})
				switch {
				case !errors.Is(err, ErrLost):
					t.Fatalf("remove after the loss: %v, want ErrLost", err)
				case cerrdefs.IsNotFound(err):
					t.Fatalf("remove after the loss reads as not found: %v", err)
				}
				if n := d.Conns(); n != 1 {
					t.Fatalf("%d connections, want 1", n)
				}
				if got := deletes(d); len(got) != 0 {
					t.Fatalf("the engine got %q", got)
				}
				if _, ok := d.Container(id); !ok {
					t.Fatal("the container went")
				}
			})
		}
	}
}

// #6. An engine that restarts as another one on the same listener mid
// session gets nothing from it: the next request fails with ErrLost.
func TestDaemonSwapMidSession(t *testing.T) {
	for _, e := range engines {
		t.Run(e.name, func(t *testing.T) {
			d, tg := e.open(t, "engine-a")
			id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
			s := open(t, tg)
			ctx := testCtx(t)
			if _, err := s.Client().ContainerList(ctx, client.ContainerListOptions{All: true}); err != nil {
				t.Fatal(err)
			}
			d.Restart("engine-b")
			seeClose()
			d.ResetCalls()
			if _, err := s.Client().ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true}); !errors.Is(err, ErrLost) {
				t.Fatalf("remove after the restart: %v, want ErrLost", err)
			}
			sameCalls(t, d)
			if _, ok := d.Container(id); !ok {
				t.Fatal("the container went")
			}
		})
	}
}

// #7. A hijacked stream (attach, exec attach) never dials: the SDK's hijack
// dial is the session's own, which has no connection to give.
func TestHijackNeverDials(t *testing.T) {
	for _, e := range engines {
		t.Run(e.name, func(t *testing.T) {
			d, tg := e.open(t, "engine-a")
			id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
			s := open(t, tg)
			d.ResetCalls()
			ctx := testCtx(t)
			if _, err := s.Client().ContainerAttach(ctx, id, client.ContainerAttachOptions{Stream: true, Stdout: true}); !errors.Is(err, ErrLost) {
				t.Fatalf("attach: %v, want ErrLost", err)
			}
			if _, err := s.Client().ExecAttach(ctx, "exec-1", client.ExecAttachOptions{}); !errors.Is(err, ErrLost) {
				t.Fatalf("exec attach: %v, want ErrLost", err)
			}
			if n := d.Conns(); n != 1 {
				t.Fatalf("%d connections, want 1", n)
			}
			sameCalls(t, d)
		})
	}
}

// #10. An engine that refuses /info (401, 403, 404) gives no ID: on a unix
// socket its socket file still names it, over tcp nothing does, and the
// session still lists. Any other failed read, or one that takes too long,
// fails Open.
func TestRefusedInfo(t *testing.T) {
	for _, e := range engines[:2] {
		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
			t.Run(fmt.Sprintf("%s/%d", e.name, status), func(t *testing.T) {
				d, tg := e.open(t, "engine-a")
				d.FailInfoWith(status)
				s := open(t, tg)
				if s.Ref().Daemon != "" {
					t.Fatalf("an ID from a refused /info: %q", s.Ref().Daemon)
				}
				if got, want := s.Ref().Verifiable(), e.name == "unix"; got != want {
					t.Fatalf("Verifiable = %v, want %v", got, want)
				}
				if _, err := s.Client().ContainerList(testCtx(t), client.ContainerListOptions{All: true}); err != nil {
					t.Fatal(err)
				}
				if n := d.Conns(); n != 1 {
					t.Fatalf("%d connections, want 1", n)
				}
			})
		}
		t.Run(e.name+"/500", func(t *testing.T) {
			d, tg := e.open(t, "engine-a")
			d.FailInfoWith(http.StatusInternalServerError)
			if s, err := Open(testCtx(t), tg, pass); err == nil {
				s.Close()
				t.Fatal("a session opened on an engine whose /info failed")
			}
		})
		t.Run(e.name+"/slow", func(t *testing.T) {
			saved := infoTimeout
			infoTimeout = 200 * time.Millisecond
			t.Cleanup(func() { infoTimeout = saved })
			d, tg := e.open(t, "engine-a")
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			d.BeforeCall("GET /info", func() { <-release })
			if s, err := Open(testCtx(t), tg, pass); err == nil {
				s.Close()
				t.Fatal("a session opened on an engine whose /info never answered")
			}
		})
	}
}

// #10 (D9). An engine that closes the connection after it refused /info
// gets one replacement connection, dialled the same way, with a ping and
// never /info on it. A second loss is final.
func TestRefusedInfoThenClosed(t *testing.T) {
	for _, e := range engines[:2] {
		t.Run(e.name, func(t *testing.T) {
			d, tg := e.open(t, "engine-a")
			id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
			d.FailInfo(true)
			d.CloseAfter("GET /info")
			s := open(t, tg)
			if s.Ref().Daemon != "" {
				t.Fatalf("an ID from a refused /info: %q", s.Ref().Daemon)
			}
			ctx := testCtx(t)
			if _, err := s.Client().ContainerList(ctx, client.ContainerListOptions{All: true}); err != nil {
				t.Fatal(err)
			}
			sameCalls(t, d, "HEAD /_ping", "GET /info", "HEAD /_ping", "GET /containers/json")
			if n := d.Conns(); n != 2 {
				t.Fatalf("%d connections, want 2", n)
			}
			d.CloseAfter("GET /containers/json")
			if _, err := s.Client().ContainerList(ctx, client.ContainerListOptions{All: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Client().ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true}); !errors.Is(err, ErrLost) {
				t.Fatalf("remove after a second loss: %v, want ErrLost", err)
			}
			if n := d.Conns(); n != 2 {
				t.Fatalf("%d connections after a second loss, want 2", n)
			}
		})
	}
}

// #11. Podman's compat API gives a new ID on each read, which names
// nothing: the session's ID is "".
func TestPodmanPerReadID(t *testing.T) {
	for _, e := range engines[:2] {
		t.Run(e.name, func(t *testing.T) {
			d, tg := e.open(t, "")
			d.SetEngineID("podman", true)
			if s := open(t, tg); s.Ref().Daemon != "" {
				t.Fatalf("a per-read ID was kept: %q", s.Ref().Daemon)
			}
		})
	}
}

// #12. A Target with no address is an error, never the default socket: an
// engine listening there gets no connection.
func TestEmptyTargetIsError(t *testing.T) {
	emptyIsError := func(t *testing.T) {
		t.Helper()
		if s, err := Open(testCtx(t), Target{}, pass); !errors.Is(err, ErrNoTarget) {
			if s != nil {
				s.Close()
			}
			t.Fatalf("Open(Target{}): %v, want ErrNoTarget", err)
		}
		if _, err := SocketTarget(""); !errors.Is(err, ErrNoTarget) {
			t.Fatalf("SocketTarget(\"\"): %v, want ErrNoTarget", err)
		}
	}
	emptyIsError(t)
	t.Run("an engine at the default socket", func(t *testing.T) {
		d, _ := unixEngine(t, "engine-a")
		saved := dockerhost.DefaultSocket
		dockerhost.DefaultSocket = strings.TrimPrefix(d.Host(), "unix://")
		t.Cleanup(func() { dockerhost.DefaultSocket = saved })
		emptyIsError(t)
		if _, err := Open(testCtx(t), Target{Host: d.Host()}, pass); !errors.Is(err, ErrNoTarget) {
			t.Fatalf("a unix Target with no held socket: %v, want ErrNoTarget", err)
		}
		if n := d.Conns(); n != 0 {
			t.Fatalf("%d connections, want 0", n)
		}
	})
}

// OpenPinned refuses an engine that is not the one it was pinned to, before
// anything but _ping and /info reaches it: another ID, another socket file
// for an engine with no ID, another address, and a ref that names nothing.
// The engine it was pinned to opens.
func TestOpenPinnedRefusals(t *testing.T) {
	for _, e := range engines {
		t.Run("the same engine/"+e.name, func(t *testing.T) {
			_, tg := e.open(t, "engine-a")
			s, err := OpenPinned(testCtx(t), tg, engineid.Ref{Addr: tg.Host, Socket: tg.Socket(), Daemon: "engine-a"}, pass)
			if err != nil {
				t.Fatal(err)
			}
			s.Close()
		})
		t.Run("another ID/"+e.name, func(t *testing.T) {
			d, tg := e.open(t, "engine-b")
			if _, err := OpenPinned(testCtx(t), tg, engineid.Ref{Addr: tg.Host, Socket: tg.Socket(), Daemon: "engine-a"}, pass); !errors.Is(err, ErrEngineChanged) {
				t.Fatalf("%v, want ErrEngineChanged", err)
			}
			sameCalls(t, d, openCalls...)
		})
	}
	t.Run("no ID now", func(t *testing.T) {
		d, tg := unixEngine(t, "engine-a")
		d.FailInfo(true)
		if _, err := OpenPinned(testCtx(t), tg, engineid.Ref{Addr: tg.Host, Socket: tg.Socket(), Daemon: "engine-a"}, pass); !errors.Is(err, ErrEngineChanged) {
			t.Fatalf("%v, want ErrEngineChanged", err)
		}
		sameCalls(t, d, "HEAD /_ping", "GET /info", "HEAD /_ping")
	})
	t.Run("another socket file", func(t *testing.T) {
		d, tg := unixEngine(t, "")
		other := tg.Socket()
		other.Ino++
		if _, err := OpenPinned(testCtx(t), tg, engineid.Ref{Addr: tg.Host, Socket: other}, pass); !errors.Is(err, ErrEngineChanged) {
			t.Fatalf("%v, want ErrEngineChanged", err)
		}
		if n := d.Conns(); n != 0 {
			t.Fatalf("%d connections, want 0", n)
		}
		s, err := OpenPinned(testCtx(t), tg, engineid.Ref{Addr: tg.Host, Socket: tg.Socket()}, pass)
		if err != nil {
			t.Fatalf("its own socket file: %v", err)
		}
		s.Close()
	})
	for _, e := range engines {
		t.Run("another address/"+e.name, func(t *testing.T) {
			d, tg := e.open(t, "engine-a")
			if _, err := OpenPinned(testCtx(t), tg, engineid.Ref{Addr: tg.Host + "0", Socket: tg.Socket(), Daemon: "engine-a"}, pass); !errors.Is(err, ErrEngineChanged) {
				t.Fatalf("%v, want ErrEngineChanged", err)
			}
			if n := d.Conns(); n != 0 {
				t.Fatalf("%d connections, want 0", n)
			}
		})
	}
	t.Run("nothing to check", func(t *testing.T) {
		d, tg := tcpEngine(t, "")
		if _, err := OpenPinned(testCtx(t), tg, engineid.Ref{Addr: tg.Host}, pass); !errors.Is(err, ErrEngineChanged) {
			t.Fatalf("%v, want ErrEngineChanged", err)
		}
		if n := d.Conns(); n != 0 {
			t.Fatalf("%d connections, want 0", n)
		}
	})
}

// A slow return from Conn.Write (past net/http's 50ms
// maxWriteWaitBeforeConnReuse) must not let readLoop drop a healthy
// connection before writeLoop reports the write: Open and subsequent
// requests still ride that one connection.
func TestSlowWriteReturnKeepsSessionConnection(t *testing.T) {
	d, tg := tcpEngine(t, "engine-a")
	dialer := &net.Dialer{}
	slowDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dialer.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &slowWriteReturnConn{Conn: conn, delay: 80 * time.Millisecond}, nil
	}
	s, err := Open(testCtx(t), tg, pass, WithDial(slowDial))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	if s.Ref().Daemon != "engine-a" {
		t.Fatalf("daemon %q, want engine-a", s.Ref().Daemon)
	}
	if _, err := s.Client().ContainerList(testCtx(t), client.ContainerListOptions{All: true}); err != nil {
		t.Fatalf("ContainerList: %v", err)
	}
	if n := d.Conns(); n != 1 {
		t.Fatalf("%d connections, want 1", n)
	}
}

// slowWriteReturnConn pauses after the underlying Write returns, emulating
// a goroutine preempted on syscall exit under load while the peer has
// already answered on loopback.
type slowWriteReturnConn struct {
	net.Conn
	delay time.Duration
}

func (c *slowWriteReturnConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if err == nil {
		time.Sleep(c.delay)
	}
	return n, err
}

// seeClose lets the client see that the engine closed its connection, so
// the next request asks the transport for a new one. Without it the request
// may go out on the closed connection first, which fails with ErrLost too,
// but then proves nothing about the dial.
func seeClose() { time.Sleep(100 * time.Millisecond) }
