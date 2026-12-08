package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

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

// openRef opens the socket file ref names (openSocket): its address must be
// a unix socket's path after symlinks, and the file there must be the one
// the list read, ref.Socket. A link, another socket file at the path, or a
// path that is no longer the real one fails with ErrEngineChanged before
// anything is sent. A ref with no socket fails the same way wherever this
// system names a socket file by its inode, so a unix engine whose socket
// was never read is never taken for the one at its path now. A ref that
// names the engine's ID (ref.Daemon) then reads /info once through the
// file it opened, and another ID there fails with ErrEngineChanged too: an
// engine that bound the path after the list can get the inode of the file
// the list read, once that file is gone. A read that fails fails openRef.
// /info is the only request sent before that check.
func openRef(ctx context.Context, ref allow.EngineRef) (*pinnedSocket, error) {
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
	if ref.Daemon == "" {
		return s, nil
	}
	id, err := s.daemonID(ctx)
	switch {
	case err != nil:
		s.Close()
		return nil, fmt.Errorf("%s: reading the engine's ID: %w", ref.Addr, err)
	case id != ref.Daemon:
		s.Close()
		return nil, fmt.Errorf("%s is engine %q, not %q: %w", ref.Addr, id, ref.Daemon, ErrEngineChanged)
	}
	return s, nil
}

// pinInfoTimeout bounds the read of /info that checks a pinned engine's ID.
const pinInfoTimeout = 5 * time.Second

// daemonID is the ID the engine on s gives on /info, read on a connection of
// its own that is closed after it.
func (s *pinnedSocket) daemonID(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, pinInfoTimeout)
	defer cancel()
	conn, err := s.dial(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/info", nil)
	if err != nil {
		return "", err
	}
	req.Close = true
	if err := req.Write(conn); err != nil {
		return "", err
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("/info answered %s", res.Status)
	}
	var info struct{ ID string }
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&info); err != nil {
		return "", err
	}
	return info.ID, nil
}
