package runtime

import (
	"context"
	"fmt"

	"github.com/GeiserX/CashPilot-Desktop/internal/enginesession"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// The engine sessions of the host-copy list, its removals and the sweep's
// removal through the services (internal/enginesession). Each session is a
// client whose every request rides one connection, on which the engine's
// ID was read. Like every client dockerClient builds, it carries the Secure
// VM gate, bound to it before it is handed out. These two functions and
// dockerClient are the only places in the runtime that build a Docker
// client (TestOneDockerConstructor).

// ErrEngineChanged is an engine that is not the one a list read: the engine
// Desktop resolves moved to another address, another socket file is at the
// path, or the engine there gives another ID. Nothing but _ping and /info
// was sent to it.
var ErrEngineChanged = enginesession.ErrEngineChanged

// openSession opens a session on t with the Secure VM gate. Open sends only
// GET and HEAD requests, which the gate lets through, so the gate needs its
// client only once Open returns.
func openSession(ctx context.Context, t enginesession.Target) (*enginesession.Session, error) {
	g := &gate{}
	s, err := enginesession.Open(ctx, t, g.check)
	if err != nil {
		return nil, err
	}
	g.cli = s.Client()
	return s, nil
}

// openPinned is openSession for an act on the engine want names
// (enginesession.OpenPinned): another engine fails with ErrEngineChanged.
func openPinned(ctx context.Context, t enginesession.Target, want allow.EngineRef) (*enginesession.Session, error) {
	g := &gate{}
	s, err := enginesession.OpenPinned(ctx, t, want, g.check)
	if err != nil {
		return nil, err
	}
	g.cli = s.Client()
	return s, nil
}

// OpenEngine opens a session on the engine Desktop resolves now, pinned to
// the engine ref names, as a list read it. It fails with ErrEngineChanged,
// before anything but _ping and /info is sent, when the resolved engine is
// at another address than ref's (a unix socket compares after symlinks),
// when ref names nothing to check the engine by, or when the engine there
// is not ref's: another ID, or on a unix socket with no ID another socket
// file. The caller closes the session. The DockerProvider's bound view
// (On) acts on its client.
func OpenEngine(ctx context.Context, ref allow.EngineRef) (*enginesession.Session, error) {
	t, err := enginesession.ResolveTarget()
	if err != nil {
		t.Close()
		return nil, err
	}
	defer t.Close()
	if got := enginesession.Canonical(t.Host); got != ref.Addr {
		return nil, fmt.Errorf("%s, not %s: %w", got, ref.Addr, ErrEngineChanged)
	}
	return openPinned(ctx, t, ref)
}

// CanonicalEngine is addr with a unix socket's path absolute and after
// symlinks (enginesession.Canonical), as a list names its engine.
func CanonicalEngine(addr string) string { return enginesession.Canonical(addr) }

// ResolvedEngine is the address of the engine Desktop resolves now, as a
// host copy of that engine carries it in HostCopy.Addr: a unix socket's path
// after symlinks, or a tcp address with https:// as tcp://. It dials
// nothing.
func ResolvedEngine() (string, error) {
	t, err := enginesession.ResolveTarget()
	defer t.Close()
	if err != nil {
		return "", err
	}
	return t.Host, nil
}
