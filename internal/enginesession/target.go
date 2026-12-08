package enginesession

import (
	"crypto/tls"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"

	"github.com/docker/go-connections/tlsconfig"
	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/internal/dockerhost"
	"github.com/GeiserX/CashPilot-Desktop/internal/engineid"
)

// Target is one frozen resolution of how to reach one engine. Nothing in it
// is resolved again: Open dials Host, through the held socket file on a unix
// socket, with TLS over tcp when TLS is set.
type Target struct {
	// Host is unix:///abs, the socket's path after symlinks, or
	// tcp://h:p[/base]. An http:// address arrives here as tcp://, and an
	// https:// one as tcp:// with TLS.
	Host string
	// TLS is the TLS the session speaks over tcp; nil is plain HTTP. Never
	// set on a unix socket.
	TLS *tls.Config
	// APIVersion is DOCKER_API_VERSION as it was read; "" negotiates the
	// version with the engine.
	APIVersion string

	// How Desktop reached the engine, for the command a user runs to remove
	// a copy there. Context is the Docker context that named it, and Config
	// the CLI config folder whose context store holds it, both "" unless a
	// context named it. CertPath is DOCKER_CERT_PATH, absolute, and
	// TLSVerify whether DOCKER_TLS_VERIFY was set, when the session speaks
	// that TLS to a tcp engine: one DOCKER_HOST named, or a context with no
	// TLS of its own. Named is an engine DOCKER_HOST or a context
	// named, not a guess from the home folder or the default socket.
	Context, Config, CertPath string
	TLSVerify, Named          bool

	// Given is the address as DOCKER_HOST, the context or the default
	// socket named it, before symlinks: a unix socket's path as spelled
	// there, which tells which runtime's path it was reached through.
	Given string

	// sock is the held socket file of a unix Host.
	sock *heldSocket
}

// Close lets go of the held socket file. Sessions open on it keep their
// connection; a new Open on t fails.
func (t Target) Close() error {
	if t.sock == nil {
		return nil
	}
	return t.sock.Close()
}

// Socket is the socket file t holds, zero over tcp.
func (t Target) Socket() (id engineid.SocketID) {
	if t.sock != nil {
		id = t.sock.id
	}
	return id
}

// ResolveTarget resolves the engine Desktop works with, once: DOCKER_HOST
// with DOCKER_CERT_PATH and DOCKER_TLS_VERIFY, else the current Docker
// context with its TLS (dockerhost.Resolve), else dockerhost.DefaultSocket
// or the runtime socket dockerhost finds in the home folder. It reads
// DOCKER_API_VERSION once too.
//
// Over tcp the session speaks the TLS dockerClient's client speaks there: a
// context's own TLS when the context has some, else DOCKER_CERT_PATH's
// (envTLS), whether DOCKER_HOST or a context named the engine. A unix
// socket speaks plain HTTP. http:// is tcp:// as the SDK reads it, and
// https:// becomes tcp:// with TLS; with no TLS material it fails with
// ErrNoTLS. ssh and npipe fail with ErrUnsupported, and no engine at all
// with ErrNoTarget. On a unix socket the file is opened and held
// (SocketTarget); when that fails, the Target returned with the error still
// names Host and Named, so a caller can tell a named engine that is not
// running from a guess.
func ResolveTarget() (Target, error) {
	version := strings.TrimSpace(os.Getenv(client.EnvOverrideAPIVersion))
	if host := os.Getenv(client.EnvOverrideHost); host != "" {
		var cfg *tls.Config
		var certs string
		var verify bool
		if overTCP(host) {
			var err error
			cfg, certs, verify, err = envTLS()
			if err != nil {
				return Target{Host: host, Named: true}, err
			}
		}
		t, err := hostTarget(host, cfg)
		t.APIVersion, t.Named, t.Given = version, true, host
		if certs != "" && err == nil {
			t.CertPath, t.TLSVerify = certs, verify
		}
		return t, err
	}
	ep := dockerhost.Resolve()
	if ep.SSH != "" {
		// The Target names the context and its ssh address, so a caller
		// can name the engine it skips.
		return Target{Host: ep.SSH, Context: ep.Context, Named: true}, fmt.Errorf("the Docker context %s connects over ssh: %w", ep.Context, ErrUnsupported)
	}
	host := ep.Host
	if host == "" {
		if goruntime.GOOS == "windows" || dockerhost.DefaultSocket == "" {
			// The SDK's default there is a named pipe, which a session
			// cannot dial, and its default is never taken silently.
			return Target{}, ErrNoTarget
		}
		host = "unix://" + dockerhost.DefaultSocket
	}
	var cfg *tls.Config
	var certs string
	var verify bool
	if overTCP(host) {
		// As dockerClient builds its client: FromEnv sets up
		// DOCKER_CERT_PATH's TLS first, and fails when it cannot, and a
		// context with TLS of its own replaces it.
		env, c, v, err := envTLS()
		if err != nil {
			return Target{Host: host, Named: ep.Named}, err
		}
		cfg, certs, verify = env, c, v
		if ep.TLS != nil {
			certs, verify = "", false
			c, err := ep.TLS.Config()
			if err != nil {
				return Target{Host: host, Named: ep.Named}, fmt.Errorf("could not read the TLS files of the Docker context %s: %w", ep.Context, err)
			}
			cfg = c
		}
	}
	t, err := hostTarget(host, cfg)
	t.APIVersion, t.Named, t.Given = version, ep.Named, host
	if ep.Named {
		t.Context, t.Config = ep.Context, ep.Config
	}
	if certs != "" && err == nil {
		// DOCKER_CERT_PATH's TLS reached a context with none of its own.
		// The docker CLI reads only the context's own TLS for a context,
		// so the command that removes a copy there names these files.
		t.CertPath, t.TLSVerify = certs, verify
	}
	return t, err
}

// envTLS is the TLS the SDK's FromEnv sets up (WithTLSClientConfigFromEnv):
// ca.pem, cert.pem and key.pem in DOCKER_CERT_PATH, with the engine's
// certificate checked only when DOCKER_TLS_VERIFY is not empty. An empty
// DOCKER_TLS_VERIFY still speaks TLS. certs is DOCKER_CERT_PATH made
// absolute, and verify whether DOCKER_TLS_VERIFY was set; all are zero when
// DOCKER_CERT_PATH is unset.
func envTLS() (cfg *tls.Config, certs string, verify bool, err error) {
	c := os.Getenv(client.EnvOverrideCertPath)
	if c == "" {
		return nil, "", false, nil
	}
	// The client reads a relative folder from Desktop's working directory;
	// a command runs in a terminal with its own.
	certs = c
	if abs, err := filepath.Abs(c); err == nil {
		certs = abs
	}
	verify = os.Getenv(client.EnvTLSVerify) != ""
	cfg, err = tlsconfig.Client(tlsconfig.Options{
		CAFile:             filepath.Join(certs, "ca.pem"),
		CertFile:           filepath.Join(certs, "cert.pem"),
		KeyFile:            filepath.Join(certs, "key.pem"),
		InsecureSkipVerify: !verify,
		MinVersion:         tls.VersionTLS12,
	})
	if err != nil {
		return nil, "", false, fmt.Errorf("configure TLS from %s=%s: %w", client.EnvOverrideCertPath, c, err)
	}
	return cfg, certs, verify, nil
}

// overTCP reports a host the session reaches over tcp: tcp://, http:// or
// https://.
func overTCP(host string) bool {
	return strings.HasPrefix(host, "tcp://") || strings.HasPrefix(host, "http://") || strings.HasPrefix(host, "https://")
}

// hostTarget is the Target of host, with cfg as its TLS over tcp. A unix
// socket is opened and held (SocketTarget). http:// is tcp://, as the SDK
// dials both over tcp, and https:// becomes tcp:// and needs cfg. On an
// error the Target still names host.
func hostTarget(host string, cfg *tls.Config) (Target, error) {
	scheme, rest, ok := strings.Cut(host, "://")
	switch {
	case !ok || rest == "":
		return Target{Host: host}, fmt.Errorf("%q: %w", host, ErrUnsupported)
	case scheme == "unix":
		t, err := SocketTarget(rest)
		if err != nil {
			return Target{Host: host}, err
		}
		return t, nil
	case scheme == "https" && cfg == nil:
		return Target{Host: host}, fmt.Errorf("%s: %w", host, ErrNoTLS)
	case scheme == "tcp" || scheme == "http" || scheme == "https":
		u, err := url.Parse("tcp://" + rest)
		if err != nil || u.Host == "" {
			return Target{Host: host}, fmt.Errorf("%q: %w", host, ErrUnsupported)
		}
		return Target{Host: "tcp://" + u.Host + strings.TrimSuffix(u.Path, "/"), TLS: cfg}, nil
	}
	return Target{Host: host}, fmt.Errorf("%s: %w", host, ErrUnsupported)
}

// SocketTarget is the engine on the unix socket at path. The path is
// followed through its symlinks once (Canonical), and the socket file there
// is opened and held without following a link (openSocket), so every
// session on the Target dials that file, and the Ref carries its device and
// inode. A missing path fails with an error that wraps fs.ErrNotExist.
// DOCKER_API_VERSION is read once, as ResolveTarget reads it.
func SocketTarget(path string) (Target, error) {
	if path == "" {
		return Target{}, ErrNoTarget
	}
	real, err := realPath(path)
	if err != nil {
		return Target{}, err
	}
	s, err := openSocket(real)
	if err != nil {
		return Target{}, err
	}
	return Target{
		Host:       "unix://" + real,
		Given:      "unix://" + path,
		APIVersion: strings.TrimSpace(os.Getenv(client.EnvOverrideAPIVersion)),
		sock:       s,
	}, nil
}
