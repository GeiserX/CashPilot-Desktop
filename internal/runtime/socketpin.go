package runtime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// pinnedSocket is a unix socket file held open (openSocket). On Linux every
// dial goes to that file, whatever its path names later; elsewhere a dial
// goes to its path.
type pinnedSocket struct {
	id    allow.SocketID
	dial  func(ctx context.Context) (net.Conn, error)
	close func() error
}

// Close lets go of the file. A client of the socket keeps working only
// until then.
func (s *pinnedSocket) Close() error { return s.close() }

// client is a client of the engine at addr, the socket's own address, that
// sends each request through the socket. A request pinned to an engine
// (OnEngine) goes only while the socket is the file the ref names, and the
// engine on each connection is checked as the pin checks it (gate.dial).
func (s *pinnedSocket) client(addr string) (*client.Client, error) {
	if s == nil {
		return nil, errors.New(addr + ": the socket was not opened")
	}
	return dockerClient(dockerAt{host: addr, sock: s})
}

// openRef opens the socket file ref names (openSocket): its address must be
// a unix socket's path after symlinks, and the file there must be the one
// the list read, ref.Socket. A link, another socket file at the path, or a
// path that is no longer the real one fails with ErrEngineChanged before
// anything is sent. A ref with no socket fails the same way wherever this
// system names a socket file by its inode, so a unix engine whose socket
// was never read is never taken for the one at its path now. The engine's
// ID (ref.Daemon) is checked on each connection made through the file, by
// the pin (verify): an engine that bound the path after the list can get
// the inode of the file the list read, once that file is gone.
func openRef(ref allow.EngineRef) (*pinnedSocket, error) {
	path, ok := strings.CutPrefix(ref.Addr, "unix://")
	if !ok {
		return nil, fmt.Errorf("%s is no unix socket: %w", ref.Addr, ErrEngineChanged)
	}
	if CanonicalEngine(ref.Addr) != ref.Addr {
		return nil, fmt.Errorf("%s: %w", ref.Addr, ErrEngineChanged)
	}
	s, err := openSocket(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ref.Addr, err)
	}
	if s.id != ref.Socket {
		s.Close()
		return nil, fmt.Errorf("%s is another socket file than the one listed: %w", ref.Addr, ErrEngineChanged)
	}
	return s, nil
}
