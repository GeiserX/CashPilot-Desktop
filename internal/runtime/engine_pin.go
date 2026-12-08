package runtime

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// The engine pin. A caller that read containers on one engine and acts on
// them through the provider puts that engine's address on the context with
// OnEngine. Every client dockerClient builds checks each request it sends
// under that context: a client of another engine, because DOCKER_HOST or
// the current context moved since, fails the request with ErrEngineChanged
// before it leaves this process. So a "no such container" under a pinned
// context always comes from the pinned engine. Addresses compare by
// CanonicalEngine, so another name of the same socket is the same engine.

type pinKey struct{}

// OnEngine is ctx pinned to the engine at addr, as cli.DaemonHost() and
// allow.HostCopy.Addr name it. An empty addr pins nothing.
func OnEngine(ctx context.Context, addr string) context.Context {
	if addr == "" {
		return ctx
	}
	return context.WithValue(ctx, pinKey{}, addr)
}

// pinned is the request hook of the pin. A client not bound yet has no
// engine to compare, and fails a pinned request too.
func (g *gate) pinned(req *http.Request) error {
	want, ok := req.Context().Value(pinKey{}).(string)
	if !ok {
		return nil
	}
	if g.cli == nil {
		return fmt.Errorf("%s: %w", want, ErrEngineChanged)
	}
	if got := g.cli.DaemonHost(); CanonicalEngine(got) != CanonicalEngine(want) {
		return fmt.Errorf("%s, not %s: %w", got, want, ErrEngineChanged)
	}
	return nil
}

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
