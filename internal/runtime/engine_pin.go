package runtime

import (
	"context"
	"fmt"
	"net/http"
)

// The engine pin. A caller that read containers on one engine and acts on
// them through the provider puts that engine's address on the context with
// OnEngine. Every client dockerClient builds checks each request it sends
// under that context: a client of another engine, because DOCKER_HOST or
// the current context moved since, fails the request with ErrEngineChanged
// before it leaves this process. So a "no such container" under a pinned
// context always comes from the pinned engine.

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
	if got := g.cli.DaemonHost(); got != want {
		return fmt.Errorf("%s, not %s: %w", got, want, ErrEngineChanged)
	}
	return nil
}
