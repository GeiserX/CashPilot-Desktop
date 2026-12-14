package enginesession

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/internal/engineid"
)

// The bounds of Open. Each read has its own, so a socket-activated engine
// that starts on the first request leaves the next one all of its time.
var (
	// dialTimeout bounds the one dial and its TLS handshake, as the SDK's
	// own dial is bounded.
	dialTimeout = 10 * time.Second
	// pingTimeout bounds the ping that negotiates the API version.
	pingTimeout = 5 * time.Second
	// infoTimeout bounds each of the two reads of /info.
	infoTimeout = 5 * time.Second
)

// Session is a client of one engine whose every request rides one
// connection, on which the engine's ID was read (Ref).
type Session struct {
	cli  *client.Client
	ref  engineid.Ref
	link *link
}

// Client is the session's client. Every route out of it fails with ErrLost:
// a redial after the engine closed the connection, a proxy, and a hijack
// (attach, exec), because the transport has no TLS config, so the SDK's
// hijack dial is the session's own.
func (s *Session) Client() *client.Client { return s.cli }

// Ref is the engine the session read: its address, the socket file it
// dialled on a unix socket, and the ID two reads of /info on its connection
// agreed on ("" for none).
func (s *Session) Ref() engineid.Ref { return s.ref }

// Close closes the session's connection. A request in flight fails, and
// every later one fails with ErrLost.
func (s *Session) Close() error {
	s.link.close()
	return s.cli.Close()
}

// Option changes how Open reaches the engine.
type Option func(*options)

type options struct {
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// WithDial makes Open dial a tcp engine with dial instead of a direct
// net.Dialer, still once. Tests use it to reach a fake on loopback under a
// TEST-NET address. A unix socket is always dialled through its held file.
func WithDial(dial func(ctx context.Context, network, addr string) (net.Conn, error)) Option {
	return func(o *options) { o.dial = dial }
}

// Open dials t exactly once, builds the SDK client on that one connection,
// negotiates the API version with a ping, checks that the client sent the
// ping on that connection, and reads /info twice on it for the engine's ID.
// hook is required: it is the Secure VM gate, and every request of the
// client runs it. A Target with no Host fails with ErrNoTarget before
// anything is dialled; a unix Target must hold its socket file
// (SocketTarget).
//
// An engine that refuses /info (401, 403 or 404) gives no ID, so the Ref
// names it by its socket file on a unix socket and by nothing over tcp
// (engineid.Ref.Verifiable). Such an engine, as a proxy that serves one
// request per connection, may close the connection after the refusal: Open
// then dials one replacement the same way, and sends only a ping on it,
// never /info. Any other failed read fails Open.
//
// A tcp engine that the proxy variables would send the SDK's requests
// through a proxy to fails with ErrProxied before anything is dialled
// (proxied).
func Open(ctx context.Context, t Target, hook client.RequestHook, opts ...Option) (*Session, error) {
	if t.Host == "" {
		return nil, ErrNoTarget
	}
	if hook == nil {
		return nil, errors.New("an engine session needs its request hook")
	}
	if err := proxied(t); err != nil {
		return nil, err
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	connect, addr, err := t.connector(o)
	if err != nil {
		return nil, err
	}
	connect = watched(connect)
	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	conn, err := connect(dctx)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", t.Host, err)
	}
	l := &link{conn: conn, conns: []net.Conn{conn}, addr: addr}
	tr := &http.Transport{
		DialContext: l.dial,
		// No proxy: the session talks to the engine directly. One
		// connection at a time, kept with no idle timeout, so net/http
		// never closes it on its own.
		Proxy:           nil,
		MaxConnsPerHost: 1,
		// As the SDK sets it: no compression on a local socket.
		DisableCompression: strings.HasPrefix(t.Host, "unix://"),
	}
	hc := &http.Client{Transport: tr, CheckRedirect: client.CheckRedirect}
	cli, err := client.New(clientOptions(t.Host, hc, hook, t.APIVersion)...)
	if err != nil {
		l.close()
		return nil, fmt.Errorf("%s: %w", t.Host, err)
	}
	s := &Session{cli: cli, link: l, ref: engineid.Ref{Addr: t.Host, Socket: t.Socket()}}
	if err := s.identify(ctx, connect); err != nil {
		s.Close()
		return nil, fmt.Errorf("%s: %w", t.Host, err)
	}
	return s, nil
}

// proxied fails with ErrProxied when HTTP_PROXY or HTTPS_PROXY, with
// NO_PROXY, would send a request for t's tcp engine through a proxy, as
// http.ProxyFromEnvironment decides it for the URL the SDK builds (https
// with TLS). dockerClient's transport follows them there, as the SDK sets
// it up (sockets.ConfigureTransport), and the session dials the engine
// directly, so the two could reach different engines, and nothing shows that
// a proxy reaches the engine the session read. A unix socket is never
// proxied.
func proxied(t Target) error {
	rest, ok := strings.CutPrefix(t.Host, "tcp://")
	if !ok {
		return nil
	}
	host, _, _ := strings.Cut(rest, "/")
	scheme := "http"
	if t.TLS != nil {
		scheme = "https"
	}
	p, err := http.ProxyFromEnvironment(&http.Request{URL: &url.URL{Scheme: scheme, Host: host}})
	switch {
	case err != nil:
		return fmt.Errorf("%s: reading HTTP_PROXY and HTTPS_PROXY: %v: %w", t.Host, err, ErrProxied)
	case p != nil:
		return fmt.Errorf("%s: HTTP_PROXY or HTTPS_PROXY sends Docker's requests for it through a proxy; add it to NO_PROXY: %w", t.Host, ErrProxied)
	}
	return nil
}

// OpenPinned is Open for an act on the engine want names. It fails with
// ErrEngineChanged, before any request other than _ping and /info, when
// want names nothing to check (Verifiable), when t is at another address,
// when on a unix socket want names no ID and t holds another socket file,
// or when the engine the session read is not want (engineid.Ref.Same).
func OpenPinned(ctx context.Context, t Target, want engineid.Ref, hook client.RequestHook, opts ...Option) (*Session, error) {
	switch {
	case !want.Verifiable():
		return nil, fmt.Errorf("%s: nothing names that engine to check it by: %w", want.Addr, ErrEngineChanged)
	case t.Host != want.Addr:
		return nil, fmt.Errorf("%s, not %s: %w", t.Host, want.Addr, ErrEngineChanged)
	case strings.HasPrefix(t.Host, "unix://") && want.Daemon == "" && t.Socket() != want.Socket:
		return nil, fmt.Errorf("%s is another socket file than the one read: %w", t.Host, ErrEngineChanged)
	}
	s, err := Open(ctx, t, hook, opts...)
	if err != nil {
		return nil, err
	}
	if got := s.Ref(); !got.Same(want) {
		s.Close()
		return nil, fmt.Errorf("%s is engine %q, not %q: %w", t.Host, got.Daemon, want.Daemon, ErrEngineChanged)
	}
	return s, nil
}

// clientOptions are the options Open builds the client with. WithHost comes
// first: it sets up the SDK's default transport for host (its dial, and a
// proxy over tcp), which WithHTTPClient then replaces with the session's.
// The other way round, WithHost would set up the session's transport with a
// dial of its own, and Open fails with ErrLost (identify). Tests change it.
var clientOptions = func(host string, hc *http.Client, hook client.RequestHook, version string) []client.Opt {
	return []client.Opt{
		client.WithHost(host),
		client.WithHTTPClient(hc),
		client.WithHTTPRequestHook(hook),
		client.WithAPIVersion(version),
	}
}

// identify negotiates the API version, checks the ping rode the session's
// connection, and reads the engine's ID on it (Open).
func (s *Session) identify(ctx context.Context, connect func(context.Context) (net.Conn, error)) error {
	pctx, cancel := context.WithTimeout(ctx, pingTimeout)
	_, err := s.cli.Ping(pctx, client.PingOptions{NegotiateAPIVersion: true})
	cancel()
	if err != nil {
		return fmt.Errorf("ping: %w", err)
	}
	if !s.link.used() {
		// The client dialled on its own, so an option replaced the
		// session's dial: nothing it reads would be about this connection.
		return fmt.Errorf("the client did not use the session's connection: %w", ErrLost)
	}
	var ids [2]string
	for i := range ids {
		ictx, cancel := context.WithTimeout(ctx, infoTimeout)
		res, err := s.cli.Info(ictx, client.InfoOptions{})
		cancel()
		switch {
		case refusesInfo(err):
			return s.afterRefusal(ctx, connect)
		case err != nil:
			return fmt.Errorf("reading the engine's ID: %w", err)
		}
		ids[i] = res.Info.ID
	}
	if ids[0] == ids[1] {
		// Podman's compat API gives a new ID on each read, which names
		// nothing.
		s.ref.Daemon = ids[0]
	}
	return nil
}

// afterRefusal lets the transport dial one replacement connection while a
// ping goes out, then never again. An engine that closed the connection
// after it refused /info, saying so (Connection: close), gets the ping on
// the replacement; one that kept it gets the ping on it, and the
// replacement is never dialled. The ID stays "", so nothing read on the
// first connection is carried to the second. An engine that closes without
// saying so may close only after the ping went out on the old connection:
// the ping then fails, and so does Open, closed.
func (s *Session) afterRefusal(ctx context.Context, connect func(context.Context) (net.Conn, error)) error {
	s.link.arm(connect)
	defer s.link.disarm()
	pctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if _, err := s.cli.Ping(pctx, client.PingOptions{}); err != nil {
		return fmt.Errorf("ping after /info was refused: %w", err)
	}
	return nil
}

// refusesInfo reports an answer to /info that refuses it: 401, 403 or 404,
// as a docker-socket-proxy that lets the list through answers.
func refusesInfo(err error) bool {
	return cerrdefs.IsUnauthorized(err) || cerrdefs.IsPermissionDenied(err) || cerrdefs.IsNotFound(err)
}

// connector is the one dial of t and the address net/http asks the
// transport for over tcp ("" on a unix socket). Over tcp it dials the
// engine's own address, with TLS when t has it: the session makes the TLS
// connection itself, so the transport speaks plain HTTP on it and never adds
// TLS of its own.
func (t Target) connector(o options) (func(context.Context) (net.Conn, error), string, error) {
	if strings.HasPrefix(t.Host, "unix://") {
		if t.sock == nil {
			return nil, "", fmt.Errorf("%s: the socket file is not held: %w", t.Host, ErrNoTarget)
		}
		return t.sock.dial, "", nil
	}
	if !strings.HasPrefix(t.Host, "tcp://") {
		return nil, "", fmt.Errorf("%s: %w", t.Host, ErrUnsupported)
	}
	u, err := client.ParseHostURL(t.Host)
	if err != nil {
		return nil, "", err
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		host, port = strings.Trim(u.Host, "[]"), ""
	}
	// The client's scheme is http, so net/http asks for port 80 when the
	// address names none. The dial itself goes where the SDK's would: 443
	// with TLS.
	want := net.JoinHostPort(host, cmp.Or(port, "80"))
	raw := want
	if t.TLS != nil {
		raw = net.JoinHostPort(host, cmp.Or(port, "443"))
	}
	dial := o.dial
	if dial == nil {
		d := &net.Dialer{}
		dial = d.DialContext
	}
	connect := func(ctx context.Context) (net.Conn, error) {
		conn, err := dial(ctx, "tcp", raw)
		if err != nil || t.TLS == nil {
			return conn, err
		}
		cfg := t.TLS.Clone()
		if cfg.ServerName == "" {
			// As net/http names the server it dials.
			cfg.ServerName = host
		}
		cfg.NextProtos = []string{"http/1.1"}
		tc := tls.Client(conn, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			conn.Close()
			return nil, err
		}
		return tc, nil
	}
	return connect, want, nil
}

// link is the transport's only dial. It hands out the connection Open
// dialled, once; every later dial fails with ErrLost, except the one
// replacement afterRefusal arms.
type link struct {
	mu     sync.Mutex
	conn   net.Conn // the connection Open dialled, until the transport takes it
	taken  bool
	closed bool
	// addr is the address net/http dials for the engine over tcp; a dial
	// for any other, as one to a proxy, fails. "" on a unix socket.
	addr  string
	spare func(context.Context) (net.Conn, error)
	// conns are every connection handed out, which close closes.
	conns []net.Conn
}

func (l *link) dial(ctx context.Context, _, addr string) (net.Conn, error) {
	l.mu.Lock()
	switch {
	case l.closed:
		l.mu.Unlock()
		return nil, ErrLost
	case l.addr != "" && addr != l.addr:
		l.mu.Unlock()
		return nil, fmt.Errorf("a dial to %s, not to the engine at %s: %w", addr, l.addr, ErrLost)
	case l.conn != nil:
		conn := l.conn
		l.conn, l.taken = nil, true
		l.mu.Unlock()
		return conn, nil
	}
	spare := l.spare
	l.spare = nil
	l.mu.Unlock()
	if spare == nil {
		return nil, ErrLost
	}
	conn, err := spare(ctx)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		conn.Close()
		return nil, ErrLost
	}
	l.conns = append(l.conns, conn)
	return conn, nil
}

// used reports the transport took the connection Open dialled.
func (l *link) used() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.taken
}

// arm lets the next dial make one connection with connect.
func (l *link) arm(connect func(context.Context) (net.Conn, error)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.spare = connect
}

// disarm takes back a replacement no dial used.
func (l *link) disarm() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.spare = nil
}

// close closes every connection and fails every later dial.
func (l *link) close() {
	l.mu.Lock()
	l.closed, l.conn, l.spare = true, nil, nil
	conns := l.conns
	l.conns = nil
	l.mu.Unlock()
	for _, c := range conns {
		c.Close()
	}
}

// watched is connect with each connection it makes watched (watchedConn).
func watched(connect func(context.Context) (net.Conn, error)) func(context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		conn, err := connect(ctx)
		if err != nil {
			return nil, err
		}
		return &watchedConn{Conn: conn}, nil
	}
}

// watchedConn reports a connection the engine dropped as ErrLost. The
// session has no other connection, so a read or a write that fails on it
// loses the session: its error wraps ErrLost and the connection's own, so
// errors.Is still finds io.EOF. net/http then never retries on a new
// connection, which would fail with ErrLost too. An answer whose end is the
// connection's close, as an HTTP/1.0 proxy sends, ends with that error, not
// io.EOF: JSON answers decode first, and nothing else is read after them.
//
// Read also waits for an in-flight Write to return before handing bytes to
// net/http's readLoop. On a fast loopback or unix socket under load, the
// peer's reply can wake readLoop while writeLoop is still returning from
// Write; if writeLoop misses net/http's 50ms maxWriteWaitBeforeConnReuse
// before reporting the write, readLoop closes the healthy connection and
// the next request fails with ErrLost. Session requests must stay small
// (ping, info, list, inspect, remove): a large body sent to a server that
// answers early and neither reads it nor closes would hold the answer here
// until the request's context ends.
type watchedConn struct {
	net.Conn
	mu      sync.Mutex
	writing int
	done    chan struct{}
}

func (c *watchedConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	c.writing++
	if c.done == nil {
		c.done = make(chan struct{})
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.writing--
		if c.writing == 0 {
			close(c.done)
			c.done = nil
		}
		c.mu.Unlock()
	}()
	n, err := c.Conn.Write(b)
	if err != nil {
		return n, &lostError{err: err}
	}
	return n, nil
}

func (c *watchedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil && n == 0 {
		return 0, &lostError{err: err}
	}
	c.mu.Lock()
	done := c.done
	c.mu.Unlock()
	if done != nil {
		<-done
	}
	return n, err
}

// lostError is a connection error that lost the session's connection. It
// is ErrLost and the connection's own error.
type lostError struct{ err error }

func (e *lostError) Error() string   { return "the engine dropped the connection: " + e.err.Error() }
func (e *lostError) Unwrap() []error { return []error{ErrLost, e.err} }
