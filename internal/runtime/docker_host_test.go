//go:build !windows

package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/dockerhost"
	"github.com/GeiserX/CashPilot-Desktop/internal/enginesession"
	"github.com/moby/moby/client"
)

// dockerHostEnv clears every input the resolver reads and returns a short temp
// home: macOS caps a socket path at 104 bytes and its TempDir is long.
func dockerHostEnv(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cpdh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	for _, key := range []string{"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "COLIMA_HOME", "XDG_RUNTIME_DIR", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH"} {
		t.Setenv(key, "")
	}
	// An empty runtime dir, not an unset one: unset falls back to /run/user/<uid>
	// on Linux, where a real rootless Docker or Podman socket could answer.
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	saved := dockerhost.DefaultSocket
	dockerhost.DefaultSocket = filepath.Join(home, "no-default.sock")
	t.Cleanup(func() { dockerhost.DefaultSocket = saved })
	return home
}

// writeContext stores a context the way the docker CLI does.
func writeContext(t *testing.T, home, name, host string, current bool) {
	t.Helper()
	writeContextTLS(t, home, name, host, false, current)
}

// writeContextTLS is writeContext with the context's SkipTLSVerify, and returns
// the folder the context's TLS files go in.
func writeContextTLS(t *testing.T, home, name, host string, skipVerify, current bool) string {
	t.Helper()
	sum := sha256.Sum256([]byte(name))
	dir := filepath.Join(home, ".docker", "contexts", "meta", hex.EncodeToString(sum[:]))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	meta := `{"Name":"` + name + `","Metadata":{},"Endpoints":{"docker":{"Host":"` + host + `","SkipTLSVerify":` + strconv.FormatBool(skipVerify) + `}}}`
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	if current {
		cfg := `{"auths":{},"currentContext":"` + name + `"}`
		if err := os.WriteFile(filepath.Join(home, ".docker", "config.json"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tls := filepath.Join(home, ".docker", "contexts", "tls", hex.EncodeToString(sum[:]), "docker")
	if err := os.MkdirAll(tls, 0o755); err != nil {
		t.Fatal(err)
	}
	return tls
}

// fakeEngine serves /_ping on a unix socket, so the client can be shown to reach it.
func fakeEngine(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.47")
		w.Header().Set("Ostype", "linux")
		_, _ = w.Write([]byte("OK"))
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { srv.Close() })
}

func pingDefaultClient(t *testing.T) error {
	t.Helper()
	cli, err := dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	_, err = cli.Ping(context.Background(), client.PingOptions{})
	return err
}

// A stock colima install: no DOCKER_HOST, no /var/run/docker.sock, and the
// current context "colima" pointing at ~/.colima/default/docker.sock. The app,
// started from the Finder, must reach that engine as the docker CLI does.
func TestDockerClientFollowsTheCurrentContext(t *testing.T) {
	home := dockerHostEnv(t)
	sock := filepath.Join(home, "vm", "docker.sock")
	fakeEngine(t, sock)
	writeContext(t, home, "colima", "unix://"+sock, true)

	if err := pingDefaultClient(t); err != nil {
		t.Fatalf("the client did not reach the current context's engine: %v", err)
	}
	if ep := dockerhost.Resolve(); ep.Context != "colima" || ep.Host != "unix://"+sock {
		t.Fatalf("resolved %+v, want context colima at %s", ep, sock)
	}

	// DOCKER_CONTEXT wins over config.json, as in the CLI.
	writeContext(t, home, "other", "unix:///nowhere/docker.sock", false)
	t.Setenv("DOCKER_CONTEXT", "other")
	if got := dockerhost.Resolve().Host; got != "unix:///nowhere/docker.sock" {
		t.Fatalf("DOCKER_CONTEXT=other resolved %q", got)
	}

	// DOCKER_HOST wins over every context.
	t.Setenv("DOCKER_HOST", "unix:///from/env.sock")
	cli, err := dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	if got := cli.DaemonHost(); got != "unix:///from/env.sock" {
		t.Fatalf("DaemonHost = %q with DOCKER_HOST set", got)
	}
}

// With the default context and no default socket, the client tries the sockets
// colima, Docker Desktop and rootless Docker leave in the home folder.
func TestDockerClientFindsARuntimeSocketInTheHomeFolder(t *testing.T) {
	cases := []struct {
		name string
		rel  string
	}{
		{"colima default profile", ".colima/default/docker.sock"},
		{"colima before profiles", ".colima/docker.sock"},
		{"another colima profile", ".colima/work/docker.sock"},
		{"Docker Desktop on macOS", ".docker/run/docker.sock"},
		{"Docker Desktop on Linux", ".docker/desktop/docker.sock"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := dockerHostEnv(t)
			fakeEngine(t, filepath.Join(home, tc.rel))
			if err := pingDefaultClient(t); err != nil {
				t.Fatalf("the client did not reach %s: %v", tc.rel, err)
			}
		})
	}

	t.Run("rootless Docker", func(t *testing.T) {
		home := dockerHostEnv(t)
		t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "run"))
		fakeEngine(t, filepath.Join(home, "run", "docker.sock"))
		if err := pingDefaultClient(t); err != nil {
			t.Fatalf("the client did not reach the rootless socket: %v", err)
		}
	})

	t.Run("the default socket keeps the client's default", func(t *testing.T) {
		home := dockerHostEnv(t)
		dockerhost.DefaultSocket = filepath.Join(home, "default.sock")
		fakeEngine(t, dockerhost.DefaultSocket)
		fakeEngine(t, filepath.Join(home, ".colima", "default", "docker.sock"))
		if got := dockerhost.Resolve().Host; got != "" {
			t.Fatalf("resolved %q while the default socket exists, want the client's default", got)
		}
	})

	t.Run("nothing found keeps the client's default", func(t *testing.T) {
		dockerHostEnv(t)
		if got := dockerhost.Resolve().Host; got != "" {
			t.Fatalf("resolved %q with no socket anywhere", got)
		}
	})
}

// A current context that connects over ssh is refused with words that name it.
// Falling back to a local colima or Docker Desktop socket would run the earners on
// this computer while the user's docker CLI points at another machine.
func TestAnSSHContextIsRefusedNotSwappedForALocalSocket(t *testing.T) {
	home := dockerHostEnv(t)
	writeContext(t, home, "nas", "ssh://me@nas", true)
	fakeEngine(t, filepath.Join(home, ".colima", "default", "docker.sock"))

	var ssh *SSHContextError
	if _, err := dockerClient(); !errors.As(err, &ssh) || ssh.Context != "nas" {
		t.Fatalf("dockerClient = %v, want the ssh context refused", err)
	}
	st := NewDockerProvider().Status(context.Background())
	if st.Available || st.Reason != ReasonUnreachable || !strings.Contains(st.Message, "context nas connects over ssh") || st.Context != "nas" {
		t.Fatalf("Status = %+v, want the ssh context named as unusable", st)
	}
}

// A tcp context that does not answer gets the unreachable-endpoint words, as a
// DOCKER_HOST that does not answer does, not the local "start your runtime" text.
func TestATCPContextThatDoesNotAnswerIsUnreachable(t *testing.T) {
	home := dockerHostEnv(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	writeContext(t, home, "box", "tcp://"+addr, true)

	st := NewDockerProvider().Status(context.Background())
	if st.Reason != ReasonUnreachable || !strings.Contains(st.Message, "your Docker context names") {
		t.Fatalf("Status = %+v, want the unreachable-endpoint words", st)
	}
}

// A tcp context with SkipTLSVerify reaches an engine whose certificate this
// computer does not trust, as the docker CLI does. Its cert.pem without a key.pem
// is left out instead of failing the client.
func TestATCPContextHonoursSkipTLSVerify(t *testing.T) {
	home := dockerHostEnv(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.47")
		_, _ = w.Write([]byte("OK"))
	}))
	t.Cleanup(srv.Close)
	tls := writeContextTLS(t, home, "box", "tcp://"+strings.TrimPrefix(srv.URL, "https://"), true, true)
	if err := os.WriteFile(filepath.Join(tls, "cert.pem"), []byte("a certificate without its key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := pingDefaultClient(t); err != nil {
		t.Fatalf("the client did not reach the context's TLS engine: %v", err)
	}
}

// The TLS of DOCKER_CERT_PATH works on any host the client takes, with the
// transport's own TLS dial. An https:// engine answers, and a host that
// cannot be reached fails the request with an error, never a crash of the
// process.
func TestEnvTLSOnEveryHost(t *testing.T) {
	home := dockerHostEnv(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Api-Version", "1.47")
		_, _ = w.Write([]byte("OK"))
	}))
	t.Cleanup(srv.Close)
	certs := filepath.Join(home, "certs")
	if err := os.MkdirAll(certs, 0o700); err != nil {
		t.Fatal(err)
	}
	writeDockerCerts(t, certs)
	t.Setenv("DOCKER_CERT_PATH", certs)
	t.Setenv("DOCKER_API_VERSION", "")
	t.Setenv("DOCKER_HOST", srv.URL)
	if err := pingDefaultClient(t); err != nil {
		t.Fatalf("%s with DOCKER_CERT_PATH: %v", srv.URL, err)
	}
	for _, host := range []string{"http://127.0.0.1:1", "npipe:////./pipe/cashpilot_no_engine"} {
		t.Setenv("DOCKER_HOST", host)
		cli, err := dockerClient()
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err = cli.Ping(ctx, client.PingOptions{})
		cancel()
		cli.Close()
		if err == nil {
			t.Fatalf("%s with DOCKER_CERT_PATH answered a ping", host)
		}
	}
}

// httpsCaseEnv names the DOCKER_TLS_VERIFY of the child that runs one case
// of TestNewDockerClientHTTPSCertPathFirstRequest.
const httpsCaseEnv = "CASHPILOT_TEST_RUNTIME_HTTPS_VERIFY"

// NewDockerClient with DOCKER_HOST=https://127.0.0.1:<port> and
// DOCKER_CERT_PATH, with DOCKER_TLS_VERIFY set and empty, sends its first
// request, a remove, to the engine with that TLS: the engine checks the
// client's certificate, and the container goes. Each case runs in a process
// of its own, so the request is the first on a fresh client and transport,
// and a crash fails the case instead of the whole run.
func TestNewDockerClientHTTPSCertPathFirstRequest(t *testing.T) {
	if verify, ok := os.LookupEnv(httpsCaseEnv); ok {
		httpsFirstRequest(t, verify)
		return
	}
	for _, verify := range []string{"1", ""} {
		t.Run("DOCKER_TLS_VERIFY="+verify, func(t *testing.T) {
			name := "TestNewDockerClientHTTPSCertPathFirstRequest"
			cmd := exec.Command(os.Args[0], "-test.run=^"+name+"$", "-test.count=1", "-test.v")
			cmd.Env = append(os.Environ(), httpsCaseEnv+"="+verify)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if !strings.Contains(string(out), "--- PASS: "+name) {
				t.Fatalf("the child ran no case:\n%s", out)
			}
		})
	}
}

// httpsFirstRequest is one case of
// TestNewDockerClientHTTPSCertPathFirstRequest, in the child.
func httpsFirstRequest(t *testing.T, verify string) {
	home := dockerHostEnv(t)
	certs := filepath.Join(home, "certs")
	if err := os.MkdirAll(certs, 0o700); err != nil {
		t.Fatal(err)
	}
	d, err := harness.NewDockerTLSCA(certs)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	id := d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running"})
	t.Setenv("DOCKER_HOST", "https://"+strings.TrimPrefix(d.Host(), "tcp://"))
	t.Setenv("DOCKER_CERT_PATH", certs)
	t.Setenv("DOCKER_TLS_VERIFY", verify)
	t.Setenv("DOCKER_API_VERSION", "")
	cli, err := NewDockerClient()
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.Container(id); ok {
		t.Fatal("the container is still there")
	}
}

// Every call that opens a client refuses an ssh context too: reading a
// container's logs must not fall back to a local engine either.
func TestLogsMatchingRefusesAnSSHContext(t *testing.T) {
	home := dockerHostEnv(t)
	writeContext(t, home, "nas", "ssh://me@nas", true)
	var ssh *SSHContextError
	if _, err := NewDockerProvider().LogsMatching(context.Background(), "honeygain", time.Hour, regexp.MustCompile("."), 10); !errors.As(err, &ssh) {
		t.Fatalf("LogsMatching = %v, want the ssh context refused", err)
	}
}

// A tcp context whose ca.pem holds no certificate fails the client with words
// that name the context, instead of a client that skips the check.
func TestATCPContextWithABrokenCAFailsTheClient(t *testing.T) {
	home := dockerHostEnv(t)
	dir := writeContextTLS(t, home, "box", "tcp://10.0.0.5:2376", false, true)
	if err := os.WriteFile(filepath.Join(dir, "ca.pem"), []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dockerClient(); err == nil || !strings.Contains(err.Error(), "TLS files of the Docker context box") {
		t.Fatalf("dockerClient = %v, want the broken TLS files named", err)
	}
}

// With no docker on the PATH, as for an app started from the Finder, the status
// names the context the client resolved itself.
func TestDockerContextWithoutTheCLI(t *testing.T) {
	home := dockerHostEnv(t)
	writeContext(t, home, "colima", "unix:///nowhere/docker.sock", true)
	t.Setenv("PATH", t.TempDir())
	if got := dockerContext(); got != "colima" {
		t.Fatalf("dockerContext = %q, want colima from the context store", got)
	}
}

// The host-copy list's session speaks to an engine as dockerClient's client
// does: with DOCKER_HOST unset, a tcp context that stores no TLS reaches a
// TLS engine with DOCKER_CERT_PATH's, DOCKER_TLS_VERIFY set or empty, an
// http:// DOCKER_HOST is tcp://, and a context's own TLS wins over
// DOCKER_CERT_PATH's. In each case both list the engine's copy, or the
// sweep would read nothing on the engine Desktop runs on.
func TestSessionSpeaksAsDockerClient(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(t *testing.T, home, addr, certs string)
	}{
		{"a tcp context with no TLS, DOCKER_TLS_VERIFY=1", func(t *testing.T, home, addr, certs string) {
			writeContext(t, home, "remote", "tcp://"+addr, true)
			t.Setenv("DOCKER_CERT_PATH", certs)
			t.Setenv("DOCKER_TLS_VERIFY", "1")
		}},
		{"a tcp context with no TLS, DOCKER_TLS_VERIFY empty", func(t *testing.T, home, addr, certs string) {
			writeContext(t, home, "remote", "tcp://"+addr, true)
			t.Setenv("DOCKER_CERT_PATH", certs)
		}},
		{"an http DOCKER_HOST", func(t *testing.T, home, addr, certs string) {
			t.Setenv("DOCKER_HOST", "http://"+addr)
			t.Setenv("DOCKER_CERT_PATH", certs)
			t.Setenv("DOCKER_TLS_VERIFY", "1")
		}},
		{"a tcp context with its own TLS", func(t *testing.T, home, addr, certs string) {
			dir := writeContextTLS(t, home, "remote", "tcp://"+addr, false, true)
			for _, f := range []string{"ca.pem", "cert.pem", "key.pem"} {
				data, err := os.ReadFile(filepath.Join(certs, f))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, f), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// Another CA and client certificate, which the engine refuses.
			other := filepath.Join(home, "other")
			if err := os.MkdirAll(other, 0o700); err != nil {
				t.Fatal(err)
			}
			o, err := harness.NewDockerTLSCA(other)
			if err != nil {
				t.Fatal(err)
			}
			o.Close()
			t.Setenv("DOCKER_CERT_PATH", other)
			t.Setenv("DOCKER_TLS_VERIFY", "1")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := dockerHostEnv(t)
			certs := filepath.Join(home, "certs")
			if err := os.MkdirAll(certs, 0o700); err != nil {
				t.Fatal(err)
			}
			d, err := harness.NewDockerTLSCA(certs)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			d.SetEngineID("engine-a", false)
			d.Seed(harness.Container{Name: "cashpilot-repocket", Image: "repocket/repocket:1", State: "running",
				Labels: map[string]string{"cashpilot.managed": "true"}})
			c.set(t, home, strings.TrimPrefix(d.Host(), "tcp://"), certs)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cli, err := dockerClient()
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()
			if got, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true}); err != nil || len(got.Items) != 1 {
				t.Fatalf("dockerClient listed %+v, %v", got.Items, err)
			}
			tg, err := enginesession.ResolveTarget()
			if err != nil {
				t.Fatal(err)
			}
			defer tg.Close()
			s, err := openSession(ctx, tg)
			if err != nil {
				t.Fatalf("the session: %v", err)
			}
			defer s.Close()
			if got, err := s.Client().ContainerList(ctx, client.ContainerListOptions{All: true}); err != nil || len(got.Items) != 1 {
				t.Fatalf("the session listed %+v, %v", got.Items, err)
			}
		})
	}
}
