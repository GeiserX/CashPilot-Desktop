package runtime

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/docker/go-connections/sockets"
	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// The engine pin. A caller that read containers on one engine and acts on
// them through the provider puts that engine on the context with OnEngine,
// as the list named it (allow.EngineRef). Every client dockerClient builds
// checks each request it sends under that context. A client of another
// engine, because DOCKER_HOST or the current context moved since, fails
// the request with ErrEngineChanged before it leaves this process.
// Addresses compare by CanonicalEngine, so another name of the same socket
// is the same engine. Then the engine is checked on the connection that
// carries the request, unix socket and tcp alike, with or without TLS. Each
// connection a pinned request opens is checked when it is made (gate.dial):
// on a unix socket it goes only to the socket file the ref names (openRef),
// and when the ref names the engine's ID, the engine must give that ID on
// /info on that same connection before anything else is sent on it
// (verify). A pinned request goes only on a connection checked for its
// ref: on one the client opened for another request, pinned elsewhere or
// not at all, its try fails with nothing written. When that connection was
// an idle one, net/http tries again on a new connection, which the pin
// dials and checks; a new connection not dialled for this ref fails the
// request with ErrEngineChanged. A ref that names nothing to check the
// engine by never passes: over tcp only the ID names it, and on a unix
// socket the ID or the socket file. So a "no such container" under a pinned
// context always comes from the pinned engine.

type pinKey struct{}

// OnEngine is ctx pinned to the engine ref names, as allow.HostCopy.Ref
// names it. A ref with no address pins nothing.
func OnEngine(ctx context.Context, ref allow.EngineRef) context.Context {
	if ref.Addr == "" {
		return ctx
	}
	return context.WithValue(ctx, pinKey{}, ref)
}

// pinOf is the engine ctx is pinned to.
func pinOf(ctx context.Context) (allow.EngineRef, bool) {
	ref, ok := ctx.Value(pinKey{}).(allow.EngineRef)
	return ref, ok
}

// pinned is the request hook of the pin. A client not bound yet has no
// engine to compare, and fails a pinned request too. A request that passes
// goes only on a connection checked for its ref (onChecked).
func (g *gate) pinned(req *http.Request) error {
	ref, ok := pinOf(req.Context())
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
	if !g.pins {
		// A client that does not dial through the pin cannot check the
		// engine on its connections.
		return fmt.Errorf("%s: %w", ref.Addr, ErrEngineChanged)
	}
	if err := checkable(ref, strings.HasPrefix(got, "unix://")); err != nil {
		return err
	}
	*req = *req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { onChecked(info.Conn, ref) },
	}))
	return nil
}

// checkable fails a ref that names nothing to check its engine by: over tcp
// the engine's ID, on a unix socket its ID or the socket file the list
// read. A missing name is never taken for the same engine.
func checkable(ref allow.EngineRef, unix bool) error {
	if ref.Daemon == "" && (!unix || !ref.Verifiable()) {
		return fmt.Errorf("%s: the list named no ID of this engine to check it by: %w", ref.Addr, ErrEngineChanged)
	}
	return nil
}

// onChecked lets a pinned request go on conn only when the pin's dial made
// conn for ref. Any other connection the client holds is refused: the try
// on it fails with ErrEngineChanged and nothing written. On a reused idle
// connection net/http then tries again on a new one, which the pin dials
// and checks. Only a new connection not dialled for this ref fails the
// request.
func onChecked(conn net.Conn, ref allow.EngineRef) {
	c, ok := conn.(*engineConn)
	switch {
	case ok && c.ref != nil && *c.ref == ref:
	case ok:
		c.refused.Store(true)
	default:
		conn.Close()
	}
}

// engineConn is a connection a client of the pin dialled. ref is the engine
// it was checked for, nil for one an unpinned request opened.
type engineConn struct {
	net.Conn
	ref     *allow.EngineRef
	refused atomic.Bool
}

func (c *engineConn) Write(b []byte) (int, error) {
	if c.refused.Load() {
		return 0, fmt.Errorf("a connection not checked for the pinned engine: %w", ErrEngineChanged)
	}
	return c.Conn.Write(b)
}

// CloseWrite is the connection's own, when it has one, as a hijacked
// stream needs.
func (c *engineConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

// pinDial is the option that makes the client of host, after WithHost, dial
// through g.dial, and with TLS through g.dialTLS, when host is a unix
// socket or a tcp address, and none otherwise: a client that does not dial
// through it keeps the transport's own dials and fails every pinned
// request.
func (g *gate) pinDial(host string) []client.Opt {
	if !strings.HasPrefix(host, "unix://") && !strings.HasPrefix(host, "tcp://") {
		return nil
	}
	base, err := clientDial(host)
	if err != nil {
		// WithHost, before this, refused host the same way.
		return nil
	}
	g.base, g.pins = base, true
	if g.tlsTr != nil {
		// The transport tlsClient gave the client, which WithHost keeps.
		g.tlsTr.DialTLSContext = g.dialTLS
	}
	return []client.Opt{client.WithDialContext(g.dial)}
}

// dial makes each plain connection of a client of the pin. net/http dials
// with the request's context, so every connection a pinned request opens
// is checked: it goes to the engine the ref names (connect), and the engine
// gives the ref's ID on it (prove). Any other request dials the client's
// engine, as the client does by default.
func (g *gate) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	ref, pinned := pinOf(ctx)
	conn, err := g.connect(ctx, network, addr, ref, pinned)
	if err != nil {
		return nil, err
	}
	return g.prove(ctx, conn, ref, pinned)
}

// dialTLS makes each TLS connection of a client of the pin, as the
// transport would with the client's TLS config, and checks a pinned one
// inside TLS, as dial does.
func (g *gate) dialTLS(ctx context.Context, network, addr string) (net.Conn, error) {
	ref, pinned := pinOf(ctx)
	raw, err := g.connect(ctx, network, addr, ref, pinned)
	if err != nil {
		return nil, err
	}
	cfg := g.tls.Clone()
	if cfg.ServerName == "" {
		host := addr
		if h, _, err := net.SplitHostPort(addr); err == nil {
			host = h
		}
		cfg.ServerName = host
	}
	conn := tls.Client(raw, cfg)
	if err := conn.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	return g.prove(ctx, conn, ref, pinned)
}

// connect opens a connection to the client's engine, with the client's own
// dial (clientDial), so it gives up when any client's dial would. On a unix
// socket a pinned one goes only to the socket file the ref names: the one
// the client holds (pinnedSocket), or the one at its path, opened and
// checked now and let go once the connection is made (openRef). Over tcp a
// pinned one goes only to the engine's own address, never through a proxy.
func (g *gate) connect(ctx context.Context, network, addr string, ref allow.EngineRef, pinned bool) (net.Conn, error) {
	host := g.cli.DaemonHost()
	if path, ok := strings.CutPrefix(host, "unix://"); ok {
		switch {
		case g.sock != nil && pinned && g.sock.id != ref.Socket:
			return nil, fmt.Errorf("%s is another socket file than the one listed: %w", ref.Addr, ErrEngineChanged)
		case g.sock != nil:
			return g.sock.dial(ctx)
		case pinned:
			s, err := openRef(ref)
			if err != nil {
				return nil, err
			}
			defer s.Close()
			return s.dial(ctx)
		}
		return g.base(ctx, "unix", path)
	}
	if pinned {
		if want := g.direct(host); addr != want {
			return nil, fmt.Errorf("%s is reached through %s: %w", ref.Addr, addr, ErrEngineChanged)
		}
	}
	return g.base(ctx, network, addr)
}

// direct is the address the transport dials for host when no proxy is in
// the way: host's, with the scheme's port when it names none.
func (g *gate) direct(host string) string {
	u, err := client.ParseHostURL(host)
	if err != nil {
		return ""
	}
	if _, _, err := net.SplitHostPort(u.Host); err == nil {
		return u.Host
	}
	port := "80"
	if g.tls != nil {
		port = "443"
	}
	return net.JoinHostPort(strings.Trim(u.Host, "[]"), port)
}

// prove hands conn to the transport. A pinned one first passes the check
// of the engine on it: the ref's ID on /info (verify), or, on a unix socket
// whose ref names no ID, the socket file connect went to.
func (g *gate) prove(ctx context.Context, conn net.Conn, ref allow.EngineRef, pinned bool) (net.Conn, error) {
	if !pinned {
		return &engineConn{Conn: conn}, nil
	}
	err := checkable(ref, strings.HasPrefix(g.cli.DaemonHost(), "unix://"))
	if err == nil && ref.Daemon != "" {
		err = verify(ctx, conn, ref)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &engineConn{Conn: conn, ref: &ref}, nil
}

// pinInfoTimeout bounds the read of /info that checks a pinned engine's ID.
const pinInfoTimeout = 5 * time.Second

// verify reads /info on conn, the connection a pinned request is about to
// go on, and fails with ErrEngineChanged when the engine there gives
// another ID than ref names. The connection stays open for the request: the
// read must leave nothing behind it, and the engine must keep the
// connection. /info is the only request sent before that check.
func verify(ctx context.Context, conn net.Conn, ref allow.EngineRef) error {
	ctx, cancel := context.WithTimeout(ctx, pinInfoTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	id, err := readInfoID(ctx, conn)
	if !stop() {
		// The deadline cut the read, or is set on the connection now.
		return fmt.Errorf("%s: reading the engine's ID: %w", ref.Addr, ctx.Err())
	}
	switch {
	case err != nil:
		return fmt.Errorf("%s: reading the engine's ID: %w", ref.Addr, err)
	case id != ref.Daemon:
		return fmt.Errorf("%s is engine %q, not %q: %w", ref.Addr, id, ref.Daemon, ErrEngineChanged)
	}
	return nil
}

// readInfoID is the ID the engine on conn gives on /info, read with the
// connection kept open.
func readInfoID(ctx context.Context, conn net.Conn) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/info", nil)
	if err != nil {
		return "", err
	}
	if err := req.Write(conn); err != nil {
		return "", err
	}
	r := bufio.NewReader(conn)
	res, err := http.ReadResponse(r, req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxInfoBody+1))
	switch {
	case err != nil:
		return "", err
	case res.StatusCode != http.StatusOK:
		return "", fmt.Errorf("/info answered %s", res.Status)
	case len(body) > maxInfoBody:
		return "", fmt.Errorf("/info answered more than %d bytes", maxInfoBody)
	case res.Close:
		return "", fmt.Errorf("the engine closes the connection after /info")
	case r.Buffered() > 0:
		return "", fmt.Errorf("the engine sent more than /info on the connection")
	}
	var info struct{ ID string }
	if err := json.Unmarshal(body, &info); err != nil {
		return "", err
	}
	return info.ID, nil
}

// maxInfoBody bounds the /info answer verify reads.
const maxInfoBody = 1 << 20

// dialFunc makes one connection, as http.Transport.DialContext does.
type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// clientDial is the dial the client's own transport makes for host, as
// WithHost sets it up (sockets.ConfigureTransport): the same timeout and
// keep-alive. Tests change it.
var clientDial = func(host string) (dialFunc, error) {
	u, err := client.ParseHostURL(host)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{}
	if err := sockets.ConfigureTransport(tr, u.Scheme, u.Host); err != nil {
		return nil, err
	}
	return tr.DialContext, nil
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
