package enginesession

import (
	"context"
	"crypto/tls"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/go-connections/tlsconfig"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
)

// pass is a request hook that lets every request through, as the Secure VM
// gate does for the requests these tests send.
func pass(*http.Request) error { return nil }

// testCtx is a context bounded well past every bound of Open.
func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// cleanEnv clears every variable ResolveTarget and the SDK read, so the
// developer's own Docker setup never leaks into a test.
func cleanEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY", "DOCKER_API_VERSION",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy"} {
		t.Setenv(key, "")
	}
	t.Setenv("DOCKER_CONFIG", t.TempDir())
}

// shortDir is a folder with a path short enough for a unix socket on
// macOS, removed when the test ends. Every caller makes a unix socket
// engine there, so on Windows it skips the test: Desktop reaches an engine
// on a unix socket only on Linux and macOS (the sweep that holds socket
// files is Linux-only), and Windows has no /tmp.
func shortDir(t *testing.T) string {
	t.Helper()
	skipUnixOnWindows(t)
	dir, err := os.MkdirTemp("/tmp", "es")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// skipUnixOnWindows skips a case that needs an engine on a unix socket.
func skipUnixOnWindows(t *testing.T) {
	t.Helper()
	if goruntime.GOOS == "windows" {
		t.Skip("an engine on a unix socket: Desktop reaches one only on Linux and macOS")
	}
}

// unixEngine is a fake engine giving id on a unix socket, and the Target
// that holds its socket file.
func unixEngine(t *testing.T, id string) (*harness.Docker, Target) {
	t.Helper()
	d, err := harness.NewDockerUnix(filepath.Join(shortDir(t), "docker.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.SetEngineID(id, false)
	tg, err := SocketTarget(strings.TrimPrefix(d.Host(), "unix://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tg.Close() })
	return d, tg
}

// tcpEngine is a fake engine giving id on loopback tcp, and its Target.
func tcpEngine(t *testing.T, id string) (*harness.Docker, Target) {
	t.Helper()
	d := harness.NewDocker()
	t.Cleanup(d.Close)
	d.SetEngineID(id, false)
	tg, err := hostTarget(d.Host(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return d, tg
}

// tlsEngine is a fake engine giving id behind verified TLS, and its Target
// with the client certificate the fake checks.
func tlsEngine(t *testing.T, id string) (*harness.Docker, Target) {
	t.Helper()
	dir := t.TempDir()
	d, err := harness.NewDockerTLSCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.SetEngineID(id, false)
	cfg, err := tlsconfig.Client(tlsconfig.Options{
		CAFile: filepath.Join(dir, "ca.pem"), CertFile: filepath.Join(dir, "cert.pem"), KeyFile: filepath.Join(dir, "key.pem"),
		MinVersion: tls.VersionTLS12,
	})
	if err != nil {
		t.Fatal(err)
	}
	tg, err := hostTarget(d.Host(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return d, tg
}

// engines are the three ways a session reaches an engine.
var engines = []struct {
	name string
	open func(t *testing.T, id string) (*harness.Docker, Target)
}{
	{"unix", unixEngine},
	{"tcp", tcpEngine},
	{"tls", tlsEngine},
}

// open is a session on tg, which must open.
func open(t *testing.T, tg Target) *Session {
	t.Helper()
	s, err := Open(testCtx(t), tg, pass)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// deletes are the DELETE calls d was sent.
func deletes(d *harness.Docker) []string {
	var out []string
	for _, c := range d.Calls() {
		if strings.HasPrefix(c, "DELETE ") {
			out = append(out, c)
		}
	}
	return out
}

// openCalls are the calls Open sends to an engine that gives its ID.
var openCalls = []string{"HEAD /_ping", "GET /info", "GET /info"}

// sameCalls fails t unless d was sent exactly want.
func sameCalls(t *testing.T, d *harness.Docker, want ...string) {
	t.Helper()
	if got := d.Calls(); !slices.Equal(got, want) {
		t.Fatalf("calls %q, want %q", got, want)
	}
}

// inChild runs the test named name again in a process of its own, with
// env set there, and fails t with the child's output when it fails. A
// child is how a test gets a fresh net/http (it reads the proxy variables
// once per process) and a first request on a fresh client.
func inChild(t *testing.T, name string, env ...string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+name+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: "+name) {
		t.Fatalf("the child ran no case:\n%s", out)
	}
}
