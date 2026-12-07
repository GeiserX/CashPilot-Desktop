package runtime

import (
	"context"
	"errors"
	"net"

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
// sends each request through the socket.
func (s *pinnedSocket) client(addr string) (*client.Client, error) {
	if s == nil {
		return nil, errors.New(addr + ": the socket was not opened")
	}
	return dockerClient(dockerAt{host: addr, dial: func(ctx context.Context, _, _ string) (net.Conn, error) { return s.dial(ctx) }})
}
