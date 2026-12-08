package runtime

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// The one-location gate of the Linux Secure VM (docs/design/secure-linux-vm.md,
// "The one-location gate"). While root's install.json names this user in any
// phase but removed, Desktop never creates or starts an allowlisted earner on
// this computer. Every Docker client comes from dockerClient, which adds the
// gate as a request hook on every branch, so every host path meets it without
// a call of its own: deploys, starts, copies, proxied copies, set-aside
// put-backs, the fence-gated start, the LAN fence's reattach, auto-restart and
// a joined server's commands.
//
// The hook sees the method, the path and the query, never the body. So a
// create is refused by its name, and a start, restart or unpause by an
// inspect of the container, through the same client. That inspect is a GET,
// which the gate always lets through.
//
// The logic has no build tag, so its tests run on every computer. Only
// Linux turns it on (securevm_gate_linux.go).

// ErrInSecureVM is the gate's refusal. errors.Is finds it through the
// client's "error during connect" wrapping.
var ErrInSecureVM = errors.New("can run only in this computer's Secure VM")

// InSecureVMError is the gate's refusal of one container, in the user's words.
type InSecureVMError struct{ Name string }

func (e *InSecureVMError) Error() string {
	return i18n.T("go.runtime.inSecureVM", "name", e.Name)
}

// Is makes errors.Is(err, ErrInSecureVM) true.
func (e *InSecureVMError) Is(target error) bool { return target == ErrInSecureVM }

// SecureVMRefusal is the gate's refusal inside err, without the client's
// "error during connect" words around it, and whether there is one.
func SecureVMRefusal(err error) (*InSecureVMError, bool) {
	var refusal *InSecureVMError
	if errors.As(err, &refusal) {
		return refusal, true
	}
	return nil, false
}

// gateConfig is where the gate reads install.json, for which user, and
// whether it runs at all.
type gateConfig struct {
	on   bool
	path string
	uid  func() int
}

var secureVMGate atomic.Pointer[gateConfig]

func init() {
	secureVMGate.Store(&gateConfig{on: secureVMGateOn, path: allow.InstallFile, uid: os.Getuid})
}

// SetSecureVMGateForTest turns the gate on and points it at path, for tests
// in other packages. It is a Go function, never an environment variable, so
// nothing outside a test binary can move the gate. It panics outside tests.
func SetSecureVMGateForTest(path string) (restore func()) {
	if !testing.Testing() {
		panic("SetSecureVMGateForTest outside a test")
	}
	old := secureVMGate.Load()
	secureVMGate.Store(&gateConfig{on: true, path: path, uid: os.Getuid})
	return func() { secureVMGate.Store(old) }
}

// installSeen is called once per new install_id the gate reads while closed
// (SetSecureVMInstallSeen). The sweep of host copies hangs on it.
var (
	installSeen     atomic.Pointer[func(string)]
	installSeenOnce sync.Map
)

// SetSecureVMInstallSeen makes the gate call fn, in its own goroutine, the
// first time this process reads a closed install.json with a new
// install_id. The window and the --daemon helper both register it.
func SetSecureVMInstallSeen(fn func(installID string)) {
	if fn == nil {
		installSeen.Store(nil)
		return
	}
	installSeen.Store(&fn)
}

// notifyInstall calls the install_id hook once per id.
func notifyInstall(id string) {
	fn := installSeen.Load()
	if id == "" || fn == nil {
		return
	}
	if _, seen := installSeenOnce.LoadOrStore(id, true); !seen {
		go (*fn)(id)
	}
}

// The calls the gate looks at. The client puts /v1.NN, and maybe a base
// path, in front; /exec/{id}/start and /containers/{id}/update never match.
var (
	gatedCreate = regexp.MustCompile(`(^|/)containers/create$`)
	gatedStart  = regexp.MustCompile(`(^|/)containers/([^/]+)/(start|restart|unpause)$`)
)

// gateInspectTimeout bounds the inspect behind a start.
const gateInspectTimeout = 10 * time.Second

// gate is one client's hook. cli is the client it belongs to, set before
// the client is handed out (bind). pins is set when the client dials
// through the engine pin (pinDial), which a pinned request needs. sock is
// the socket file the client sends each request through, nil to dial its
// address, and tls is the client's TLS config, nil without TLS.
type gate struct {
	cli  *client.Client
	pins bool
	// base is the dial the client's own transport makes (clientDial).
	base dialFunc
	sock *pinnedSocket
	tls  *tls.Config
	// tlsTr is the transport tlsClient gave the client, whose TLS
	// connections pinDial routes through dialTLS.
	tlsTr *http.Transport
}

// bind ties the gate to the client dockerClient built.
func (g *gate) bind(cli *client.Client, err error) (*client.Client, error) {
	if err != nil {
		return nil, err
	}
	g.cli = cli
	return cli, nil
}

// check is the request hook. It never holds a lock across the inspect.
func (g *gate) check(req *http.Request) error {
	cfg := secureVMGate.Load()
	if !cfg.on || req.Method != http.MethodPost {
		return nil
	}
	create := gatedCreate.MatchString(req.URL.Path)
	m := gatedStart.FindStringSubmatch(req.URL.Path)
	if !create && m == nil {
		return nil
	}
	st := allow.ReadGate(cfg.path, cfg.uid())
	if !st.Closed {
		return nil
	}
	if st.Owned {
		// Only an install.json this user owns starts the sweep; the gate
		// refuses all the same.
		notifyInstall(st.InstallID)
	}
	if create {
		// An unnamed create passes: its start meets the inspect below.
		if name := req.URL.Query().Get("name"); name != "" {
			if _, ok := allow.NameSlug(name); ok {
				return &InSecureVMError{Name: strings.TrimPrefix(name, "/")}
			}
		}
		return nil
	}
	ref := m[2]
	if _, ok := allow.NameSlug(ref); ok {
		return &InSecureVMError{Name: ref}
	}
	if g.cli == nil {
		return &InSecureVMError{Name: ref}
	}
	ctx, cancel := context.WithTimeout(req.Context(), gateInspectTimeout)
	defer cancel()
	r, err := g.cli.ContainerInspect(ctx, ref, client.ContainerInspectOptions{})
	if err != nil {
		// A container the gate cannot read might be an earner.
		return &InSecureVMError{Name: ref}
	}
	var labels map[string]string
	image := ""
	if r.Container.Config != nil {
		labels, image = r.Container.Config.Labels, r.Container.Config.Image
	}
	name := strings.TrimPrefix(r.Container.Name, "/")
	if _, ok := allow.IsHostCopy(labels, name, image); ok {
		if name == "" {
			name = ref
		}
		return &InSecureVMError{Name: name}
	}
	return nil
}
