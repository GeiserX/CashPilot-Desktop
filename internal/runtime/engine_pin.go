package runtime

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// The engine pin. A caller that read containers on one engine and acts on
// them through the provider puts that engine on the context with OnEngine,
// as the list named it (allow.EngineRef). Every client dockerClient builds
// checks each request it sends under that context: a client of another
// engine, because DOCKER_HOST or the current context moved since, fails the
// request with ErrEngineChanged before it leaves this process. Addresses
// compare by CanonicalEngine, so another name of the same socket is the
// same engine. On a unix socket each connection is then made to the socket
// file the ref names (openRef): another socket file at the same path, such
// as another engine's bound there since the list, fails the dial with
// ErrEngineChanged. When the ref names the engine's ID, the engine there
// must give that ID on /info before the connection is used, so another
// engine whose socket file got the inode of the listed one fails too. So a "no such container" under a pinned context always
// comes from the pinned engine.

type pinKey struct{}

// OnEngine is ctx pinned to the engine ref names, as allow.HostCopy.Ref
// names it. A ref with no address pins nothing.
func OnEngine(ctx context.Context, ref allow.EngineRef) context.Context {
	if ref.Addr == "" {
		return ctx
	}
	return context.WithValue(ctx, pinKey{}, ref)
}

// pinned is the request hook of the pin. A client not bound yet has no
// engine to compare, and fails a pinned request too.
func (g *gate) pinned(req *http.Request) error {
	ref, ok := req.Context().Value(pinKey{}).(allow.EngineRef)
	if !ok {
		return nil
	}
	if g.cli == nil {
		return fmt.Errorf("%s: %w", ref.Addr, ErrEngineChanged)
	}
	got := g.cli.DaemonHost()
	if CanonicalEngine(got) != CanonicalEngine(ref.Addr) {
		return fmt.Errorf("%s, not %s: %w", got, ref.Addr, ErrEngineChanged)
	}
	if strings.HasPrefix(got, "unix://") && !g.unix {
		// A client of a socket that does not dial through the pin cannot
		// tell the socket file the ref names from another at its path.
		return fmt.Errorf("%s: %w", ref.Addr, ErrEngineChanged)
	}
	return nil
}

// unixDial is the option that makes the client of host, after WithHost,
// dial through g.dial when host is a unix socket, and none otherwise.
func (g *gate) unixDial(host string) []client.Opt {
	if !strings.HasPrefix(host, "unix://") {
		return nil
	}
	g.unix = true
	return []client.Opt{client.WithDialContext(g.dial)}
}

// dial makes each connection of a client of a unix socket. A request
// pinned to an engine (OnEngine) connects only to the socket file its ref
// names, opened and checked at that moment (openRef), and the file is let
// go once the connection is made. A ref that names the engine's ID also
// needs that ID on /info there first. net/http dials with the request's
// context, so every connection a pinned request opens is checked. Any other
// request dials the client's socket, as the client does by default.
func (g *gate) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if ref, ok := ctx.Value(pinKey{}).(allow.EngineRef); ok {
		s, err := openRef(ctx, ref)
		if err != nil {
			return nil, err
		}
		defer s.Close()
		return s.dial(ctx)
	}
	d := net.Dialer{Timeout: unixDialTimeout}
	if path, ok := strings.CutPrefix(g.cli.DaemonHost(), "unix://"); ok {
		return d.DialContext(ctx, "unix", path)
	}
	return d.DialContext(ctx, network, addr)
}

// unixDialTimeout is the bound the client puts on a dial of a unix socket.
const unixDialTimeout = 10 * time.Second

// CanonicalEngine is addr with a unix socket's path absolute and after
// symlinks (realPath), so the names of one socket name one engine:
// /var/run/docker.sock and /run/docker.sock where /var/run links to /run, a
// link to colima's socket and the socket itself, or a relative DOCKER_HOST
// and the absolute path. Any other address, and a path that does not
// resolve, stay as they are.
func CanonicalEngine(addr string) string {
	path, ok := strings.CutPrefix(addr, "unix://")
	if !ok || path == "" {
		return addr
	}
	real, err := realPath(path)
	if err != nil {
		return addr
	}
	return "unix://" + real
}

// realPath is path after symlinks, absolute. A relative path is read from
// the working directory after symlinks, so a ".." after a link to a folder
// is the folder above the one the link names, as a dial reads it.
func realPath(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.IsAbs(real) {
		return real, err
	}
	wd, err := os.Getwd()
	if err == nil {
		wd, err = filepath.EvalSymlinks(wd)
	}
	if err != nil {
		return "", err
	}
	return filepath.Join(wd, real), nil
}
