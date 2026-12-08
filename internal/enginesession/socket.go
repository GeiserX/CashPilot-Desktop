package enginesession

import (
	"context"
	"errors"
	"net"
	"sync"

	"github.com/GeiserX/CashPilot-Desktop/internal/engineid"
)

// heldSocket is a unix socket file held open (openSocket). On Linux every
// dial goes to that file through /proc/self/fd, whatever its path names
// later; elsewhere a dial goes to its path.
type heldSocket struct {
	id engineid.SocketID
	// connect dials the file once. close lets go of it.
	connect func(ctx context.Context) (net.Conn, error)
	close   func() error

	// mu keeps a dial and the close apart: once the file is let go, its fd
	// number may name another file, so no dial may use it after that.
	mu     sync.RWMutex
	closed bool
}

// dial makes one connection to the held file.
func (s *heldSocket) dial(ctx context.Context) (net.Conn, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil, errors.New("the socket file was let go")
	}
	return s.connect(ctx)
}

// Close lets go of the file. Connections made before keep working.
func (s *heldSocket) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.close()
}
