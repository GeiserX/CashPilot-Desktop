package enginesession

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/dockerhost"
)

// resolveEnv is cleanEnv with a home folder of its own, so dockerhost finds
// no runtime socket of the developer's, and the default socket at path.
func resolveEnv(t *testing.T, defaultSocket string) {
	t.Helper()
	cleanEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("COLIMA_HOME", filepath.Join(home, ".colima"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "run"))
	saved := dockerhost.DefaultSocket
	dockerhost.DefaultSocket = defaultSocket
	t.Cleanup(func() { dockerhost.DefaultSocket = saved })
}

// writeContext makes name the current Docker context in the config folder
// DOCKER_CONFIG names, with host as its engine, and the TLS files of dir
// when dir is not "".
func writeContext(t *testing.T, name, host, dir string) {
	t.Helper()
	config := os.Getenv("DOCKER_CONFIG")
	sum := sha256.Sum256([]byte(name))
	id := hex.EncodeToString(sum[:])
	meta := filepath.Join(config, "contexts", "meta", id)
	if err := os.MkdirAll(meta, 0o700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"Name":%q,"Endpoints":{"docker":{"Host":%q}}}`, name, host)
	if err := os.WriteFile(filepath.Join(meta, "meta.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "config.json"), []byte(fmt.Sprintf(`{"currentContext":%q}`, name)), 0o600); err != nil {
		t.Fatal(err)
	}
	if dir == "" {
		return
	}
	tlsDir := filepath.Join(config, "contexts", "tls", id, "docker")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"ca.pem", "cert.pem", "key.pem"} {
		data, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tlsDir, f), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// certDir is a folder holding ca.pem, cert.pem and key.pem, made at run time.
func certDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	d, err := harness.NewDockerTLSCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	return dir
}

// ResolveTarget resolves once and keeps how it reached the engine:
// DOCKER_HOST with DOCKER_CERT_PATH made absolute, a context with its TLS
// and its config folder, the default socket held, and the API version.
func TestResolveTarget(t *testing.T) {
	t.Run("DOCKER_HOST tcp with a relative DOCKER_CERT_PATH", func(t *testing.T) {
		resolveEnv(t, "")
		certs := certDir(t)
		t.Chdir(filepath.Dir(certs))
		for _, verify := range []string{"1", ""} {
			t.Setenv("DOCKER_HOST", "tcp://203.0.113.9:2376")
			t.Setenv("DOCKER_CERT_PATH", filepath.Base(certs))
			t.Setenv("DOCKER_TLS_VERIFY", verify)
			t.Setenv("DOCKER_API_VERSION", "1.45")
			tg, err := ResolveTarget()
			if err != nil {
				t.Fatal(err)
			}
			abs, _ := filepath.Abs(filepath.Base(certs))
			switch {
			case tg.Host != "tcp://203.0.113.9:2376" || tg.TLS == nil || !tg.Named || tg.APIVersion != "1.45":
				t.Fatalf("target %+v", tg)
			case tg.CertPath != abs || tg.TLSVerify != (verify != "") || tg.TLS.InsecureSkipVerify != (verify == ""):
				t.Fatalf("cert path %q verify %v, want %q %v", tg.CertPath, tg.TLSVerify, abs, verify != "")
			case tg.Context != "" || tg.Config != "":
				t.Fatalf("a context on DOCKER_HOST: %+v", tg)
			}
		}
	})
	t.Run("DOCKER_HOST https with certificates", func(t *testing.T) {
		resolveEnv(t, "")
		t.Setenv("DOCKER_HOST", "https://203.0.113.9:2376/docker/")
		t.Setenv("DOCKER_CERT_PATH", certDir(t))
		tg, err := ResolveTarget()
		if err != nil {
			t.Fatal(err)
		}
		if tg.Host != "tcp://203.0.113.9:2376/docker" || tg.TLS == nil {
			t.Fatalf("target %+v", tg)
		}
	})
	t.Run("DOCKER_HOST unix", func(t *testing.T) {
		resolveEnv(t, "")
		d, err := harness.NewDockerUnix(filepath.Join(shortDir(t), "docker.sock"))
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		path := strings.TrimPrefix(d.Host(), "unix://")
		t.Chdir(filepath.Dir(path))
		t.Setenv("DOCKER_HOST", "unix://docker.sock")
		t.Setenv("DOCKER_CERT_PATH", certDir(t))
		tg, err := ResolveTarget()
		if err != nil {
			t.Fatal(err)
		}
		defer tg.Close()
		if tg.Host != Canonical("unix://"+path) || !tg.Named || tg.TLS != nil || tg.CertPath != "" || tg.sock == nil {
			t.Fatalf("target %+v", tg)
		}
		t.Setenv("DOCKER_HOST", "unix://missing.sock")
		tg, err = ResolveTarget()
		if !errors.Is(err, fs.ErrNotExist) || !tg.Named || tg.Host != "unix://missing.sock" {
			t.Fatalf("a missing named socket: %+v, %v", tg, err)
		}
	})
	t.Run("a tcp context with TLS", func(t *testing.T) {
		skipContextsOnWindows(t)
		resolveEnv(t, "")
		writeContext(t, "remote", "tcp://203.0.113.9:2376", certDir(t))
		tg, err := ResolveTarget()
		if err != nil {
			t.Fatal(err)
		}
		config, _ := filepath.Abs(os.Getenv("DOCKER_CONFIG"))
		if tg.Host != "tcp://203.0.113.9:2376" || tg.TLS == nil || tg.Context != "remote" || tg.Config != config || !tg.Named || tg.CertPath != "" {
			t.Fatalf("target %+v", tg)
		}
	})
	t.Run("the default socket", func(t *testing.T) {
		d, err := harness.NewDockerUnix(filepath.Join(shortDir(t), "docker.sock"))
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		path := strings.TrimPrefix(d.Host(), "unix://")
		resolveEnv(t, path)
		tg, err := ResolveTarget()
		if err != nil {
			t.Fatal(err)
		}
		defer tg.Close()
		if tg.Host != Canonical("unix://"+path) || tg.Named || tg.sock == nil {
			t.Fatalf("target %+v", tg)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveTarget(); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a missing default socket: %v", err)
		}
	})
	t.Run("refused", func(t *testing.T) {
		resolveEnv(t, "")
		for _, host := range []string{"ssh://user@203.0.113.9", "npipe:////./pipe/docker_engine", "fd://", "tcp://"} {
			t.Setenv("DOCKER_HOST", host)
			if _, err := ResolveTarget(); !errors.Is(err, ErrUnsupported) {
				t.Errorf("%s: %v, want ErrUnsupported", host, err)
			}
		}
	})
	t.Run("an ssh context is refused", func(t *testing.T) {
		skipContextsOnWindows(t)
		resolveEnv(t, "")
		writeContext(t, "far", "ssh://user@203.0.113.9", "")
		if tg, err := ResolveTarget(); !errors.Is(err, ErrUnsupported) || tg.Context != "far" || tg.Host != "ssh://user@203.0.113.9" {
			t.Errorf("an ssh context: %+v, %v", tg, err)
		}
	})
	// dockerhost.Resolve reads no context on Windows, and dockerClient
	// keeps the SDK's named pipe there, which no session dials: a context
	// names no engine.
	t.Run("Windows reads no context", func(t *testing.T) {
		if goruntime.GOOS != "windows" {
			t.Skip("Windows only")
		}
		resolveEnv(t, "")
		for _, host := range []string{"tcp://203.0.113.9:2376", "ssh://user@203.0.113.9"} {
			writeContext(t, "far", host, "")
			if tg, err := ResolveTarget(); !errors.Is(err, ErrNoTarget) {
				t.Errorf("a context at %s: %+v, %v, want ErrNoTarget", host, tg, err)
			}
		}
	})
}

// listsOn opens a session on tg, which must reach d as engine-a, and lists
// the copy seeded there on the session's one connection.
func listsOn(t *testing.T, d *harness.Docker, tg Target) {
	t.Helper()
	id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running",
		Labels: map[string]string{"cashpilot.managed": "true"}})
	s := open(t, tg)
	if s.Ref().Daemon != "engine-a" {
		t.Fatalf("the session read engine %q", s.Ref().Daemon)
	}
	got, err := s.Client().ContainerList(testCtx(t), client.ContainerListOptions{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 1 || got.Items[0].ID != id {
		t.Fatalf("listed %+v, want %s", got.Items, id)
	}
	if n := d.Conns(); n != 1 {
		t.Fatalf("%d connections, want 1", n)
	}
}

// An http:// engine is a tcp:// one, as the SDK and dockerClient reach it:
// the same address, a base path kept, DOCKER_CERT_PATH's TLS over it, and
// a context that names it. The session lists it, so the host-copy list
// reads the engine Desktop runs on.
func TestHTTPHostIsTCP(t *testing.T) {
	t.Run("DOCKER_HOST", func(t *testing.T) {
		resolveEnv(t, "")
		d := harness.NewDocker()
		defer d.Close()
		d.SetEngineID("engine-a", false)
		t.Setenv("DOCKER_HOST", "http://"+strings.TrimPrefix(d.Host(), "tcp://"))
		tg, err := ResolveTarget()
		if err != nil {
			t.Fatal(err)
		}
		if tg.Host != d.Host() || tg.TLS != nil || !tg.Named || tg.CertPath != "" {
			t.Fatalf("target %+v", tg)
		}
		listsOn(t, d, tg)
	})
	t.Run("DOCKER_HOST with a base path", func(t *testing.T) {
		resolveEnv(t, "")
		d := harness.NewDocker()
		defer d.Close()
		d.SetEngineID("engine-a", false)
		d.SetBasePath("/docker")
		t.Setenv("DOCKER_HOST", "http://"+strings.TrimPrefix(d.Host(), "tcp://")+"/docker/")
		tg, err := ResolveTarget()
		if err != nil {
			t.Fatal(err)
		}
		if tg.Host != d.Host()+"/docker" {
			t.Fatalf("target %+v", tg)
		}
		listsOn(t, d, tg)
		for _, c := range d.Calls() {
			if strings.HasPrefix(c, "OUTSIDE") {
				t.Fatalf("a request outside the base path: %q", d.Calls())
			}
		}
	})
	for _, verify := range []string{"1", ""} {
		t.Run("DOCKER_HOST with DOCKER_CERT_PATH, DOCKER_TLS_VERIFY="+verify, func(t *testing.T) {
			resolveEnv(t, "")
			certs := t.TempDir()
			d, err := harness.NewDockerTLSCA(certs)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			d.SetEngineID("engine-a", false)
			t.Setenv("DOCKER_HOST", "http://"+strings.TrimPrefix(d.Host(), "tcp://"))
			t.Setenv("DOCKER_CERT_PATH", certs)
			t.Setenv("DOCKER_TLS_VERIFY", verify)
			tg, err := ResolveTarget()
			if err != nil {
				t.Fatal(err)
			}
			if tg.Host != d.Host() || tg.TLS == nil || tg.CertPath != certs || tg.TLSVerify != (verify != "") {
				t.Fatalf("target %+v", tg)
			}
			listsOn(t, d, tg)
		})
	}
	t.Run("a context", func(t *testing.T) {
		skipContextsOnWindows(t)
		resolveEnv(t, "")
		d := harness.NewDocker()
		defer d.Close()
		d.SetEngineID("engine-a", false)
		writeContext(t, "plain", "http://"+strings.TrimPrefix(d.Host(), "tcp://"), "")
		tg, err := ResolveTarget()
		if err != nil {
			t.Fatal(err)
		}
		if tg.Host != d.Host() || tg.TLS != nil || tg.Context != "plain" || !tg.Named {
			t.Fatalf("target %+v", tg)
		}
		listsOn(t, d, tg)
	})
}

// With DOCKER_HOST unset, a context speaks the TLS dockerClient's client
// speaks to its engine: FromEnv sets up DOCKER_CERT_PATH's TLS, with the
// engine's certificate checked only when DOCKER_TLS_VERIFY is not empty,
// and a context with TLS of its own replaces it. So a tcp or https context
// that stores no TLS reaches a TLS engine with DOCKER_CERT_PATH's, a
// context's own TLS wins over DOCKER_CERT_PATH's, and a DOCKER_CERT_PATH
// the client cannot read fails as dockerClient fails.
func TestContextTLSAsDockerClient(t *testing.T) {
	skipContextsOnWindows(t)
	for _, c := range []struct{ name, scheme, verify string }{
		{"a tcp context, DOCKER_TLS_VERIFY=1", "tcp", "1"},
		{"a tcp context, DOCKER_TLS_VERIFY empty", "tcp", ""},
		{"an https context", "https", "1"},
		{"an http context", "http", ""},
	} {
		t.Run(c.name+" with no TLS of its own", func(t *testing.T) {
			resolveEnv(t, "")
			certs := t.TempDir()
			d, err := harness.NewDockerTLSCA(certs)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			d.SetEngineID("engine-a", false)
			writeContext(t, "remote", c.scheme+"://"+strings.TrimPrefix(d.Host(), "tcp://"), "")
			t.Setenv("DOCKER_CERT_PATH", certs)
			t.Setenv("DOCKER_TLS_VERIFY", c.verify)
			tg, err := ResolveTarget()
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tg.Host != d.Host() || tg.Context != "remote" || !tg.Named:
				t.Fatalf("target %+v", tg)
			case tg.TLS == nil || tg.TLS.InsecureSkipVerify != (c.verify == ""):
				t.Fatalf("TLS %+v, want DOCKER_CERT_PATH's with verify %q", tg.TLS, c.verify)
			case tg.CertPath != certs || tg.TLSVerify != (c.verify != ""):
				// The command that removes a copy there names these files:
				// the docker CLI reads no DOCKER_CERT_PATH for a context.
				t.Fatalf("CertPath %q, TLSVerify %v, want %q and verify %q", tg.CertPath, tg.TLSVerify, certs, c.verify)
			}
			listsOn(t, d, tg)
		})
	}
	t.Run("a context's own TLS wins", func(t *testing.T) {
		resolveEnv(t, "")
		certs := t.TempDir()
		d, err := harness.NewDockerTLSCA(certs)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		d.SetEngineID("engine-a", false)
		writeContext(t, "remote", d.Host(), certs)
		// Another CA and client certificate, which the engine refuses.
		t.Setenv("DOCKER_CERT_PATH", certDir(t))
		t.Setenv("DOCKER_TLS_VERIFY", "1")
		tg, err := ResolveTarget()
		if err != nil {
			t.Fatal(err)
		}
		if tg.TLS == nil || tg.CertPath != "" {
			t.Fatalf("target %+v", tg)
		}
		listsOn(t, d, tg)
	})
	t.Run("a DOCKER_CERT_PATH the client cannot read", func(t *testing.T) {
		resolveEnv(t, "")
		writeContext(t, "remote", "tcp://203.0.113.9:2376", certDir(t))
		t.Setenv("DOCKER_CERT_PATH", t.TempDir())
		if tg, err := ResolveTarget(); err == nil || !tg.Named || tg.Host != "tcp://203.0.113.9:2376" {
			t.Fatalf("%+v, %v, want an error", tg, err)
		}
	})
}

// skipContextsOnWindows skips a case that needs a Docker context: on
// Windows dockerhost.Resolve reads none (dockerClient keeps the SDK's
// default pipe there), so ResolveTarget finds no engine whatever the
// context store holds.
func skipContextsOnWindows(t *testing.T) {
	t.Helper()
	if goruntime.GOOS == "windows" {
		t.Skip("dockerhost reads no Docker context on Windows")
	}
}

// #13. An https:// engine with no TLS material is refused before anything
// is dialled: the SDK would speak plain HTTP to it.
func TestHTTPSWithoutTLSRefused(t *testing.T) {
	resolveEnv(t, "")
	d := harness.NewDockerTLS()
	defer d.Close()
	t.Setenv("DOCKER_HOST", "https://"+strings.TrimPrefix(d.Host(), "tcp://"))
	tg, err := ResolveTarget()
	if !errors.Is(err, ErrNoTLS) {
		t.Fatalf("%+v, %v, want ErrNoTLS", tg, err)
	}
	if s, err := Open(testCtx(t), tg, pass); err == nil {
		s.Close()
		t.Fatal("a session opened on the refused target")
	}
	if n := d.Conns(); n != 0 {
		t.Fatalf("%d connections, want 0", n)
	}
}

// tlsCaseEnv names the case of TestHTTPSCertPathFirstRequest a child runs.
const tlsCaseEnv = "CASHPILOT_TEST_ENGINESESSION_TLS_CASE"

// #1. DOCKER_HOST with DOCKER_CERT_PATH reaches the engine with that TLS,
// https:// and tcp://, under a base path too, with DOCKER_TLS_VERIFY set
// and empty: the first request on the session's client, a remove, goes on
// the session's one connection. Each case runs in a fresh process, so its
// first request is the process's first. An address the session cannot
// dial is refused, never a crash.
func TestHTTPSCertPathFirstRequest(t *testing.T) {
	if c := os.Getenv(tlsCaseEnv); c != "" {
		tlsCase(t, c)
		return
	}
	for _, c := range []string{"https 1", "https empty", "tcp 1", "tcp empty", "tcp/docker 1", "https/docker empty"} {
		t.Run(c, func(t *testing.T) { inChild(t, "TestHTTPSCertPathFirstRequest", tlsCaseEnv+"="+c) })
	}
}

// tlsCase is one case of TestHTTPSCertPathFirstRequest: "<scheme>[/docker]
// <DOCKER_TLS_VERIFY, or empty>".
func tlsCase(t *testing.T, c string) {
	how, verify, _ := strings.Cut(c, " ")
	if verify == "empty" {
		verify = ""
	}
	scheme, base, _ := strings.Cut(how, "/")
	cleanEnv(t)
	certs := t.TempDir()
	d, err := harness.NewDockerTLSCA(certs)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.SetEngineID("engine-a", false)
	host := scheme + "://" + strings.TrimPrefix(d.Host(), "tcp://")
	if base != "" {
		d.SetBasePath("/" + base)
		host += "/" + base
	}
	id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
	t.Setenv("DOCKER_HOST", host)
	t.Setenv("DOCKER_CERT_PATH", certs)
	t.Setenv("DOCKER_TLS_VERIFY", verify)
	tg, err := ResolveTarget()
	if err != nil {
		t.Fatal(err)
	}
	if tg.CertPath != certs || tg.TLSVerify != (verify != "") || !strings.HasPrefix(tg.Host, "tcp://") {
		t.Fatalf("target %+v", tg)
	}
	s, err := Open(testCtx(t), tg, pass)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Ref().Daemon != "engine-a" {
		t.Fatalf("the session read engine %q", s.Ref().Daemon)
	}
	if _, err := s.Client().ContainerRemove(testCtx(t), id, client.ContainerRemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Container(id); ok {
		t.Fatal("the container is still there")
	}
	for _, call := range d.Calls() {
		if strings.HasPrefix(call, "OUTSIDE") {
			t.Fatalf("a request outside the base path: %q", d.Calls())
		}
	}
	if n := d.Conns(); n != 1 {
		t.Fatalf("%d connections, want 1", n)
	}
}

// proxyCaseEnv marks the child that runs a case of TestProxyEnv.
const proxyCaseEnv = "CASHPILOT_TEST_ENGINESESSION_PROXY_CASE"

// #8. dockerClient's transport follows HTTP_PROXY and HTTPS_PROXY to a tcp
// engine, and a session dials it directly, so the two could reach
// different engines. With the proxy variables set to a recorder, a session
// on a tcp engine fails with ErrProxied before it dials anything: neither
// the recorder nor the engine gets a connection. With NO_PROXY naming the
// engine, the SDK goes direct too, and the session lists and removes on
// the engine directly, on one connection. The engine is a fake on loopback
// reached under a TEST-NET address (WithDial), because net/http never
// proxies loopback. net/http reads the proxy variables once per process,
// so each case runs in a fresh one.
func TestProxyEnv(t *testing.T) {
	const far = "203.0.113.5:2375"
	for _, c := range []struct {
		name, noProxy string
		refused       bool
	}{
		{"proxied", "", true},
		{"proxied with another host in NO_PROXY", "198.51.100.9", true},
		{"NO_PROXY names the engine", "198.51.100.9," + strings.Split(far, ":")[0], false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if os.Getenv(proxyCaseEnv) == "" {
				inChild(t, "TestProxyEnv/"+strings.ReplaceAll(c.name, " ", "_"), proxyCaseEnv+"="+c.name)
				return
			}
			if os.Getenv(proxyCaseEnv) != c.name {
				t.Skip("another case's child")
			}
			engine := harness.NewDocker()
			defer engine.Close()
			engine.SetEngineID("engine-a", false)
			id := engine.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
			var conns atomic.Int32
			recorder := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
			}))
			recorder.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					conns.Add(1)
				}
			}
			recorder.Start()
			defer recorder.Close()
			cleanEnv(t)
			for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
				t.Setenv(key, recorder.URL)
			}
			t.Setenv("NO_PROXY", c.noProxy)
			t.Setenv("no_proxy", c.noProxy)
			t.Setenv("DOCKER_HOST", "tcp://"+far)
			tg, err := ResolveTarget()
			if err != nil {
				t.Fatal(err)
			}
			loop := strings.TrimPrefix(engine.Host(), "tcp://")
			var dials atomic.Int32
			dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
				dials.Add(1)
				if addr != far {
					return nil, fmt.Errorf("a dial to %s, not %s", addr, far)
				}
				var d net.Dialer
				return d.DialContext(ctx, network, loop)
			}
			s, err := Open(testCtx(t), tg, pass, WithDial(dial))
			if c.refused {
				if !errors.Is(err, ErrProxied) {
					t.Fatalf("Open = %v, want ErrProxied", err)
				}
				if n, d, e := conns.Load(), dials.Load(), engine.Conns(); n != 0 || d != 0 || e != 0 {
					t.Fatalf("the proxy got %d connections, the session dialled %d times, the engine got %d", n, d, e)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			ctx := testCtx(t)
			if _, err := s.Client().ContainerList(ctx, client.ContainerListOptions{All: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Client().ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true}); err != nil {
				t.Fatal(err)
			}
			if n := conns.Load(); n != 0 {
				t.Fatalf("the proxy got %d connections", n)
			}
			if _, ok := engine.Container(id); ok {
				t.Fatal("the container is still there")
			}
			if n := engine.Conns(); n != 1 {
				t.Fatalf("%d connections to the engine, want 1", n)
			}
		})
	}
}
