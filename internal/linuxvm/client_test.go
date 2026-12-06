package linuxvm

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/workerapi"
)

func targetFixture(t *testing.T) Target {
	t.Helper()
	tg, err := TargetOf(installFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	return tg
}

// keyFileFixture writes a key as root leaves it: this user's, mode 0400.
func keyFileFixture(t *testing.T, key string) string {
	t.Helper()
	if goruntime.GOOS == "windows" {
		t.Skip("worker.key's owner check needs a Unix uid")
	}
	p := filepath.Join(t.TempDir(), "worker.key")
	if err := os.WriteFile(p, []byte(key), 0o400); err != nil {
		t.Fatal(err)
	}
	return p
}

// fakeGuest is the guest's worker behind the veth: an httptest server that
// the client reaches through an injected dial, only once the transport has
// let the dial through for VN:8081.
type fakeGuest struct {
	srv   *httptest.Server
	mu    sync.Mutex
	auths []string
	paths []string
	dials []string
}

func newFakeGuest(t *testing.T, h http.HandlerFunc) *fakeGuest {
	t.Helper()
	g := &fakeGuest{}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.auths, g.paths = append(g.auths, r.Header.Get("Authorization")), append(g.paths, r.URL.Path)
		g.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGuest) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	g.mu.Lock()
	g.dials = append(g.dials, network+" "+addr)
	g.mu.Unlock()
	var d net.Dialer
	return d.DialContext(ctx, "tcp", g.srv.Listener.Addr().String())
}

func (g *fakeGuest) client(t *testing.T, keyPath string) *Client {
	t.Helper()
	tg := targetFixture(t)
	return NewClient(tg, keyPath, os.Getuid(), NewTransport(tg, g.dial))
}

func reply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

const statusReply = `{"name": "desktop-secure-vm", "client_id": "c-1", "docker_available": true, "ui_connected": false, "proxied_only": false, "container_count": 1, "running_count": 1}`

func TestClientReadsStatusWithTheKeyFreshEachTime(t *testing.T) {
	key1, key2 := keyFixture(t, 1), keyFixture(t, 2)
	path := keyFileFixture(t, key1)
	g := newFakeGuest(t, reply(200, statusReply))
	c := g.client(t, path)
	ws, err := c.Status(context.Background())
	if err != nil || ws.ClientID != "c-1" || !ws.DockerAvailable || ws.Name != "desktop-secure-vm" {
		t.Fatalf("Status = %+v, %v", ws, err)
	}
	// Root may make a new key; Desktop keeps no copy, so the next call reads it.
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(key2), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(g.auths) != 2 || g.auths[0] != "Bearer "+key1 || g.auths[1] != "Bearer "+key2 || g.paths[0] != "/api/status" {
		t.Fatalf("the worker saw %q on %q", g.auths, g.paths)
	}
	if len(g.dials) != 2 || g.dials[0] != "tcp4 10.213.0.6:8081" {
		t.Fatalf("dials %q, want tcp4 to VN:8081 only", g.dials)
	}
}

func TestClientTakesOnlyExactly200(t *testing.T) {
	path := keyFileFixture(t, keyFixture(t, 1))
	followed := false
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	t.Cleanup(elsewhere.Close)
	for _, status := range []int{201, 204, 301, 302, 307, 401, 404, 500, 503} {
		g := newFakeGuest(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", elsewhere.URL+"/api/status")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, statusReply)
		})
		if ws, err := g.client(t, path).Status(context.Background()); err == nil {
			t.Errorf("%d read as %+v", status, ws)
		}
	}
	if followed {
		t.Fatal("a redirect was followed, with the key")
	}
}

func TestClientRefusesAnIncompleteOrOversizeStatus(t *testing.T) {
	path := keyFileFixture(t, keyFixture(t, 1))
	// The control: a body right at the cap still reads.
	pad := strings.Repeat("x", maxReplyBytes-len(`{"client_id": "c-1", "docker_available": true, "name": ""}`))
	atCap := `{"client_id": "c-1", "docker_available": true, "name": "` + pad + `"}`
	if len(atCap) != maxReplyBytes {
		t.Fatalf("fixture is %d bytes", len(atCap))
	}
	if _, err := newFakeGuest(t, reply(200, atCap)).client(t, path).Status(context.Background()); err != nil {
		t.Fatalf("a body at the cap is refused: %v", err)
	}
	for name, body := range map[string]string{
		"over the cap":           atCap[:len(atCap)-1] + `x"}`,
		"no client id":           `{"docker_available": true}`,
		"empty client id":        `{"client_id": "", "docker_available": true}`,
		"no docker_available":    `{"client_id": "c-1"}`,
		"docker_available null":  `{"client_id": "c-1", "docker_available": null}`,
		"docker_available text":  `{"client_id": "c-1", "docker_available": "yes"}`,
		"trailing data":          statusReply + `{}`,
		"empty body":             ``,
		"a list":                 `[]`,
		"client id not a string": `{"client_id": 7, "docker_available": true}`,
	} {
		if ws, err := newFakeGuest(t, reply(200, body)).client(t, path).Status(context.Background()); err == nil {
			t.Errorf("%s: read as %+v", name, ws)
		}
	}
}

// /api/containers carries Docker's 12-hex short id; a 64-hex id is a deploy
// reply's and is refused here, as is any entry not named cashpilot-<slug>.
func TestContainersCarryShortIDsAndTheirOwnNames(t *testing.T) {
	path := keyFileFixture(t, keyFixture(t, 1))
	good := `[{"slug": "repocket", "name": "cashpilot-repocket", "status": "running", "image": "repocket/repocket:2", "container_id": "0123456789ab", "deployed_by": "desktop", "instance": 1, "cpu_percent": null}]`
	list, err := newFakeGuest(t, reply(200, good)).client(t, path).Containers(context.Background())
	if err != nil || len(list) != 1 || list[0].ContainerID != "0123456789ab" {
		t.Fatalf("Containers = %+v, %v", list, err)
	}
	if list, err := newFakeGuest(t, reply(200, `[]`)).client(t, path).Containers(context.Background()); err != nil || len(list) != 0 {
		t.Fatalf("an empty listing = %+v, %v", list, err)
	}
	for name, body := range map[string]string{
		"a full id":        strings.Replace(good, "0123456789ab", strings.Repeat("0123456789ab", 5)+"0123", 1),
		"upper-case hex":   strings.Replace(good, "0123456789ab", "0123456789AB", 1),
		"no id":            strings.Replace(good, `"container_id": "0123456789ab", `, ``, 1),
		"another name":     strings.Replace(good, `"name": "cashpilot-repocket"`, `"name": "repocket"`, 1),
		"a copy's name":    strings.Replace(good, `"name": "cashpilot-repocket"`, `"name": "cashpilot-repocket-2"`, 1),
		"no slug":          strings.Replace(good, `"slug": "repocket", `, ``, 1),
		"null":             `null`,
		"an object":        `{"containers": []}`,
		"trailing garbage": good + `]`,
	} {
		if list, err := newFakeGuest(t, reply(200, body)).client(t, path).Containers(context.Background()); err == nil {
			t.Errorf("%s: read as %+v", name, list)
		}
	}
}

func TestReadKeyRefusesAnythingButTheKeyRootMade(t *testing.T) {
	key := keyFixture(t, 7)
	path := keyFileFixture(t, key)
	if got, err := ReadKey(path, os.Getuid()); err != nil || got != key {
		t.Fatalf("ReadKey = %q, %v", got, err)
	}
	if _, err := ReadKey(path, os.Getuid()+1); !errors.Is(err, errBadKey) {
		t.Fatalf("a key owned by another uid: %v", err)
	}
	write := func(t *testing.T, content string, mode os.FileMode) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "worker.key")
		if err := os.WriteFile(p, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		// WriteFile's mode passes through the umask; Chmod does not, so a
		// group or world bit the case needs survives umask 077.
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, p := range map[string]string{
		"a trailing newline": write(t, key+"\n", 0o400),
		"42 characters":      write(t, key[:42], 0o400),
		"44 characters":      write(t, key+"A", 0o400),
		"padding":            write(t, key[:42]+"=", 0o400),
		"standard base64":    write(t, key[:42]+"+", 0o400),
		"group readable":     write(t, key, 0o440),
		"world readable":     write(t, key, 0o404),
		"missing":            filepath.Join(t.TempDir(), "worker.key"),
		"a folder":           t.TempDir(),
	} {
		if _, err := ReadKey(p, os.Getuid()); !errors.Is(err, errBadKey) {
			t.Errorf("%s: %v", name, err)
		}
	}
	link := filepath.Join(t.TempDir(), "worker.key")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadKey(link, os.Getuid()); !errors.Is(err, errBadKey) {
		t.Fatalf("a symlink to a good key: %v", err)
	}
	// No call goes out with a key Desktop refuses.
	g := newFakeGuest(t, reply(200, statusReply))
	if _, err := g.client(t, write(t, key+"\n", 0o400)).Status(context.Background()); err == nil || len(g.paths) != 0 {
		t.Fatalf("a bad key still called the worker: %v, %q", err, g.paths)
	}
}

func TestTheTargetComesOnlyFromInstallJSON(t *testing.T) {
	tg := targetFixture(t)
	if tg.URL != "http://10.213.0.6:8081" || tg.VH.String() != "10.213.0.5" || tg.VN.String() != "10.213.0.6" {
		t.Fatalf("target %+v", tg)
	}
	in := installFixture(t)
	in.NetBase, in.WorkerURL = "10.215.0", "http://10.215.0.6:8081"
	if tg, err := TargetOf(in); err != nil || tg.VN.String() != "10.215.0.6" {
		t.Fatalf("the third base: %+v, %v", tg, err)
	}
	for name, edit := range map[string]func(*Install){
		"another host":      func(in *Install) { in.WorkerURL = "http://10.213.0.2:8081" },
		"another port":      func(in *Install) { in.WorkerURL = "http://10.213.0.6:8080" },
		"https":             func(in *Install) { in.WorkerURL = "https://10.213.0.6:8081" },
		"a path":            func(in *Install) { in.WorkerURL = "http://10.213.0.6:8081/x" },
		"a public base":     func(in *Install) { in.NetBase, in.WorkerURL = "192.0.2", "http://192.0.2.6:8081" },
		"a four-part base":  func(in *Install) { in.NetBase, in.WorkerURL = "10.213.0.1", "http://10.213.0.1.6:8081" },
		"a big third octet": func(in *Install) { in.NetBase, in.WorkerURL = "10.213.100", "http://10.213.100.6:8081" },
		"an empty base":     func(in *Install) { in.NetBase = "" },
		"an octet over 255": func(in *Install) { in.NetBase, in.WorkerURL = "10.999.0", "http://10.999.0.6:8081" },
	} {
		in := installFixture(t)
		edit(&in)
		if tg, err := TargetOf(in); err == nil {
			t.Errorf("%s: %+v", name, tg)
		}
	}
}

// A request for any other address fails in the dial: workerapi reads that as
// "never reached the worker" (503, not Unknown), so nothing may still run.
func TestAWrongAddressIsADialErrorThatNeverRan(t *testing.T) {
	path := keyFileFixture(t, keyFixture(t, 1))
	g := newFakeGuest(t, reply(200, `{"exists": false, "expected_container": "none"}`))
	w, err := g.client(t, path).WorkerAPI()
	if err != nil {
		t.Fatal(err)
	}
	// The control: the same client reaches the guest at its target.
	if st, err := w.DeployState(context.Background(), "repocket"); err != nil || !st.Checked {
		t.Fatalf("DeployState at the target = %+v, %v", st, err)
	}
	w.BaseURL = "http://192.0.2.6:8081"
	_, err = w.DeployState(context.Background(), "repocket")
	var we *workerapi.Error
	if !errors.As(err, &we) || we.Status != 503 || we.Unknown {
		t.Fatalf("a wrong address gives %#v, want 503 and not Unknown", err)
	}
	if len(g.dials) != 1 {
		t.Fatalf("dials %q: the wrong address reached the dialer", g.dials)
	}
}

// Reads stop after ReadTimeout, dial included. Writes keep workerapi's own
// timeout: nothing on the transport or the http.Client caps them.
func TestReadsHaveTwoSecondsAndWritesDoNot(t *testing.T) {
	path := keyFileFixture(t, keyFixture(t, 1))
	g := newFakeGuest(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(ReadTimeout + 500*time.Millisecond):
		}
		w.WriteHeader(200)
		_, _ = io.WriteString(w, `{}`)
	})
	c := g.client(t, path)
	t0 := time.Now()
	if _, err := c.Status(context.Background()); err == nil {
		t.Fatal("a reply after the read deadline was read")
	}
	if took := time.Since(t0); took < ReadTimeout-200*time.Millisecond || took > ReadTimeout+time.Second {
		t.Fatalf("the read gave up after %v, want about %v", took, ReadTimeout)
	}
	w, err := c.WorkerAPI()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Command(context.Background(), "repocket", workerapi.CommandStop, 1, 10*time.Second); err != nil {
		t.Fatalf("a write that took longer than a read may failed: %v", err)
	}
}

// The child of TestClientIgnoresEnvProxy: HTTP_PROXY is set in its
// environment from the start, because Go reads the proxy variables once.
func TestClientIgnoresEnvProxyChild(t *testing.T) {
	if os.Getenv("LINUXVM_PROXY_CHILD") != "1" {
		t.Skip("runs only as TestClientIgnoresEnvProxy's child")
	}
	tg := targetFixture(t)
	var dialed []string
	errNoVeth := errors.New("no veth in this test")
	tr := NewTransport(tg, func(_ context.Context, network, addr string) (net.Conn, error) {
		dialed = append(dialed, network+" "+addr)
		return nil, errNoVeth
	})
	c := NewClient(tg, os.Getenv("LINUXVM_PROXY_KEY"), os.Getuid(), tr)
	if _, err := c.Status(context.Background()); !errors.Is(err, errNoVeth) {
		t.Fatalf("the VM client failed with %v, not at its own dial", err)
	}
	if len(dialed) != 1 || dialed[0] != "tcp4 10.213.0.6:8081" {
		t.Fatalf("the VM client dialed %q, not the worker itself", dialed)
	}
	// The control: the default workerapi client, in this same process, goes
	// through the proxy.
	ctl := &workerapi.Client{BaseURL: tg.URL, Key: "control"}
	if _, err := ctl.LegacyDeployTargetExists(context.Background(), "repocket"); err != nil {
		t.Fatalf("the default client did not reach the proxy: %v", err)
	}
}

func TestClientIgnoresEnvProxy(t *testing.T) {
	keyPath := keyFileFixture(t, keyFixture(t, 3))
	var mu sync.Mutex
	var seen []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.String()+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(proxy.Close)
	cmd := exec.Command(os.Args[0], "-test.run=^TestClientIgnoresEnvProxyChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), "LINUXVM_PROXY_CHILD=1", "LINUXVM_PROXY_KEY="+keyPath,
		"HTTP_PROXY="+proxy.URL, "http_proxy="+proxy.URL, "NO_PROXY=", "no_proxy=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "PASS") {
		t.Fatalf("the child did not run:\n%s", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || !strings.HasPrefix(seen[0], "GET http://10.213.0.6:8081/api/containers Bearer control") {
		t.Fatalf("the proxy saw %q; want the control's request only", seen)
	}
}

// fullID is a 64-hex container id built at run time.
func fullID(n byte) string { return strings.Repeat(string("0123456789abcdef"[n%16]), 64) }

// A checked deploy answers only once its container runs, which takes longer
// than a read may. The deploy still succeeds: no read deadline is on it.
func TestDeployOutlivesReadTimeout(t *testing.T) {
	path := keyFileFixture(t, keyFixture(t, 1))
	id := fullID(7)
	g := newFakeGuest(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(ReadTimeout + 500*time.Millisecond):
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status": "deployed", "container_id": "`+id+`"}`)
	})
	t0 := time.Now()
	res, err := g.client(t, path).DeployChecked(context.Background(), "repocket", workerapi.DeploySpec{Image: "repocket/repocket:2", ExpectedContainer: workerapi.NoContainer}, 30*time.Second)
	if err != nil || res.ContainerID != id {
		t.Fatalf("DeployChecked = %+v, %v after %v", res, err, time.Since(t0))
	}
	if g.paths[0] != "/api/containers/repocket/deploy-checked" {
		t.Fatalf("the deploy went to %q", g.paths)
	}
}

// A deploy reply must name the container with its full Docker ID. Anything
// else is not a success the page can record: it reads as unknown, so Place
// keeps its record and says the earner may still run.
func TestDeployNeedsAFullContainerID(t *testing.T) {
	path := keyFileFixture(t, keyFixture(t, 1))
	for name, id := range map[string]string{
		"none":     workerapi.NoContainer,
		"short id": "0123456789ab",
		"upper":    strings.ToUpper(fullID(10)),
		"65 hex":   fullID(1) + "1",
	} {
		g := newFakeGuest(t, reply(200, `{"status": "deployed", "container_id": "`+id+`"}`))
		_, err := g.client(t, path).DeployChecked(context.Background(), "repocket", workerapi.DeploySpec{}, 10*time.Second)
		var werr *workerapi.Error
		if !errors.As(err, &werr) || !werr.Unknown {
			t.Errorf("%s: DeployChecked = %v, want an unknown outcome", name, err)
		}
	}
}

// DeployState is a read: a worker that stalls past ReadTimeout fails it at
// about 2 s, though workerapi's own default is 30 s.
func TestDeployStateUsesReadTimeout(t *testing.T) {
	path := keyFileFixture(t, keyFixture(t, 1))
	g := newFakeGuest(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(3 * time.Second):
		}
		_, _ = io.WriteString(w, `{"exists": false, "expected_container": "none"}`)
	})
	t0 := time.Now()
	if st, err := g.client(t, path).DeployState(context.Background(), "repocket"); err == nil {
		t.Fatalf("a stalled state read = %+v", st)
	}
	if took := time.Since(t0); took < ReadTimeout-200*time.Millisecond || took > ReadTimeout+700*time.Millisecond {
		t.Fatalf("the state read gave up after %v, want about %v", took, ReadTimeout)
	}
	// The control: an answer in time reads.
	g = newFakeGuest(t, reply(200, `{"exists": false, "expected_container": "none"}`))
	if st, err := g.client(t, path).DeployState(context.Background(), "repocket"); err != nil || !st.Checked || st.Exists || st.Container != workerapi.NoContainer {
		t.Fatalf("DeployState = %+v, %v", st, err)
	}
}

// The typed DELETE: only a 200 that says removed with no proxied_error is
// done. Every other answer keeps its status.
func TestRemoveTyped(t *testing.T) {
	key := keyFixture(t, 1)
	path := keyFileFixture(t, key)
	g := newFakeGuest(t, reply(200, `{"status": "removed", "removed": ["cashpilot-repocket"], "extra_instances": []}`))
	rr, err := g.client(t, path).Remove(context.Background(), "repocket")
	if err != nil || !rr.Removed || rr.Status != 200 || rr.ProxiedError != "" {
		t.Fatalf("a clean removal = %+v, %v", rr, err)
	}
	if g.auths[0] != "Bearer "+key || g.paths[0] != "/api/containers/repocket" {
		t.Fatalf("the worker saw %q on %q", g.auths, g.paths)
	}
	if rr, err := newFakeGuest(t, reply(200, `{"status": "removed", "proxied_error": null}`)).client(t, path).Remove(context.Background(), "repocket"); err != nil || !rr.Removed {
		t.Fatalf("a null proxied_error = %+v, %v", rr, err)
	}
	for name, body := range map[string]string{
		"proxied_error":       `{"status": "removed", "proxied_error": "the tunnel  of proxy 3\nis still there"}`,
		"empty proxied_error": `{"status": "removed", "proxied_error": ""}`,
		"another status":      `{"status": "kept"}`,
		"no status":           `{}`,
	} {
		rr, err := newFakeGuest(t, reply(200, body)).client(t, path).Remove(context.Background(), "repocket")
		if err != nil || rr.Removed || rr.Status != 200 {
			t.Errorf("%s: %+v, %v", name, rr, err)
		}
		if name == "proxied_error" && rr.ProxiedError != "the tunnel of proxy 3 is still there" {
			t.Errorf("proxied_error read as %q", rr.ProxiedError)
		}
	}
	for _, status := range []int{404, 409, 500, 502} {
		rr, err := newFakeGuest(t, reply(status, `{"detail": "Not Found"}`)).client(t, path).Remove(context.Background(), "repocket")
		if err == nil || rr.Removed || rr.Status != status {
			t.Errorf("%d: %+v, %v", status, rr, err)
		}
	}
	big := `{"status": "removed", "x": "` + strings.Repeat("x", maxReplyBytes) + `"}`
	if rr, err := newFakeGuest(t, reply(200, big)).client(t, path).Remove(context.Background(), "repocket"); err == nil || rr.Removed {
		t.Fatalf("an oversized body = %+v, %v", rr, err)
	}
}
