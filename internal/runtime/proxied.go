package runtime

// Proxied copies of a service: one earner that can only leave through a proxy. This
// ports the CashPilot worker's app/proxy_tunnel.py (GeiserX/CashPilot docs/proxies.md).
//
// A proxied copy is two containers:
//
//   - a tunnel sidecar from CashPilot's own pinned image (drumsergio/cashpilot-tunnel).
//     Its entrypoint drops every packet that is not tunnel traffic before it starts
//     the tunnel, so the proxy is the only way out of its network namespace;
//   - the earner, created with network_mode container:<sidecar>. It has no interface
//     of its own. If the proxy, the tunnel process or the sidecar dies, it has nowhere
//     to send a packet.
//
// An earner that needs NET_ADMIN, NET_RAW or /dev/net/tun never joins a namespace that
// holds a tunnel's firewall: it could rewrite that firewall or send packets past it.
// It gets an isolated tunnel instead (docs/proxies.md "Copies that need NET_ADMIN or
// NET_RAW"), and only once its owner ticks each need:
//
//   - the tunnel it joins runs cp-inner (settings key role=inner) and sits only on an
//     internal network of its own with no parent interface, so its only route is to
//   - the gate, a normal cp-tunnel (key gate=1) on the bridge and on that network,
//     whose firewall forwards what the copy sends into the tunnel and nowhere else.
//
// The gate is made new every time the tunnel starts, and goes with it.
//
// Every tunnel and gate runs cp-watch. When it trips, the container exits with
// TripExit. No tunnel has a restart policy, so Docker never starts a tripped one
// again: the app starts a tunnel that is down while its copy should run, and never a
// tripped one, which waits for its owner's Start.
//
// Secrets: the proxy URL parts or the Tailscale auth key go into the sidecar as files
// in an anonymous volume, copied in between create and start. They are never in a
// label, the environment or the command Docker records, so docker inspect shows only
// the mount. Nothing here logs a proxy spec, and errors pass through redact before
// they leave this file.

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/proxies"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

const (
	// LabelProxy is the proxy id a proxied copy and its tunnel belong to. A container
	// with this label is never "copy N" of its service: it lives on another exit IP
	// and is managed on its own. The web worker uses the same label.
	LabelProxy = "cashpilot.proxy"
	// LabelRole says what a managed container is when it is not an earner.
	LabelRole = "cashpilot.role"
	// RoleTunnel is the sidecar whose network namespace a proxied copy runs in.
	RoleTunnel = "tunnel"

	// TunnelRepository is the tunnel image, published by every CashPilot release.
	TunnelRepository = "drumsergio/cashpilot-tunnel"
	tunnelImageEnv   = "CASHPILOT_TUNNEL_IMAGE"
	tunnelSecretDir  = "/run/cashpilot-secret"
	tunnelReadyFile  = "/run/ready"

	// LabelGate is on an isolated tunnel: the tag its gate and the gate's network are
	// named after, so a rename of the tunnel (a staged one promoted) never loses them.
	LabelGate = "cashpilot.gate"
	// LabelGateOf is on a gate and on its network: the tag of the tunnel it serves.
	LabelGateOf = "cashpilot.gate-of"
	// gateSlug is the service label of every gate.
	gateSlug = "proxy-gate"
	// TripExit is the exit status cp-tunnel and cp-inner end with when cp-watch
	// tripped: the tunnel's firewall changed, or a probe left from this machine's IP.
	TripExit = 86
)

// TunnelReadyTimeout is how long the sidecar gets to prove an exit through the
// tunnel before the copy is refused.
var TunnelReadyTimeout = 45 * time.Second

// pinnedTunnelImage is the tunnel image this build runs, by exact version and digest
// (the multi-arch index CashPilot v3.2.1 published). An empty pin makes proxied copies
// ask for CASHPILOT_TUNNEL_IMAGE instead of pulling anything floating.
var pinnedTunnelImage = "drumsergio/cashpilot-tunnel:3.2.1@sha256:9384ba17961c96bba172ad5dc170be92dad0a5b7e9fa19f0f39b8c41189a7e04"

var floatingTags = map[string]bool{"": true, "latest": true, "stable": true, "edge": true, "main": true, "master": true}

// ProxySpec is the proxy a copy leaves through, decrypted. Never log it.
type ProxySpec struct {
	Kind        string
	Host        string
	Port        int
	Username    string
	Password    string
	AuthKey     string
	ExitNode    string
	LoginServer string
}

func (s ProxySpec) secrets() []string {
	return []string{s.Password, s.AuthKey, s.Username}
}

// ProxiedDeploy is everything one proxied copy is built from.
type ProxiedDeploy struct {
	Slug    string
	ProxyID int64
	// Service is the catalog entry, with Docker.Image already set to the image the
	// deployment really runs (a custom image replaces the catalog's).
	Service catalog.Service
	// Env is the credentials the service is deployed with; the device names derived
	// from {hostname} get "-p<id>".
	Env   map[string]string
	Proxy ProxySpec
	// OwnIP is this machine's public IP, or "" when unknown. A tunnel whose exit is
	// this IP is not ready, because traffic would not be leaving through the proxy.
	OwnIP string
	// Routed is the service itself, routed through the proxy from its first deploy,
	// not a copy beside it: it keeps the deploy's own device names and ids, since no
	// other copy of it runs on this machine to tell apart.
	Routed bool
	// Acknowledged are the owner's ticks (proxies.Acknowledgements). The earner gets
	// NET_ADMIN, NET_RAW, /dev/net/tun or a UDP route only with the tick for each.
	Acknowledged []string
}

// Exit is where a tunnel's traffic comes out.
type Exit struct {
	IP      string `json:"ip"`
	Country string `json:"country"`
	MS      int64  `json:"ms,omitempty"`
}

// ProxiedCopy is one proxied copy on this machine, as the status read sees it.
type ProxiedCopy struct {
	Slug              string
	ProxyID           int64
	Name              string
	Status            string
	ContainerID       string
	TunnelStatus      string
	TunnelContainerID string
	TunnelStartedAt   string
	NetRxBytes        *uint64
	NetTxBytes        *uint64
	ExitIP            string
	ExitCountry       string
	// Isolated is a copy in an isolated tunnel, behind a gate.
	Isolated bool
	// Tripped is a tunnel (or its gate) that cp-watch stopped (TripExit).
	Tripped bool
	// AppStarts is a tunnel with no restart policy, which only the app starts again
	// (the status read's caller). A tunnel made before has Docker's unless-stopped.
	AppStarts bool
}

// ProxyError is a proxied copy that could not be set up; its message is safe to show.
type ProxyError struct{ msg string }

func (e *ProxyError) Error() string { return e.msg }

func proxyErr(message string) error { return &ProxyError{message} }

// gateProxyError is a ProxyError whose cause the Secure VM gate refused
// (securevm_gate.go). Its text stays the redacted message. errors.Is and
// errors.As also find the refusal, whose text names only the container.
type gateProxyError struct {
	*ProxyError
	refusal *InSecureVMError
}

func (e gateProxyError) Unwrap() []error { return []error{e.ProxyError, e.refusal} }

// proxyErrFrom is the ProxyError msg for a Docker call that failed with
// cause, which keeps the gate's refusal findable.
func proxyErrFrom(msg string, cause error) error {
	pe := &ProxyError{msg}
	if refusal, ok := SecureVMRefusal(cause); ok {
		return gateProxyError{pe, refusal}
	}
	return pe
}

// noProxiedCopyError is the ProxyError for a copy that is not on this machine. Its
// own type lets a caller tell it apart in any language (IsNoProxiedCopy).
type noProxiedCopyError struct{ *ProxyError }

func (e noProxiedCopyError) Unwrap() error { return e.ProxyError }

func noProxiedCopy(slug string, proxyID int64) error {
	return noProxiedCopyError{&ProxyError{i18n.T("go.runtime.proxy.noCopy", "slug", slug, "proxy", proxyID)}}
}

// IsNoProxiedCopy reports whether err says there is no such proxied copy here.
// tunnelTrippedError is a Start that was asked not to run a tripped tunnel (the
// traffic cap's, the app's own restart) and found one.
type tunnelTrippedError struct{ *ProxyError }

func (e tunnelTrippedError) Unwrap() error { return e.ProxyError }

// TunnelTripped is the error a Start gets for a copy its tunnel watchdog stopped.
func TunnelTripped() error {
	return tunnelTrippedError{&ProxyError{i18n.T("go.runtime.proxy.tripped")}}
}

// IsTunnelTripped reports a Start refused because the copy's tunnel watchdog stopped it.
func IsTunnelTripped(err error) bool {
	var t tunnelTrippedError
	return errors.As(err, &t)
}

func IsNoProxiedCopy(err error) bool {
	var e noProxiedCopyError
	return errors.As(err, &e)
}

// ProxyProvider is a runtime that can run proxied copies (Docker only).
type ProxyProvider interface {
	DeployProxied(ctx context.Context, h slughold.HeldSlug, req ProxiedDeploy) (Exit, error)
	// StopProxied reports whether the copy was running: Docker answers a stop of a
	// stopped container with success, and the cap must tell the two apart.
	StopProxied(ctx context.Context, h slughold.HeldSlug, slug string, proxyID int64, stopTimeoutSeconds int) (bool, error)
	// StartProxied writes spec, the proxy as stored now, into the tunnel before it
	// starts, so an edit (a new password, key, port or exit node) reaches the copy.
	// unlessTripped (any start no owner asked for) refuses a copy whose tunnel
	// watchdog stopped it, with an error IsTunnelTripped reports.
	StartProxied(ctx context.Context, h slughold.HeldSlug, slug string, proxyID int64, stopTimeoutSeconds int, spec ProxySpec, ownIP string, unlessTripped bool) (Exit, error)
	RemoveProxied(ctx context.Context, h slughold.HeldSlug, slug string, proxyID int64, stopTimeoutSeconds int) ([]string, error)
	RemoveAllProxied(ctx context.Context, h slughold.HeldSlug, slug string) ([]string, error)
	ProxiedStatus(ctx context.Context) ([]ProxiedCopy, error)
	// ReadProxied is ProxiedStatus that changes nothing: it starts no earner and
	// sweeps no tunnel, for readers that only report (the heartbeat, the usage graphs).
	ReadProxied(ctx context.Context) ([]ProxiedCopy, error)
	TestProxy(ctx context.Context, spec ProxySpec, ownIP string) (Exit, error)
}

// IsProxied reports whether a container is a proxied copy or a tunnel. Neither is
// copy N of its service: a proxied copy carries no instance label, so without this
// it reads as copy 1 and would be taken for the service itself.
func IsProxied(labels map[string]string) bool {
	return labels[LabelProxy] != "" || labels[LabelRole] != ""
}

// TunnelImage is the pinned tunnel image this build uses. CASHPILOT_TUNNEL_IMAGE
// points at a mirror or a test build, but only with an exact tag or a digest: a
// floating tag would let the image change under a running copy.
func TunnelImage() (string, error) {
	if override := strings.TrimSpace(os.Getenv(tunnelImageEnv)); override != "" {
		if err := exactImage(override); err != nil {
			return "", proxyErr(i18n.T("go.runtime.proxy.tunnelImageBad", "var", tunnelImageEnv, "value", strconv.Quote(override), "error", err))
		}
		return override, nil
	}
	if pinnedTunnelImage == "" {
		return "", proxyErr(i18n.T("go.runtime.proxy.noTunnelImage", "var", tunnelImageEnv, "repository", TunnelRepository))
	}
	return pinnedTunnelImage, nil
}

// exactImage refuses an image reference that can move: no tag, or a floating one.
func exactImage(ref string) error {
	if ValidateImageRef(ref) != nil {
		return errors.New(i18n.T("go.runtime.proxy.image.empty"))
	}
	if strings.Contains(ref, "@sha256:") {
		return nil
	}
	last := ref[strings.LastIndex(ref, "/")+1:]
	tag := ""
	if i := strings.LastIndex(last, ":"); i >= 0 {
		tag = last[i+1:]
	}
	if floatingTags[strings.ToLower(tag)] {
		return errors.New(i18n.T("go.runtime.proxy.image.floating"))
	}
	return nil
}

var imageRefRE = regexp.MustCompile(`^` +
	`(?:[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?(?::[0-9]{1,5})?/)?` +
	`[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*` +
	`(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*` +
	`(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?` +
	`(?:@sha256:[a-f0-9]{64})?` +
	`$`)

// ValidateImageRef refuses anything that is not a plain image reference.
func ValidateImageRef(ref string) error {
	if len(ref) > 255 || !imageRefRE.MatchString(ref) {
		return errors.New(i18n.T("go.runtime.proxy.image.invalid"))
	}
	return nil
}

func tunnelName(slug string, proxyID int64) string {
	return fmt.Sprintf("%stunnel-%s-p%d", containerName(""), slug, proxyID)
}

// stagedSuffix: a redeploy starts the new tunnel under its name plus this suffix,
// next to the copy that runs now, and gives it the final name only once the old pair
// is gone. The status read never reports a staged tunnel.
const stagedSuffix = "-next"

// proxiedSwap makes deployProxied's swap of the old pair for the staged tunnel, and
// the status read, take turns: a status read must not start an earner that is being
// removed, or read a half-swapped pair.
var proxiedSwap sync.Mutex

// holdSwapWithin takes proxiedSwap for a change the app makes on its own, the
// status read, and returns ctx bounded by bound from then on; release ends it
// and lets the mutex go. Every proxied deploy in this process waits for the
// mutex, and the runtime's calls have no deadline of their own.
func holdSwapWithin(ctx context.Context, bound time.Duration) (context.Context, func()) {
	proxiedSwap.Lock()
	ctx, cancel := context.WithTimeout(ctx, bound)
	return ctx, func() { cancel(); proxiedSwap.Unlock() }
}

// proxiedDeploys runs one deploy per copy at a time: a second one would take the
// first one's staged tunnel for a leftover and remove it.
var proxiedDeploys sync.Map // "slug/id" -> *sync.Mutex

func deployLock(slug string, proxyID int64) *sync.Mutex {
	mu, _ := proxiedDeploys.LoadOrStore(fmt.Sprintf("%s/%d", slug, proxyID), &sync.Mutex{})
	return mu.(*sync.Mutex)
}

func proxiedName(slug string, proxyID int64) string {
	return fmt.Sprintf("%s-p%d", containerName(slug), proxyID)
}

var urlUserinfo = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s'"]*@`)

// redact strips URL credentials and every known secret value from a message.
func redact(text string, secrets []string) string {
	out := urlUserinfo.ReplaceAllString(text, "$1")
	for _, s := range secrets {
		if s == "" {
			continue
		}
		out = strings.ReplaceAll(out, s, "***")
		out = strings.ReplaceAll(out, escapeAll(s), "***")
		out = strings.ReplaceAll(out, url.QueryEscape(s), "***")
		out = strings.ReplaceAll(out, url.PathEscape(s), "***")
	}
	return out
}

// lookupIPv4 resolves the proxy host here, so the sidecar does no DNS before its
// tunnel is up. A seam for tests.
var lookupIPv4 = func(ctx context.Context, host string) ([]net.IP, error) {
	return net.DefaultResolver.LookupIP(ctx, "ip4", host)
}

func resolveProxyIP(ctx context.Context, host string) (string, error) {
	if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
		return ip.To4().String(), nil
	}
	ips, err := lookupIPv4(ctx, host)
	if err != nil {
		return "", proxyErr(i18n.T("go.runtime.proxy.hostUnresolved", "host", strconv.Quote(host), "error", err))
	}
	for _, ip := range ips {
		if v4 := ip.To4(); v4 != nil {
			return v4.String(), nil
		}
	}
	return "", proxyErr(i18n.T("go.runtime.proxy.hostNoIPv4", "host", strconv.Quote(host)))
}

var hostnameUnsafe = regexp.MustCompile(`[^a-z0-9-]`)

// proxyAuth is the user:password@ part of the proxy URL, percent-encoded, or "".
func proxyAuth(username, password string) string {
	if username == "" && password == "" {
		return ""
	}
	return escapeAll(username) + ":" + escapeAll(password) + "@"
}

// escapeAll percent-encodes everything but the unreserved characters, as Python's
// quote(safe="") does: an "@" or ":" left in a password would end the userinfo
// early and send the rest of it to the proxy as a host name.
func escapeAll(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// tunnelSecretKeys is every file cp-tunnel reads. A rewrite writes them all, the ones
// the new settings do not use as empty files, so nothing of the old settings (a
// login server, a host) is left for cp-tunnel to pick up.
var tunnelSecretKeys = []string{
	"kind", "own_ip", "auth_key", "exit_node", "hostname", "login_server",
	"proxy_host", "proxy_ip", "proxy_port", "proxy_scheme", "proxy_auth", "settings",
}

// tunnelSecretFiles are the files written into the sidecar's secret volume, one
// value per file. The names and contents match what cp-tunnel reads. "settings" is a
// digest of everything but own_ip and proxy_ip, so a start can tell whether the proxy
// was edited since the tunnel last read its files.
func tunnelSecretFiles(ctx context.Context, spec ProxySpec, ownIP, label string) (map[string]string, error) {
	files, err := tunnelSettingFiles(ctx, spec, ownIP, label)
	if err != nil {
		return nil, err
	}
	digestOf := map[string]string{}
	for k, v := range files {
		if k != "own_ip" && k != "proxy_ip" {
			digestOf[k] = v
		}
	}
	raw, _ := json.Marshal(digestOf) // map keys marshal sorted
	sum := sha256.Sum256(raw)
	files["settings"] = hex.EncodeToString(sum[:])
	return files, nil
}

func tunnelSettingFiles(ctx context.Context, spec ProxySpec, ownIP, label string) (map[string]string, error) {
	files := map[string]string{"kind": spec.Kind, "own_ip": ownIP}
	switch spec.Kind {
	case "tailscale":
		if spec.AuthKey == "" || spec.ExitNode == "" {
			return nil, proxyErr(i18n.T("go.runtime.proxy.tailscaleNeeds"))
		}
		files["auth_key"] = spec.AuthKey
		files["exit_node"] = spec.ExitNode
		host := hostnameUnsafe.ReplaceAllString(strings.ToLower("cashpilot-"+label), "-")
		if len(host) > 63 {
			host = host[:63]
		}
		files["hostname"] = host
		if spec.LoginServer != "" {
			files["login_server"] = spec.LoginServer
		}
		return files, nil
	case "socks5", "http":
	default:
		return nil, proxyErr(i18n.T("go.runtime.proxy.unknownType", "kind", strconv.Quote(spec.Kind)))
	}
	host := strings.TrimSpace(spec.Host)
	if host == "" || spec.Port < 1 || spec.Port > 65535 {
		return nil, proxyErr(i18n.T("go.runtime.proxy.needsHostPort"))
	}
	ip, err := resolveProxyIP(ctx, host)
	if err != nil {
		return nil, err
	}
	files["proxy_host"] = host
	files["proxy_ip"] = ip
	files["proxy_port"] = strconv.Itoa(spec.Port)
	files["proxy_scheme"] = spec.Kind
	files["proxy_auth"] = proxyAuth(spec.Username, spec.Password)
	return files, nil
}

// secretTar is a tar of the files, owned by root and readable by root only. Root in
// the sidecar has no CAP_DAC_OVERRIDE, so the files must be owned by uid 0 to be
// readable at all.
func secretTar(files map[string]string) ([]byte, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		data := []byte(files[name])
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o400, Size: int64(len(data)), Uid: 0, Gid: 0, ModTime: time.Now()}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// tunnelPidsLimit bounds the sidecar: cp-tunnel, tun2proxy or tailscaled, and probes.
const tunnelPidsLimit int64 = 64

// sidecarCreate is everything the sidecar is created with. No secret appears here.
//
// network is the fenced network when LAN isolation is on, "" for Docker's default
// bridge, the same choice every bridge earner gets.
//
// No tunnel gets a restart policy. cp-watch stops a tunnel it no longer trusts with
// TripExit, and Docker would start it again on its own; the copy must stay stopped
// until its owner starts it. So the app starts a tunnel that is down while its copy
// should run (services ProxyTick), and never a tripped one. A Test tunnel left behind
// by an app that quit during the test does not come back either.
func sidecarCreate(name, slug string, proxyID *int64, image, network string) client.ContainerCreateOptions {
	labels := map[string]string{
		LabelManaged: "true",
		LabelRole:    RoleTunnel,
		LabelService: slug,
		LabelVersion: "1",
		LabelRuntime: "existing-docker",
	}
	if proxyID != nil {
		labels[LabelProxy] = strconv.FormatInt(*proxyID, 10)
	}
	init := true
	pids := tunnelPidsLimit
	restart := container.RestartPolicy{Name: "no"}
	// A staged tunnel already gets the hostname of the name it is promoted to.
	hostname := strings.TrimSuffix(strings.TrimPrefix(name, containerName("")), stagedSuffix)
	if len(hostname) > 63 {
		hostname = hostname[:63]
	}
	host := &container.HostConfig{
		NetworkMode:    "bridge",
		CapDrop:        []string{"ALL"},
		CapAdd:         []string{"NET_ADMIN"},
		Privileged:     false,
		SecurityOpt:    []string{noNewPrivileges},
		ReadonlyRootfs: true,
		Tmpfs:          map[string]string{"/run": "size=8m,mode=0755"},
		Init:           &init,
		Sysctls: map[string]string{
			"net.ipv6.conf.all.disable_ipv6":     "1",
			"net.ipv6.conf.default.disable_ipv6": "1",
			// DNS sent to Docker's resolver is redirected into the tunnel and keeps a
			// loopback source until it is rewritten; see cp-tunnel.
			"net.ipv4.conf.all.route_localnet": "1",
		},
		RestartPolicy: restart,
		// tun2proxy runs at warn, so this log holds errors, never the sites the
		// earner reaches; the bound keeps even a noisy failure off the disk.
		LogConfig: container.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "1m", "max-file": "2"}},
		Resources: container.Resources{
			PidsLimit: &pids,
			Devices:   []container.DeviceMapping{{PathOnHost: "/dev/net/tun", PathInContainer: "/dev/net/tun", CgroupPermissions: "rwm"}},
		},
	}
	// The fenced network and its resolvers, as every bridge earner gets them: the
	// fence drops the daemon's LAN resolver, so the tunnel needs the public ones.
	isolate(host, network)
	return client.ContainerCreateOptions{
		Name: name,
		Config: &container.Config{
			Image:    image,
			Labels:   labels,
			Hostname: hostname,
			Volumes:  map[string]struct{}{tunnelSecretDir: {}},
		},
		HostConfig: host,
	}
}

// proxiedEnv gives a proxied copy its own device names and ids: the env values the
// catalog derives from {hostname} get "-p<id>", as copy N gets "-N", and every
// per_device id gets its own value (renameDeviceIDs), or the copy is refused.
func proxiedEnv(svc catalog.Service, env map[string]string, proxyID int64) (map[string]string, error) {
	for _, item := range svc.Docker.Env {
		if strings.Contains(item.Default, "{hostname}") && env[item.Key] != "" {
			env[item.Key] = fmt.Sprintf("%s-p%d", env[item.Key], proxyID)
		}
	}
	if err := renameDeviceIDs(svc, env, fmt.Sprintf("p%d", proxyID)); err != nil {
		return nil, err
	}
	return env, nil
}

func serviceName(svc catalog.Service, slug string) string {
	if svc.Name != "" {
		return svc.Name
	}
	return slug
}

// earnerCreate is the proxied earner: the service's own container spec, inside the
// sidecar's namespace, with no network settings of its own.
func earnerCreate(req ProxiedDeploy, sidecarID, image, osType string) (client.ContainerCreateOptions, error) {
	svc := req.Service
	if why := proxies.Refusal(svc); why != "" {
		return client.ContainerCreateOptions{}, proxyErr(why)
	}
	env, err := buildEnv(svc, req.Env), error(nil)
	if !req.Routed {
		env, err = proxiedEnv(svc, env, req.ProxyID)
	}
	if err != nil {
		return client.ContainerCreateOptions{}, proxyErr(serviceName(svc, req.Slug) + ": " + err.Error())
	}
	// No GPU for a proxied copy (Refusal says so first), so it gets the void stamp
	// like any container without an NVIDIA grant.
	if err := stampGPUEnv(svc, env, false); err != nil {
		return client.ContainerCreateOptions{}, proxyErr(err.Error())
	}
	stopTimeout := StopTimeoutSeconds(svc)
	labels := containerLabels(req.Slug, 1)
	labels[LabelProxy] = strconv.FormatInt(req.ProxyID, 10)
	cfg := &container.Config{
		Image:       image,
		Env:         envSlice(env),
		StopTimeout: &stopTimeout,
		Labels:      labels,
		Entrypoint:  entrypointFor(svc),
	}
	if svc.Docker.Command != "" {
		cfg.Cmd = buildCommandArgs(svc.Docker.Command, env)
	}
	host := &container.HostConfig{
		NetworkMode: container.NetworkMode("container:" + sidecarID),
		// Never started by Docker on its own: after a reboot or a daemon restart it
		// would join the tunnel's namespace before the tunnel's firewall is loaded.
		// ProxiedStatus starts it once the tunnel says it is ready.
		RestartPolicy: container.RestartPolicy{Name: "no"},
	}
	applyHardening(host, svc, osType)
	if err := applyResourceLimits(host, svc.Docker.Resources); err != nil {
		return client.ContainerCreateOptions{}, err
	}
	// Named volumes only, each the copy's own (proxies.CopyVolume): a volume holds the
	// device's identity, so sharing the original's would make the copy the same
	// device. A routed service is the service itself, moved: it keeps its own.
	for _, m := range buildMounts(svc.Docker.Volumes, env) {
		if m.Type != mount.TypeVolume || proxies.HostFolder(m.Source) {
			return client.ContainerCreateOptions{}, proxyErr(i18n.T("go.proxies.refusal.volumes", "name", serviceName(svc, req.Slug)))
		}
		if !req.Routed {
			m.Source = proxies.CopyVolume(m.Source, req.ProxyID)
		}
		host.Mounts = append(host.Mounts, m)
	}
	// The backstop for Refusal: whatever the entry says, a proxied earner gets no
	// privilege and nothing that reaches past a namespace. In a tunnel that holds a
	// firewall it gets no device and nothing that could rewrite or bypass it either.
	// In an isolated tunnel it may hold NET_ADMIN, NET_RAW and /dev/net/tun, each only
	// with its owner's tick: its namespace reaches only its gate.
	host.Privileged = false
	host.Resources.Devices = nil
	host.Resources.DeviceRequests = nil
	if risky := proxies.ReachPastCaps(host.CapAdd); len(risky) > 0 {
		return client.ContainerCreateOptions{}, proxyErr(i18n.T("go.runtime.proxy.riskyCaps", "caps", strings.Join(risky, ", ")))
	}
	if missing := proxies.MissingAcknowledgements(svc, req.Acknowledged); len(missing) > 0 {
		return client.ContainerCreateOptions{}, proxyErr(proxies.MissingText(svc, missing))
	}
	if why := proxies.KindRefusal(svc, req.Proxy.Kind); why != "" {
		return client.ContainerCreateOptions{}, proxyErr(why)
	}
	if isolatedEarner(svc) {
		for _, d := range svc.Docker.Devices {
			if proxies.DevicePath(d) == proxies.IsolatedDevice {
				host.Resources.Devices = []container.DeviceMapping{{PathOnHost: proxies.IsolatedDevice, PathInContainer: proxies.IsolatedDevice, CgroupPermissions: "rwm"}}
			}
		}
	} else if risky := proxies.RiskyCaps(host.CapAdd); len(risky) > 0 {
		return client.ContainerCreateOptions{}, proxyErr(i18n.T("go.runtime.proxy.riskyCaps", "caps", strings.Join(risky, ", ")))
	}
	return client.ContainerCreateOptions{Name: proxiedName(req.Slug, req.ProxyID), Config: cfg, HostConfig: host}, nil
}

// isolatedEarner is whether svc's earner runs only in an isolated tunnel.
func isolatedEarner(svc catalog.Service) bool {
	return proxies.NeedsIsolation(svc.Docker.CapAdd, svc.Docker.Devices)
}

// tunnelDocker is the slice of Docker a proxied copy needs, so its order of
// operations and its refusals can be tested without a daemon.
type tunnelDocker interface {
	facts(ctx context.Context) daemonInfo
	pull(ctx context.Context, image string) error
	imageRuns(ctx context.Context, image string) (imageRun, error)
	create(ctx context.Context, opts client.ContainerCreateOptions) (string, error)
	copyTo(ctx context.Context, id, dir string, archive []byte) error
	start(ctx context.Context, id string) error
	stop(ctx context.Context, id string, timeout int) error
	restart(ctx context.Context, id string, timeout int) error
	// remove removes the container id, with its anonymous volumes when volumes is set.
	remove(ctx context.Context, id string, volumes bool) error
	rename(ctx context.Context, id, name string) error
	inspect(ctx context.Context, nameOrID string) (container.InspectResponse, bool, error)
	list(ctx context.Context, labels ...string) ([]container.Summary, error)
	readFile(ctx context.Context, id, path string) (string, error)
	logsTail(ctx context.Context, id string, lines int) string
	netCounters(ctx context.Context, id string) (*uint64, *uint64)
	// sidecarNetwork is the network a tunnel joins: the fenced one when LAN isolation
	// is on, "" for the default bridge. An error means the fence could not be applied.
	sidecarNetwork(ctx context.Context) (string, error)
	// tunnelStarted applies the fence again for a tunnel that just started, so it gets
	// its exception to a proxy or exit node on one of the owner's other lines now
	// (lanfence_exits.go). Readiness polling retries a failed apply.
	tunnelStarted(ctx context.Context) error
	// gateNetwork creates the internal network of an isolated tunnel's gate, labelled
	// with tag. One of that name made by another hand is refused.
	gateNetwork(ctx context.Context, name, tag string) error
	// connect puts a container on a network as a second endpoint.
	connect(ctx context.Context, network, id string) error
	// removeNetwork removes the network called name if its label carries tag.
	removeNetwork(ctx context.Context, name, tag string) error
	// gateNetworks are the gate networks: their names, tags and creation times.
	gateNetworks(ctx context.Context) ([]gateNet, error)
	// podman reports a Podman daemon, which cannot make a gate's network.
	podman(ctx context.Context) bool
}

// gateNet is one gate network as gateNetworks lists it.
type gateNet struct {
	name, tag string
	created   time.Time
}

type liveTunnelDocker struct {
	cli   *client.Client
	fence *fence
}

func (d liveTunnelDocker) sidecarNetwork(ctx context.Context) (string, error) {
	if d.fence == nil {
		return "", nil
	}
	return d.fence.networkForDeploy(ctx, d.cli, false)
}

func (d liveTunnelDocker) tunnelStarted(ctx context.Context) error {
	_, err := d.sidecarNetwork(ctx)
	return err
}

func (d liveTunnelDocker) facts(ctx context.Context) daemonInfo { return daemonFacts(ctx, d.cli) }
func (d liveTunnelDocker) pull(ctx context.Context, image string) error {
	return pullImage(ctx, d.cli, image, nil)
}
func (d liveTunnelDocker) imageRuns(ctx context.Context, image string) (imageRun, error) {
	inspected, err := d.cli.ImageInspect(ctx, image)
	if err != nil {
		return imageRun{}, err
	}
	if inspected.Config == nil {
		return imageRun{}, errors.New("the daemon returned no image config")
	}
	return imageRun{inspected.Config.Entrypoint, inspected.Config.Cmd, inspected.Config.User}, nil
}
func (d liveTunnelDocker) create(ctx context.Context, opts client.ContainerCreateOptions) (string, error) {
	created, err := d.cli.ContainerCreate(ctx, opts)
	return created.ID, err
}
func (d liveTunnelDocker) copyTo(ctx context.Context, id, dir string, archive []byte) error {
	_, err := d.cli.CopyToContainer(ctx, id, client.CopyToContainerOptions{DestinationPath: dir, Content: bytes.NewReader(archive)})
	return err
}
func (d liveTunnelDocker) start(ctx context.Context, id string) error {
	_, err := d.cli.ContainerStart(ctx, id, client.ContainerStartOptions{})
	return err
}
func (d liveTunnelDocker) stop(ctx context.Context, id string, timeout int) error {
	_, err := d.cli.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: &timeout})
	return err
}
func (d liveTunnelDocker) restart(ctx context.Context, id string, timeout int) error {
	_, err := d.cli.ContainerRestart(ctx, id, client.ContainerRestartOptions{Timeout: &timeout})
	return err
}
func (d liveTunnelDocker) remove(ctx context.Context, id string, volumes bool) error {
	_, err := d.cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: volumes})
	return err
}
func (d liveTunnelDocker) rename(ctx context.Context, id, name string) error {
	_, err := d.cli.ContainerRename(ctx, id, client.ContainerRenameOptions{NewName: name})
	return err
}
func (d liveTunnelDocker) inspect(ctx context.Context, nameOrID string) (container.InspectResponse, bool, error) {
	res, err := d.cli.ContainerInspect(ctx, nameOrID, client.ContainerInspectOptions{})
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return container.InspectResponse{}, false, nil
		}
		return container.InspectResponse{}, false, err
	}
	return res.Container, true, nil
}
func (d liveTunnelDocker) list(ctx context.Context, labels ...string) ([]container.Summary, error) {
	res, err := d.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("label", labels...)})
	return res.Items, err
}
func (d liveTunnelDocker) readFile(ctx context.Context, id, path string) (string, error) {
	out, code, err := execOne(ctx, d.cli, id, []string{"cat", path}, 5*time.Second)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("exit %d", code)
	}
	return out, nil
}
func (d liveTunnelDocker) logsTail(ctx context.Context, id string, lines int) string {
	reader, err := d.cli.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Tail: strconv.Itoa(lines)})
	if err != nil {
		return ""
	}
	defer reader.Close()
	raw, _ := io.ReadAll(io.LimitReader(reader, 64<<10))
	return stripDockerLogHeaders(raw)
}
func (d liveTunnelDocker) gateNetwork(ctx context.Context, name, tag string) error {
	got, err := d.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if err == nil && got.Network.Name == name {
		if got.Network.Labels[LabelGateOf] != tag || !got.Network.Internal {
			return proxyErr(i18n.T("go.runtime.proxy.gateNetworkTaken", "name", name))
		}
		return nil
	}
	if err != nil && !cerrdefs.IsNotFound(err) {
		return err
	}
	off := false
	// No parent: Docker gives an internal macvlan network a dummy one, which drops what
	// it is sent. The host has no address on it, and a macvlan child never reaches its
	// parent's host, so the copy reaches its gate and nothing else.
	_, err = d.cli.NetworkCreate(ctx, name, client.NetworkCreateOptions{
		Driver:     "macvlan",
		Internal:   true,
		EnableIPv6: &off,
		Labels:     map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelGateOf: tag},
	})
	return err
}
func (d liveTunnelDocker) connect(ctx context.Context, network, id string) error {
	_, err := d.cli.NetworkConnect(ctx, network, client.NetworkConnectOptions{Container: id})
	return err
}
func (d liveTunnelDocker) removeNetwork(ctx context.Context, name, tag string) error {
	got, err := d.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return nil
		}
		return err
	}
	if got.Network.Name != name || got.Network.Labels[LabelGateOf] != tag {
		return nil
	}
	_, err = d.cli.NetworkRemove(ctx, got.Network.ID, client.NetworkRemoveOptions{})
	return err
}
func (d liveTunnelDocker) gateNetworks(ctx context.Context) ([]gateNet, error) {
	res, err := d.cli.NetworkList(ctx, client.NetworkListOptions{Filters: make(client.Filters).Add("label", LabelGateOf)})
	if err != nil {
		return nil, err
	}
	var out []gateNet
	for _, n := range res.Items {
		if tag := n.Labels[LabelGateOf]; tag != "" && n.Labels[LabelRuntime] == desktopRuntime {
			out = append(out, gateNet{name: n.Name, tag: tag, created: n.Created})
		}
	}
	return out, nil
}
func (d liveTunnelDocker) podman(ctx context.Context) bool { return isPodman(ctx, d.cli) }
func (d liveTunnelDocker) netCounters(ctx context.Context, id string) (*uint64, *uint64) {
	sample, ok := sampleStats(ctx, d.cli, id)
	if !ok {
		return nil, nil
	}
	return netCounters(sample)
}

// withTunnelDocker runs fn against the live daemon, with the provider's LAN fence.
func withTunnelDocker[T any](f *fence, fn func(tunnelDocker) (T, error)) (T, error) {
	var zero T
	cli, err := dockerClient()
	if err != nil {
		return zero, err
	}
	defer cli.Close()
	return fn(liveTunnelDocker{cli: cli, fence: f})
}

// randReader names throwaway test tunnels; a seam for nothing but clarity.
var randReader io.Reader = rand.Reader

// readyPoll is how often the sidecar's ready file is read while it comes up.
var readyPoll = time.Second

// parseReady reads cp-probe's JSON line, {"ip":"203.0.113.7","country":"ES"}.
func parseReady(out string) (Exit, bool) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var e Exit
	// cp-probe keeps only IP characters of what an echo site answered, so an error
	// page can still come through as "e"; only a real address counts.
	if err := json.Unmarshal([]byte(strings.TrimSpace(lines[len(lines)-1])), &e); err != nil || net.ParseIP(e.IP) == nil {
		return Exit{}, false
	}
	return e, true
}

func waitReady(parent context.Context, d tunnelDocker, id string, timeout time.Duration) (Exit, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	fenced := false
	var fencedAt string
	var fenceErr error
	for ctx.Err() == nil {
		ins, found, err := d.inspect(ctx, id)
		if err != nil || !found || ins.State == nil {
			break
		}
		status := string(ins.State.Status)
		if status != "running" && status != "created" && status != "restarting" {
			break
		}
		if status == "running" {
			if !fenced || fencedAt != ins.State.StartedAt {
				// Its address on the fenced network exists only now, and a proxy on
				// one of the owner's exits answers it only once its exception is in
				// the table: the five-minute recheck would come after it gave up.
				fenceErr = d.tunnelStarted(ctx)
				fenced, fencedAt = fenceErr == nil, ins.State.StartedAt
			}
			if fenced {
				if out, err := d.readFile(ctx, id, tunnelReadyFile); err == nil {
					if e, ok := parseReady(out); ok {
						return e, nil
					}
				}
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(readyPoll):
		}
	}
	if err := parent.Err(); err != nil {
		return Exit{}, err
	}
	if fenceErr != nil {
		return Exit{}, proxyErr(i18n.T("go.runtime.proxy.fenceFailed", "error", fenceErr))
	}
	logCtx, cancelLog := cleanupWithin(context.Background(), 0)
	tail := strings.Join(strings.Fields(d.logsTail(logCtx, id, 5)), " ")
	cancelLog()
	if len(tail) > 300 {
		tail = tail[len(tail)-300:]
	}
	msg := i18n.T("go.runtime.proxy.tunnelTimeout", "seconds", int(timeout.Seconds()))
	if tail != "" {
		msg += " " + i18n.T("go.runtime.proxy.tunnelLog", "log", tail)
	}
	return Exit{}, &ProxyError{msg}
}

// removeQuietly stops and removes id as a cleanup: it runs even when the
// change that called it was cancelled, but never longer than cleanupWithin
// allows, so a daemon that stops answering cannot hold the caller's service
// lock for ever.
func removeQuietly(d tunnelDocker, id string, timeout int) {
	removeQuietlyWithin(context.Background(), d, id, timeout)
}

// removeQuietlyWithin is removeQuietly that also ends with ctx.
func removeQuietlyWithin(ctx context.Context, d tunnelDocker, id string, timeout int) {
	ctx, cancel := cleanupWithin(ctx, timeout)
	defer cancel()
	_ = d.stop(ctx, id, timeout)
	_ = d.remove(ctx, id, true)
}

// detachedCleanup is the context of a cleanup that a cancelled change still
// runs (a put-back, a rollback's removal): no caller's cancel ends it, but it
// ends after d, so a daemon that stops answering cannot keep the caller's
// service lock for ever. The caller cancels it once its call is done, so its
// timer does not stay for all of d. Make it when the cleanup runs, never
// earlier: d counts from here (TestDetachedCleanupIsMadeWhereItRuns).
func detachedCleanup(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// cleanupSlack is how long a cleanup's Docker calls get beyond the stop's own
// grace period.
var cleanupSlack = 30 * time.Second

// cleanupWithin bounds a cleanup of a container whose stop gets timeout
// seconds. The Docker client has no deadline of its own.
func cleanupWithin(ctx context.Context, timeout int) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, time.Duration(max(timeout, 0))*time.Second+cleanupSlack)
}

// removeSidecar is removeQuietly for a tunnel, with its gate and the gate's network.
func removeSidecar(d tunnelDocker, id string) {
	tag := ""
	ctx, cancel := cleanupWithin(context.Background(), 0)
	if ins, found, err := d.inspect(ctx, id); err == nil && found {
		tag = gateTag(&ins)
	}
	cancel()
	removeQuietly(d, id, 2)
	dropGate(d, tag)
}

// startSidecar creates, provisions and starts a sidecar, then waits for its exit. It
// is removed on any failure, and the error never carries a secret.
// network is what sidecarNetwork answered; the caller asks before it removes anything,
// so a fence that cannot be applied never costs the running copy.
// isolated makes it an isolated tunnel: on a gate's internal network only, behind a
// new gate (gateUp), and removed with it on any failure.
func startSidecar(ctx context.Context, d tunnelDocker, name, slug, network string, proxyID *int64, spec ProxySpec, ownIP string, isolated bool) (string, Exit, error) {
	label := slug
	if proxyID != nil {
		label = fmt.Sprintf("%s-p%d", slug, *proxyID)
	}
	files, err := tunnelSecretFiles(ctx, spec, ownIP, label)
	if err != nil {
		return "", Exit{}, &ProxyError{redact(err.Error(), spec.secrets())}
	}
	image, err := TunnelImage()
	if err != nil {
		return "", Exit{}, err
	}
	opts := sidecarCreate(name, slug, proxyID, image, network)
	tag := ""
	inner := files
	if isolated {
		if d.podman(ctx) {
			return "", Exit{}, proxyErr(i18n.T("go.runtime.proxy.isolatedNeedsDocker"))
		}
		tag = newGateTag()
		if err := d.gateNetwork(ctx, gateName(tag), tag); err != nil {
			return "", Exit{}, &ProxyError{redact(i18n.T("go.runtime.proxy.gateFailed", "error", err.Error()), spec.secrets())}
		}
		innerCreate(&opts, tag)
		inner = withKey(files, "role", "inner")
	}
	archive, err := secretTar(inner)
	if err != nil {
		dropGate(d, tag)
		return "", Exit{}, err
	}
	// A failed pull falls back to a local copy of the exact image, which is what a
	// test build or an offline mirror is.
	_ = d.pull(ctx, image)
	id, err := d.create(ctx, opts)
	if err != nil {
		dropGate(d, tag)
		return "", Exit{}, proxyErrFrom(redact(i18n.T("go.runtime.proxy.tunnelCreateFailed", "error", err.Error()), spec.secrets()), err)
	}
	fail := func(err error) (string, Exit, error) {
		removeQuietly(d, id, 2)
		dropGate(d, tag)
		var pe *ProxyError
		if errors.As(err, &pe) {
			return "", Exit{}, proxyErrFrom(redact(pe.msg, spec.secrets()), err)
		}
		return "", Exit{}, proxyErrFrom(redact(i18n.T("go.runtime.proxy.tunnelStartFailed", "error", err.Error()), spec.secrets()), err)
	}
	if err := d.copyTo(ctx, id, tunnelSecretDir, archive); err != nil {
		return fail(fmt.Errorf("%s: %w", i18n.T("go.runtime.proxy.handSettingsFailed"), err))
	}
	if isolated {
		if err := gateUp(ctx, d, id, tag, network, image, files); err != nil {
			return fail(err)
		}
	}
	if err := d.start(ctx, id); err != nil {
		return fail(err)
	}
	exit, err := waitReadyGated(ctx, d, id, tag)
	if err != nil {
		return fail(err)
	}
	return id, exit, nil
}

// withKey is files plus one more.
func withKey(files map[string]string, key, value string) map[string]string {
	out := make(map[string]string, len(files)+1)
	for k, v := range files {
		out[k] = v
	}
	out[key] = value
	return out
}

// gateName is a gate's container name and its network's.
func gateName(tag string) string {
	return containerName("") + "tunnel-gate-" + tag
}

// newGateTag names a new gate and its network.
func newGateTag() string {
	var b [6]byte
	_, _ = io.ReadFull(randReader, b[:])
	return hex.EncodeToString(b[:])
}

// innerDNS is an isolated tunnel's own resolver, the address cp-inner sends lookups
// to (its DNS_TARGET; the web worker's proxy_tunnel.INNER_DNS). With no resolver of its
// own, a Docker engine before 25.0.5 forwards a lookup from an internal network out
// through the host when the host's resolver is a loopback address (CVE-2024-29018), so
// a copy that flushed cp-inner's rules (NET_ADMIN) could resolve from the box's own IP.
// With one set, such an engine forwards from the tunnel's namespace, which leads only
// to the gate; a fixed engine does not forward for an internal network at all.
var innerDNS = []netip.Addr{netip.MustParseAddr("1.1.1.1")}

// innerCreate makes opts an isolated tunnel's: on its gate's network and nothing else,
// with a resolver of its own (innerDNS; cp-inner sends DNS through the gate) and no
// tunnel device, which only the gate needs.
func innerCreate(opts *client.ContainerCreateOptions, tag string) {
	opts.Config.Labels[LabelGate] = tag
	opts.HostConfig.NetworkMode = container.NetworkMode(gateName(tag))
	opts.HostConfig.DNS = append([]netip.Addr(nil), innerDNS...)
	opts.HostConfig.Resources.Devices = nil
}

// gateTag is the tag of an isolated tunnel's gate, "" for a tunnel that has none.
func gateTag(ins *container.InspectResponse) string {
	if ins == nil || ins.Config == nil {
		return ""
	}
	return ins.Config.Labels[LabelGate]
}

// gateUp gives the isolated tunnel innerID a new gate: the old one goes, a new one on
// network (the bridge) and the gate's own network gets files plus gate=1, starts and
// proves its exit, and its address goes into the tunnel as gate_ip. The tunnel must
// be stopped: cp-inner reads gate_ip when it starts. A gate that fails is removed and
// the error returned, so the tunnel stays down with no way out.
func gateUp(ctx context.Context, d tunnelDocker, innerID, tag, network, image string, files map[string]string) error {
	name := gateName(tag)
	if old, found, err := d.inspect(ctx, name); err != nil {
		return err
	} else if found {
		if old.Config == nil || old.Config.Labels[LabelGateOf] != tag {
			return proxyErr(i18n.T("go.runtime.proxy.stagedInTheWay", "name", name))
		}
		removeQuietly(d, old.ID, 2)
	}
	if err := d.gateNetwork(ctx, name, tag); err != nil {
		return proxyErr(i18n.T("go.runtime.proxy.gateFailed", "error", err.Error()))
	}
	opts := sidecarCreate(name, gateSlug, nil, image, network)
	opts.Config.Labels[LabelGateOf] = tag
	opts.HostConfig.Sysctls["net.ipv4.ip_forward"] = "1"
	archive, err := secretTar(withKey(files, "gate", "1"))
	if err != nil {
		return err
	}
	id, err := d.create(ctx, opts)
	if err != nil {
		return proxyErr(i18n.T("go.runtime.proxy.gateFailed", "error", err.Error()))
	}
	fail := func(err error) error {
		removeQuietly(d, id, 2)
		var pe *ProxyError
		if errors.As(err, &pe) {
			return err
		}
		return proxyErrFrom(i18n.T("go.runtime.proxy.gateFailed", "error", err.Error()), err)
	}
	if err := d.connect(ctx, name, id); err != nil {
		return fail(err)
	}
	if err := d.copyTo(ctx, id, tunnelSecretDir, archive); err != nil {
		return fail(err)
	}
	if err := d.start(ctx, id); err != nil {
		return fail(err)
	}
	if _, err := waitReady(ctx, d, id, TunnelReadyTimeout); err != nil {
		return fail(err)
	}
	gate, found, err := d.inspect(ctx, id)
	if err != nil || !found {
		return fail(fmt.Errorf("%s", i18n.T("go.runtime.proxy.gateNoAddress")))
	}
	address := ""
	if gate.NetworkSettings != nil && gate.NetworkSettings.Networks[name] != nil {
		if ip := gate.NetworkSettings.Networks[name].IPAddress; ip.Is4() {
			address = ip.String()
		}
	}
	if address == "" {
		return fail(proxyErr(i18n.T("go.runtime.proxy.gateNoAddress")))
	}
	addr, err := secretTar(map[string]string{"gate_ip": address})
	if err != nil {
		return fail(err)
	}
	if err := d.copyTo(ctx, innerID, tunnelSecretDir, addr); err != nil {
		return fail(err)
	}
	return nil
}

// gateRunning is whether the gate of tag runs.
func gateRunning(ctx context.Context, d tunnelDocker, tag string) bool {
	gate, found, err := d.inspect(ctx, gateName(tag))
	return err == nil && found && gate.Config != nil && gate.Config.Labels[LabelGateOf] == tag && live(&gate)
}

// waitReadyGated is waitReady, and for an isolated tunnel a gate that still runs
// after it: an inner's ready file outlives a gate that went down during the wait,
// which leaves a ready file and no way out.
func waitReadyGated(ctx context.Context, d tunnelDocker, id, tag string) (Exit, error) {
	exit, err := waitReady(ctx, d, id, TunnelReadyTimeout)
	if err != nil {
		return Exit{}, err
	}
	if tag != "" && !gateRunning(ctx, d, tag) {
		return Exit{}, proxyErr(i18n.T("go.runtime.proxy.tunnelTimeout", "seconds", int(TunnelReadyTimeout.Seconds())))
	}
	return exit, nil
}

// dropGate removes the gate of tag and its network; nothing for "".
func dropGate(d tunnelDocker, tag string) {
	if tag == "" {
		return
	}
	ctx, cancel := cleanupWithin(context.Background(), 2)
	defer cancel()
	if gate, found, err := d.inspect(ctx, gateName(tag)); err == nil && found && gate.Config != nil && gate.Config.Labels[LabelGateOf] == tag {
		removeQuietly(d, gate.ID, 2)
	}
	_ = d.removeNetwork(ctx, gateName(tag), tag)
}

// exitedTripped is a container cp-watch stopped.
func exitedTripped(ins *container.InspectResponse) bool {
	return ins != nil && ins.State != nil && ins.State.Status == "exited" && ins.State.ExitCode == TripExit
}

// tunnelTripped is whether cp-watch stopped this tunnel or, for an isolated one, its gate.
func tunnelTripped(ctx context.Context, d tunnelDocker, tunnel *container.InspectResponse) bool {
	if exitedTripped(tunnel) {
		return true
	}
	tag := gateTag(tunnel)
	if tag == "" {
		return false
	}
	gate, found, err := d.inspect(ctx, gateName(tag))
	return err == nil && found && gate.Config != nil && gate.Config.Labels[LabelGateOf] == tag && exitedTripped(&gate)
}

func isOurs(labels map[string]string, slug string, proxyID int64) bool {
	return IsDesktopContainer(labels) && labels[LabelService] == slug && labels[LabelProxy] == strconv.FormatInt(proxyID, 10)
}

type proxiedPair struct {
	earner, tunnel       *container.InspectResponse
	earnerOK, tunnelOK   bool
	earnerName, tunnelNm string
}

func pairOf(ctx context.Context, d tunnelDocker, slug string, proxyID int64) (proxiedPair, error) {
	p := proxiedPair{earnerName: proxiedName(slug, proxyID), tunnelNm: tunnelName(slug, proxyID)}
	if e, found, err := d.inspect(ctx, p.earnerName); err != nil {
		return p, err
	} else if found {
		p.earner = &e
		p.earnerOK = e.Config != nil && isOurs(e.Config.Labels, slug, proxyID)
	}
	if t, found, err := d.inspect(ctx, p.tunnelNm); err != nil {
		return p, err
	} else if found {
		p.tunnel = &t
		p.tunnelOK = t.Config != nil && isOurs(t.Config.Labels, slug, proxyID)
	}
	return p, nil
}

func deployProxied(ctx context.Context, d tunnelDocker, req ProxiedDeploy) (Exit, error) {
	mu := deployLock(req.Slug, req.ProxyID)
	mu.Lock()
	defer mu.Unlock()
	facts := d.facts(ctx)
	if facts.OSType != "" && facts.OSType != "linux" {
		return Exit{}, proxyErr(i18n.T("go.runtime.proxy.needsLinux", "os", facts.OSType))
	}
	image := ImageForArch(req.Service.Docker, facts.Architecture)
	if image == "" {
		return Exit{}, proxyErr(i18n.T("go.runtime.proxy.noImage", "name", req.Service.Name))
	}
	// Built and checked before anything is touched: an entry-level refusal must not
	// cost the copy that is running now.
	if _, err := earnerCreate(req, "check", image, facts.OSType); err != nil {
		return Exit{}, err
	}
	if err := d.pull(ctx, image); err != nil {
		return Exit{}, err
	}
	run, err := d.imageRuns(ctx, image)
	entrypoint, cmd := run.Entrypoint, run.Cmd
	if err != nil {
		return Exit{}, fmt.Errorf("%s: %w", i18n.T("go.runtime.proxy.inspectImageFailed", "image", image), err)
	}
	probe, _ := earnerCreate(req, "check", image, facts.OSType)
	if bootsInitSystem(entrypoint, cmd, probe.Config.Entrypoint, probe.Config.Cmd) {
		return Exit{}, proxyErr(i18n.T("go.runtime.proxy.initImage", "image", image))
	}
	// Settings that cannot work (a host that does not resolve, no tunnel image) must
	// not cost the copy running now either.
	if _, err := tunnelSecretFiles(ctx, req.Proxy, req.OwnIP, fmt.Sprintf("%s-p%d", req.Slug, req.ProxyID)); err != nil {
		return Exit{}, &ProxyError{redact(err.Error(), req.Proxy.secrets())}
	}
	if _, err := TunnelImage(); err != nil {
		return Exit{}, err
	}
	network, err := d.sidecarNetwork(ctx)
	if err != nil {
		return Exit{}, err
	}
	pid := req.ProxyID
	final := tunnelName(req.Slug, pid)
	staged := final + stagedSuffix
	// Left by a deploy that died midway; replaced only if it is ours.
	if ins, found, err := d.inspect(ctx, staged); err != nil {
		return Exit{}, err
	} else if found {
		if ins.Config == nil || !isOurs(ins.Config.Labels, req.Slug, pid) {
			return Exit{}, proxyErr(i18n.T("go.runtime.proxy.stagedInTheWay", "name", staged))
		}
		// One younger than the sweep age belongs to a deploy still running, in this
		// app or another one on the same Docker host; removing it would cut that
		// deploy's tunnel after it may already have removed the old pair.
		if created, perr := time.Parse(time.RFC3339Nano, ins.Created); perr == nil && time.Since(created) < staleTestTunnel {
			return Exit{}, proxyErr(i18n.T("go.runtime.proxy.busy", "slug", req.Slug, "proxy", pid))
		}
		removeSidecar(d, ins.ID)
	}
	// The new tunnel proves an exit while the old pair keeps running, so a tunnel that
	// cannot start costs nothing. Only then does the old pair go.
	sidecarID, exit, err := startSidecar(ctx, d, staged, req.Slug, network, &pid, req.Proxy, req.OwnIP, isolatedEarner(req.Service))
	if err != nil {
		return Exit{}, err
	}
	proxiedSwap.Lock()
	_, err = removeProxied(ctx, d, req.Slug, req.ProxyID, StopTimeoutSeconds(req.Service))
	if err == nil {
		err = d.rename(ctx, sidecarID, final)
	}
	proxiedSwap.Unlock()
	if err != nil {
		removeSidecar(d, sidecarID)
		return Exit{}, err
	}
	opts, err := earnerCreate(req, sidecarID, image, facts.OSType)
	if err != nil {
		removeSidecar(d, sidecarID)
		return Exit{}, err
	}
	applyInit(opts.HostConfig, catalogDisablesInit(req.Service) || bringsOwnInit(entrypoint, cmd, opts.Config.Entrypoint, opts.Config.Cmd), facts.OSType)
	// With CASHPILOT_EARNER_SECRETS=file the secret values reach the copy as a file
	// (secretenv.go). The env is the one earnerCreate built, from the config itself.
	secrets := planSecrets(req.Service, req.Slug, envMap(opts.Config.Env), opts.Config.Cmd, opts.Config.Entrypoint, run, ArchFamily(facts.Architecture))
	if secrets != nil {
		secrets.apply(opts.Config)
	}
	earnerID, err := d.create(ctx, opts)
	if err != nil {
		removeSidecar(d, sidecarID)
		return Exit{}, proxyErrFrom(redact(i18n.T("go.runtime.proxy.copyRefused", "error", err.Error()), req.Proxy.secrets()), err)
	}
	if secrets != nil {
		if err := d.copyTo(ctx, earnerID, "/", secrets.archive()); err != nil {
			removeQuietly(d, earnerID, 2)
			removeSidecar(d, sidecarID)
			return Exit{}, &ProxyError{redact(i18n.T("go.runtime.proxy.copyRefused", "error", err.Error()), req.Proxy.secrets())}
		}
	}
	if err := d.start(ctx, earnerID); err != nil {
		removeQuietly(d, earnerID, 2)
		removeSidecar(d, sidecarID)
		return Exit{}, proxyErrFrom(redact(i18n.T("go.runtime.proxy.copyStartFailed", "error", err.Error()), req.Proxy.secrets()), err)
	}
	return exit, nil
}

func live(ins *container.InspectResponse) bool {
	return ins != nil && ins.State != nil && (ins.State.Status == "running" || ins.State.Status == "restarting")
}

// stopProxied stops the tunnel, then its earner, and reports whether either was
// running.
//
// The tunnel goes first so a stop that fails halfway never leaves a ready tunnel
// beside a stopped earner: the status read starts an earner in that state, which
// would undo the owner's stop. An earner left running after its tunnel stopped sits
// in a namespace with no way out, so it does not leak, and earnerAction leaves it
// alone because the tunnel is not running.
func stopProxied(ctx context.Context, d tunnelDocker, slug string, proxyID int64, timeout int) (bool, error) {
	p, err := pairOf(ctx, d, slug, proxyID)
	if err != nil {
		return false, err
	}
	if !p.earnerOK && !p.tunnelOK {
		return false, noProxiedCopy(slug, proxyID)
	}
	wasRunning := (p.earnerOK && live(p.earner)) || (p.tunnelOK && live(p.tunnel))
	if p.tunnelOK {
		// A tunnel removed since pairOf read it is as good as stopped: with no
		// tunnel the status read never starts the earner, so stop it too.
		if err := d.stop(ctx, p.tunnelNm, 10); err != nil && !cerrdefs.IsNotFound(err) {
			return wasRunning, err
		}
		// Its gate holds the proxy session; a Start makes a new one anyway.
		if tag := gateTag(p.tunnel); tag != "" && gateRunning(ctx, d, tag) {
			if err := d.stop(ctx, gateName(tag), 10); err != nil && !cerrdefs.IsNotFound(err) {
				return wasRunning, err
			}
		}
	}
	if p.earnerOK {
		return wasRunning, d.stop(ctx, p.earnerName, stopTimeoutOr(p.earner, timeout))
	}
	return wasRunning, nil
}

func stopTimeoutOr(ins *container.InspectResponse, fromCatalog int) int {
	if fromCatalog > 0 {
		return fromCatalog
	}
	if ins != nil && ins.Config != nil && ins.Config.StopTimeout != nil {
		return *ins.Config.StopTimeout
	}
	return 10
}

// startProxied starts the tunnel, waits for its exit, then the earner.
//
// spec is the proxy as stored now. Its settings are written over the ones the tunnel
// was deployed with (the host is resolved again too, so a provider that moved its
// gateway needs only a Stop and Start). A tunnel still running on other settings is
// stopped first, with its earner, and comes back on the new ones. A host that no
// longer resolves stops the start: the old address may belong to someone else now,
// and cp-tunnel would hand it the proxy login.
//
// An isolated tunnel gets a new gate before it starts (gateUp), also when it ran with
// the same settings but its gate is down. unlessTripped refuses a tunnel or gate that
// cp-watch stopped: only the owner's Start runs it again, on a fresh run.
func startProxied(ctx context.Context, d tunnelDocker, slug string, proxyID int64, timeout int, spec ProxySpec, ownIP string, unlessTripped bool) (Exit, error) {
	p, err := pairOf(ctx, d, slug, proxyID)
	if err != nil {
		return Exit{}, err
	}
	if !p.earnerOK || !p.tunnelOK {
		return Exit{}, noProxiedCopy(slug, proxyID)
	}
	if unlessTripped && tunnelTripped(ctx, d, p.tunnel) {
		return Exit{}, TunnelTripped()
	}
	files, err := tunnelSecretFiles(ctx, spec, ownIP, fmt.Sprintf("%s-p%d", slug, proxyID))
	if err != nil {
		return Exit{}, &ProxyError{redact(err.Error(), spec.secrets())}
	}
	tag := gateTag(p.tunnel)
	running := p.tunnel.State != nil && p.tunnel.State.Status == "running"
	if running {
		current, err := d.readFile(ctx, p.tunnelNm, tunnelSecretDir+"/settings")
		if err != nil || strings.TrimSpace(current) != files["settings"] || (tag != "" && !gateRunning(ctx, d, tag)) {
			if err := d.stop(ctx, p.earnerName, stopTimeoutOr(p.earner, timeout)); err != nil {
				return Exit{}, err
			}
			if err := d.stop(ctx, p.tunnelNm, 10); err != nil {
				return Exit{}, err
			}
			running = false
		}
	}
	if !running {
		full := map[string]string{}
		for _, k := range tunnelSecretKeys {
			full[k] = files[k]
		}
		archive, err := secretTar(full)
		if err != nil {
			return Exit{}, err
		}
		if err := d.copyTo(ctx, p.tunnelNm, tunnelSecretDir, archive); err != nil {
			return Exit{}, proxyErr(i18n.T("go.runtime.proxy.handSettingsFailedCap", "error", err))
		}
		if tag != "" {
			network, err := d.sidecarNetwork(ctx)
			if err != nil {
				return Exit{}, err
			}
			// The gate runs the tunnel's own image, which knows its role.
			image := ""
			if p.tunnel.Config != nil {
				image = p.tunnel.Config.Image
			}
			if image == "" {
				if image, err = TunnelImage(); err != nil {
					return Exit{}, err
				}
			}
			if err := gateUp(ctx, d, p.tunnelNm, tag, network, image, files); err != nil {
				return Exit{}, &ProxyError{redact(err.Error(), spec.secrets())}
			}
		}
	}
	if err := d.start(ctx, p.tunnelNm); err != nil {
		return Exit{}, err
	}
	exit, err := waitReadyGated(ctx, d, p.tunnelNm, tag)
	if err != nil {
		return Exit{}, err
	}
	earner, found, err := d.inspect(ctx, p.earnerName)
	if err != nil || !found {
		return Exit{}, proxyErr(i18n.T("go.runtime.proxy.copyWentAway", "slug", slug))
	}
	if earner.State != nil && earner.State.Status == "running" {
		return exit, d.restart(ctx, p.earnerName, stopTimeoutOr(&earner, timeout))
	}
	return exit, d.start(ctx, p.earnerName)
}

// restartProxied restarts the earner of one running proxied copy where it is, for a
// health signal a restart clears (web app/proxy_tunnel.py restart). Never a stop and a
// start: a start that failed after the stop would leave the copy down, and nothing
// brings an earner back while its tunnel is stopped. The tunnel is left alone.
//
// It refuses an earner that is not running, and a copy whose tunnel is not running or
// has not proved its exit. The owner and the traffic cap stop the tunnel too, so a
// copy either of them stopped is refused here. It runs under the copy's deploy lock,
// so it never lands inside a redeploy of the same copy.
func restartProxied(ctx context.Context, d tunnelDocker, slug string, proxyID int64, timeout int) error {
	mu := deployLock(slug, proxyID)
	mu.Lock()
	defer mu.Unlock()
	p, err := pairOf(ctx, d, slug, proxyID)
	if err != nil {
		return err
	}
	if !p.earnerOK || !p.tunnelOK {
		return noProxiedCopy(slug, proxyID)
	}
	if p.tunnel.State == nil || p.tunnel.State.Status != "running" {
		return proxyErr(i18n.T("go.runtime.proxy.tunnelNotRunning", "name", p.earnerName))
	}
	out, err := d.readFile(ctx, p.tunnelNm, tunnelReadyFile)
	if _, ready := parseReady(out); err != nil || !ready {
		return proxyErr(i18n.T("go.runtime.proxy.exitUnproved", "name", p.earnerName))
	}
	if p.earner.State == nil || p.earner.State.Status != "running" {
		return proxyErr(i18n.T("go.runtime.proxy.earnerNotRunning", "name", p.earnerName))
	}
	return d.restart(ctx, p.earnerName, stopTimeoutOr(p.earner, timeout))
}

func removeProxied(ctx context.Context, d tunnelDocker, slug string, proxyID int64, timeout int) ([]string, error) {
	p, err := pairOf(ctx, d, slug, proxyID)
	if err != nil {
		return nil, err
	}
	var removed []string
	// The earner first, so no tunnel is removed under a running earner.
	if p.earnerOK {
		_ = d.stop(ctx, p.earnerName, stopTimeoutOr(p.earner, timeout))
		// By the rule the removal plan reads: the earner keeps its data.
		anonymous, _ := containerTakes(roleProxiedEarner, false, nil, nil)
		if err := d.remove(ctx, p.earnerName, anonymous); err != nil {
			return removed, err
		}
		removed = append(removed, p.earnerName)
	}
	if p.tunnelOK {
		_ = d.stop(ctx, p.tunnelNm, 10)
		anonymous, _ := containerTakes(roleTunnel, false, nil, nil)
		if err := d.remove(ctx, p.tunnelNm, anonymous); err != nil {
			return removed, err
		}
		removed = append(removed, p.tunnelNm)
		dropGate(d, gateTag(p.tunnel))
	}
	return removed, nil
}

func removeAllProxied(ctx context.Context, d tunnelDocker, slug string) ([]string, error) {
	mine, err := proxiedOf(ctx, d, slug)
	if err != nil {
		return nil, err
	}
	// Earners first, so no tunnel is removed under a running earner.
	sort.SliceStable(mine, func(i, j int) bool {
		return mine[i].Labels[LabelRole] != RoleTunnel && mine[j].Labels[LabelRole] == RoleTunnel
	})
	var removed []string
	for _, c := range mine {
		_ = d.stop(ctx, c.ID, 10)
		// By the rule the removal plan reads: an earner keeps its data, a tunnel's
		// secrets go with it.
		anonymous, _ := containerTakes(proxiedRole(c.Labels), false, nil, nil)
		if err := d.remove(ctx, c.ID, anonymous); err != nil {
			return removed, err
		}
		removed = append(removed, summaryName(c))
		dropGate(d, c.Labels[LabelGate])
	}
	return removed, nil
}

// proxiedOf are slug's proxied containers, earners and tunnels: the ones
// removeAllProxied takes, and the removal plan reads.
func proxiedOf(ctx context.Context, d tunnelDocker, slug string) ([]container.Summary, error) {
	found, err := d.list(ctx, LabelManaged+"=true", LabelRuntime+"="+desktopRuntime, LabelService+"="+slug, LabelProxy)
	if err != nil {
		return nil, err
	}
	var mine []container.Summary
	for _, c := range found {
		if c.Labels[LabelService] == slug && IsDesktopContainer(c.Labels) && c.Labels[LabelProxy] != "" {
			mine = append(mine, c)
		}
	}
	return mine, nil
}

func summaryName(c container.Summary) string {
	if len(c.Names) > 0 {
		return strings.TrimPrefix(c.Names[0], "/")
	}
	return c.ID
}

// earnerAction is what the status read does to an earner: "restart", "start" or "".
//
// Nothing happens until the tunnel is running and has written its ready file, which
// it does only after its firewall is loaded and an exit through the tunnel was seen.
// So an earner never enters a namespace that could still leak, after a reboot or a
// daemon restart included.
//
// A running earner whose tunnel started after it sits in the old namespace, which has
// no way out: it does not leak, it just stops earning until it is restarted into the
// new one. An earner that is not running while its tunnel is up was stopped by a
// reboot or its own crash, never by the owner or the cap, which stop the tunnel too;
// it is started.
func earnerAction(earnerStatus, earnerStartedAt, tunnelStatus, tunnelStartedAt string, ready bool) string {
	if !ready || tunnelStatus != "running" {
		return ""
	}
	switch earnerStatus {
	case "running":
		if tunnelStartedAt > earnerStartedAt {
			return "restart"
		}
	case "exited", "created":
		return "start"
	}
	return ""
}

func startedAt(ins container.InspectResponse) string {
	if ins.State == nil {
		return ""
	}
	return ins.State.StartedAt
}

// testTunnelSlug is the service label of a throwaway Test tunnel.
const testTunnelSlug = "proxy-test"

// staleTestTunnel is how old a Test tunnel must be before the status read removes
// it. A test lasts at most TunnelReadyTimeout, so an older one was left behind by an
// app that quit during the test.
const staleTestTunnel = 5 * time.Minute

// sweepTestTunnels removes Test tunnels older than staleTestTunnel, and staged
// tunnels as old: a deploy is past its ready timeout by then, so the deploy that
// staged it died, and it holds the proxy login while no status read reports it.
//
// A staged tunnel is removed under its service's lock, taken only if nobody
// holds it now: a deploy of the copy, in this Desktop process or another one,
// holds it while it waits to swap the tunnel in, however long it waits. Under
// the lock the tunnel is looked up again, and only the one the list saw goes.
func sweepTestTunnels(ctx context.Context, d tunnelDocker, now time.Time, locks *slughold.Locker) {
	if staged, err := d.list(ctx, LabelManaged+"=true", LabelRuntime+"="+desktopRuntime, LabelRole+"="+RoleTunnel, LabelProxy); err == nil {
		for _, c := range staged {
			if c.Labels[LabelProxy] != "" && strings.HasSuffix(summaryName(c), stagedSuffix) && now.Sub(time.Unix(c.Created, 0)) >= staleTestTunnel {
				id, perr := strconv.ParseInt(c.Labels[LabelProxy], 10, 64)
				if perr != nil {
					continue
				}
				slug := c.Labels[LabelService]
				ownChangeBeforeHold("staged", slug)
				hctx, h, release, err := locks.TryLockWithin(ctx, slug, heldChangeBound)
				if err != nil {
					continue
				}
				sweepStagedHeld(hctx, h, d, slug, id, c.ID, summaryName(c))
				release()
			}
		}
	}
	sweepGates(ctx, d, now)
	found, err := d.list(ctx, LabelManaged+"=true", LabelRuntime+"="+desktopRuntime, LabelRole+"="+RoleTunnel, LabelService+"="+testTunnelSlug)
	if err != nil {
		return
	}
	for _, c := range found {
		if c.Labels[LabelService] != testTunnelSlug || c.Labels[LabelRole] != RoleTunnel || c.Labels[LabelProxy] != "" {
			continue
		}
		if now.Sub(time.Unix(c.Created, 0)) < staleTestTunnel {
			continue
		}
		removeQuietly(d, c.ID, 2)
	}
}

// sweepStagedHeld removes staged tunnel id (name) of slug's copy through
// proxyID, under slug's lock, which h holds: only if the name still holds
// that container.
func sweepStagedHeld(ctx context.Context, h slughold.HeldSlug, d tunnelDocker, slug string, proxyID int64, id, name string) {
	if slughold.Verify(h, slug) != nil {
		return
	}
	ctx, cancel := cleanupWithin(ctx, 2)
	defer cancel()
	// A deploy of this copy in this app, which took the service's lock before,
	// may still be waiting to swap it in.
	mu := deployLock(slug, proxyID)
	if !mu.TryLock() {
		return
	}
	defer mu.Unlock()
	if ins, found, err := d.inspect(ctx, name); err != nil || !found || ins.ID != id {
		return
	}
	// The caller's ctx, not a background one: the sweep holds the service's
	// lock, which every change of the service in every Desktop process waits for.
	removeQuietlyWithin(ctx, d, id, 2)
}

// sweepGates removes a gate, or a gate's network, older than staleTestTunnel whose
// isolated tunnel is gone: an app that quit between creating the two left it.
func sweepGates(ctx context.Context, d tunnelDocker, now time.Time) {
	tunnels, err := d.list(ctx, LabelManaged+"=true", LabelRuntime+"="+desktopRuntime, LabelGate)
	if err != nil {
		return
	}
	served := map[string]bool{}
	for _, c := range tunnels {
		if tag := c.Labels[LabelGate]; tag != "" && IsDesktopContainer(c.Labels) {
			served[tag] = true
		}
	}
	gates, err := d.list(ctx, LabelManaged+"=true", LabelRuntime+"="+desktopRuntime, LabelGateOf)
	if err != nil {
		return
	}
	gated := map[string]bool{}
	for _, c := range gates {
		tag := c.Labels[LabelGateOf]
		if tag == "" || !IsDesktopContainer(c.Labels) {
			continue
		}
		gated[tag] = true
		if !served[tag] && summaryName(c) == gateName(tag) && now.Sub(time.Unix(c.Created, 0)) >= staleTestTunnel {
			dropGate(d, tag)
		}
	}
	nets, err := d.gateNetworks(ctx)
	if err != nil {
		return
	}
	for _, n := range nets {
		if !served[n.tag] && !gated[n.tag] && n.name == gateName(n.tag) && now.Sub(n.created) >= staleTestTunnel {
			_ = d.removeNetwork(ctx, n.name, n.tag)
		}
	}
}

func proxiedStatus(ctx context.Context, d tunnelDocker) ([]ProxiedCopy, error) {
	return readProxied(ctx, d, true)
}

// readProxied is readProxiedUnder with locks of this process alone.
func readProxied(ctx context.Context, d tunnelDocker, act bool) ([]ProxiedCopy, error) {
	return readProxiedUnder(ctx, d, act, slughold.New(""))
}

// copyKey names one proxied copy: its service and its proxy.
type copyKey struct {
	slug string
	id   int64
}

// proxiedPairs groups the containers of proxied copies by copy, as "earner"
// and "tunnel". A staged tunnel is not part of a copy until it is promoted.
func proxiedPairs(found []container.Summary) map[copyKey]map[string]container.Summary {
	pairs := map[copyKey]map[string]container.Summary{}
	for _, c := range found {
		if !IsDesktopContainer(c.Labels) || strings.HasSuffix(summaryName(c), stagedSuffix) {
			continue
		}
		id, err := strconv.ParseInt(c.Labels[LabelProxy], 10, 64)
		if err != nil {
			continue
		}
		k := copyKey{c.Labels[LabelService], id}
		role := "earner"
		if c.Labels[LabelRole] == RoleTunnel {
			role = "tunnel"
		}
		if pairs[k] == nil {
			pairs[k] = map[string]container.Summary{}
		}
		pairs[k][role] = c
	}
	return pairs
}

// readProxiedUnder lists the proxied copies. With act it also sweeps stale test tunnels
// and starts or restarts an earner whose tunnel is ready (earnerAction), and stops
// a copy whose gate is down; without it, it only reads.
//
// Each of those changes runs under the copy's service's lock, taken from locks
// only if nobody holds it now: a change of the service in this Desktop process
// or another one may be stopping, replacing or removing the copy, and its pair
// is read again under the lock before anything is done. A copy whose lock is
// taken is only read, and the next pass acts on it.
func readProxiedUnder(ctx context.Context, d tunnelDocker, act bool, locks *slughold.Locker) ([]ProxiedCopy, error) {
	if act {
		sweepTestTunnels(ctx, d, time.Now(), locks)
	}
	// The whole read and what it does under the mutex, each copy's change
	// included, ends with this bound.
	ctx, release := holdSwapWithin(ctx, heldChangeBound)
	defer release()
	found, err := d.list(ctx, LabelManaged+"=true", LabelRuntime+"="+desktopRuntime, LabelProxy)
	if err != nil {
		return nil, err
	}
	pairs := proxiedPairs(found)
	keys := make([]copyKey, 0, len(pairs))
	for k := range pairs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].slug != keys[j].slug {
			return keys[i].slug < keys[j].slug
		}
		return keys[i].id < keys[j].id
	})
	out := make([]ProxiedCopy, 0, len(keys))
	for _, k := range keys {
		cp, wants := readCopy(ctx, d, k, pairs[k], act)
		if act && wants {
			if hctx, h, release, err := locks.TryLockWithin(ctx, k.slug, heldChangeBound); err == nil {
				if acted, ok := actOnCopy(hctx, h, locks, d, k); ok {
					cp = acted
				}
				release()
			}
		}
		out = append(out, cp)
	}
	return out, nil
}

// actOnCopy reads copy k again under its service's lock, which h holds, and
// makes the change the read calls for (readProxiedUnder). ok is false when the
// copy is gone or cannot be read now.
func actOnCopy(ctx context.Context, h slughold.HeldSlug, locks *slughold.Locker, d tunnelDocker, k copyKey) (ProxiedCopy, bool) {
	if locks.Check(h, k.slug) != nil {
		return ProxiedCopy{}, false
	}
	found, err := d.list(ctx, LabelManaged+"=true", LabelRuntime+"="+desktopRuntime, LabelProxy+"="+strconv.FormatInt(k.id, 10), LabelService+"="+k.slug)
	if err != nil {
		return ProxiedCopy{}, false
	}
	pair, ok := proxiedPairs(found)[k]
	if !ok {
		return ProxiedCopy{}, false
	}
	cp, _ := copyStatus(ctx, d, k, pair, true, true)
	return cp, true
}

// readCopy is copyStatus without its changes, and whether it would make one.
// With status it reads as the status pass does (ProxiedStatus).
func readCopy(ctx context.Context, d tunnelDocker, k copyKey, pair map[string]container.Summary, status bool) (ProxiedCopy, bool) {
	return copyStatus(ctx, d, k, pair, status, false)
}

// copyStatus is the status of copy k from its pair, and whether the status
// calls for a change. With status it reads as the status pass does: an
// isolated earner whose tunnel is down counts as stopped. With act it also
// makes the change: the caller holds the service's lock.
func copyStatus(ctx context.Context, d tunnelDocker, k copyKey, pair map[string]container.Summary, status, act bool) (cp ProxiedCopy, wants bool) {
	cp = ProxiedCopy{Slug: k.slug, ProxyID: k.id, Name: proxiedName(k.slug, k.id), Status: "missing", TunnelStatus: "missing"}
	earner, hasEarner := pair["earner"]
	tunnel, hasTunnel := pair["tunnel"]
	var tunnelIns, earnerIns container.InspectResponse
	if hasTunnel {
		cp.TunnelStatus = string(tunnel.State)
		cp.TunnelContainerID = tunnel.ID
		if ins, ok, err := d.inspect(ctx, tunnel.ID); err == nil && ok {
			tunnelIns = ins
			cp.TunnelStartedAt = startedAt(ins)
			cp.AppStarts = ins.HostConfig == nil || ins.HostConfig.RestartPolicy.Name == "" || ins.HostConfig.RestartPolicy.Name == "no"
			cp.Isolated = gateTag(&ins) != ""
			cp.Tripped = tunnelTripped(ctx, d, &ins)
			// An inner whose gate is down has no way out and its ready file stays:
			// it is stopped, with its earner, and the app's next pass starts both
			// on a new gate. A gate that tripped holds them instead.
			if cp.Isolated && cp.TunnelStatus == "running" && !gateRunning(ctx, d, gateTag(&ins)) {
				wants = true
				if act {
					if hasEarner {
						_ = d.stop(ctx, earner.ID, stopTimeoutOr(nil, 0))
					}
					if err := d.stop(ctx, tunnel.ID, 10); err == nil {
						cp.TunnelStatus = "exited"
					}
				}
			}
		}
		if cp.TunnelStatus == "running" {
			if out, err := d.readFile(ctx, tunnel.ID, tunnelReadyFile); err == nil {
				if e, ok := parseReady(out); ok {
					cp.ExitIP, cp.ExitCountry = e.IP, e.Country
				}
			}
			// Traffic is the sidecar's: the earner has no interface of its own, so
			// every byte it moves crosses the sidecar's eth0.
			cp.NetRxBytes, cp.NetTxBytes = d.netCounters(ctx, tunnel.ID)
		}
	}
	if hasEarner {
		cp.Name = summaryName(earner)
		cp.Status = string(earner.State)
		if status && cp.Isolated && cp.TunnelStatus != "running" && cp.Status == "running" {
			cp.Status = "exited"
		}
		cp.ContainerID = earner.ID
		if ins, ok, err := d.inspect(ctx, earner.ID); err == nil && ok {
			earnerIns = ins
		}
		action := earnerAction(cp.Status, startedAt(earnerIns), cp.TunnelStatus, startedAt(tunnelIns), cp.ExitIP != "")
		wants = wants || action != ""
		if !act {
			action = ""
		}
		var actErr error
		switch action {
		case "restart":
			actErr = d.restart(ctx, earner.ID, stopTimeoutOr(&earnerIns, 0))
		case "start":
			actErr = d.start(ctx, earner.ID)
		}
		if action != "" && actErr == nil {
			cp.Status = "running"
		}
	}
	return cp, wants
}

func testProxy(ctx context.Context, d tunnelDocker, spec ProxySpec, ownIP string) (Exit, error) {
	began := time.Now()
	var suffix [5]byte
	_, _ = io.ReadFull(randReader, suffix[:])
	name := fmt.Sprintf("%stunnel-test-%x", containerName(""), suffix)
	network, err := d.sidecarNetwork(ctx)
	if err != nil {
		return Exit{}, err
	}
	id, exit, err := startSidecar(ctx, d, name, testTunnelSlug, network, nil, spec, ownIP, false)
	if err != nil {
		return Exit{}, err
	}
	removeQuietly(d, id, 2)
	exit.MS = time.Since(began).Milliseconds()
	if proxies.PublicIP(exit.IP) == "" {
		return Exit{}, proxyErr(i18n.T("go.runtime.proxy.exitNotPublic"))
	}
	return exit, nil
}

// DeployProxied deploys (or replaces) the proxied copy of req.Slug through req.ProxyID.
// The old pair goes first, the sidecar starts and proves an exit, and only then is the
// earner created inside its namespace.
func (p *DockerProvider) DeployProxied(ctx context.Context, h slughold.HeldSlug, req ProxiedDeploy) (Exit, error) {
	if err := slughold.Verify(h, req.Slug); err != nil {
		return Exit{}, err
	}
	return withTunnelDocker(&p.fence, func(d tunnelDocker) (Exit, error) { return deployProxied(ctx, d, req) })
}

// StopProxied stops the earner, then its tunnel, and reports whether either was running.
func (p *DockerProvider) StopProxied(ctx context.Context, h slughold.HeldSlug, slug string, proxyID int64, stopTimeoutSeconds int) (bool, error) {
	if err := slughold.Verify(h, slug); err != nil {
		return false, err
	}
	return withTunnelDocker(&p.fence, func(d tunnelDocker) (bool, error) {
		return stopProxied(ctx, d, slug, proxyID, stopTimeoutSeconds)
	})
}

// StartProxied writes spec into the tunnel, starts it, waits for its exit, then
// starts the earner (see startProxied).
func (p *DockerProvider) StartProxied(ctx context.Context, h slughold.HeldSlug, slug string, proxyID int64, stopTimeoutSeconds int, spec ProxySpec, ownIP string, unlessTripped bool) (Exit, error) {
	if err := slughold.Verify(h, slug); err != nil {
		return Exit{}, err
	}
	return withTunnelDocker(&p.fence, func(d tunnelDocker) (Exit, error) {
		return startProxied(ctx, d, slug, proxyID, stopTimeoutSeconds, spec, ownIP, unlessTripped)
	})
}

// RestartProxied restarts the running earner of a proxied copy inside its ready
// tunnel, and nothing else (see restartProxied).
func (p *DockerProvider) RestartProxied(ctx context.Context, h slughold.HeldSlug, slug string, proxyID int64, stopTimeoutSeconds int) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	_, err := withTunnelDocker(&p.fence, func(d tunnelDocker) (struct{}, error) {
		return struct{}{}, restartProxied(ctx, d, slug, proxyID, stopTimeoutSeconds)
	})
	return err
}

// ProxiedLogsMatching is LogsMatching for the earner of slug's proxied copy through proxyID.
func (p *DockerProvider) ProxiedLogsMatching(ctx context.Context, slug string, proxyID int64, since time.Duration, match *regexp.Regexp, lines int) (string, error) {
	return logsMatching(ctx, proxiedName(slug, proxyID), since, match, lines)
}

// RemoveProxied removes the earner, then its tunnel and the tunnel's secret volume.
func (p *DockerProvider) RemoveProxied(ctx context.Context, h slughold.HeldSlug, slug string, proxyID int64, stopTimeoutSeconds int) ([]string, error) {
	if err := slughold.Verify(h, slug); err != nil {
		return nil, err
	}
	return withTunnelDocker(&p.fence, func(d tunnelDocker) ([]string, error) {
		return removeProxied(ctx, d, slug, proxyID, stopTimeoutSeconds)
	})
}

// RemoveAllProxied removes every proxied copy of slug and its tunnel, when the
// service itself is removed.
func (p *DockerProvider) RemoveAllProxied(ctx context.Context, h slughold.HeldSlug, slug string) ([]string, error) {
	if err := slughold.Verify(h, slug); err != nil {
		return nil, err
	}
	return withTunnelDocker(&p.fence, func(d tunnelDocker) ([]string, error) { return removeAllProxied(ctx, d, slug) })
}

// ProxiedStatus is one entry per proxied copy on this machine, and it starts an
// earner whose tunnel is ready but which is not running in it (see earnerAction).
func (p *DockerProvider) ProxiedStatus(ctx context.Context) ([]ProxiedCopy, error) {
	return withTunnelDocker(&p.fence, func(d tunnelDocker) ([]ProxiedCopy, error) {
		return readProxiedUnder(ctx, d, true, p.fence.slugs.get())
	})
}

// ReadProxied is ProxiedStatus without its actions: it only reads.
func (p *DockerProvider) ReadProxied(ctx context.Context) ([]ProxiedCopy, error) {
	return withTunnelDocker(&p.fence, func(d tunnelDocker) ([]ProxiedCopy, error) { return readProxied(ctx, d, false) })
}

// TestProxy starts a throwaway tunnel, reads the exit IP it gets, and removes it on
// every path. It passes only when the exit IP is public and is not this machine's.
func (p *DockerProvider) TestProxy(ctx context.Context, spec ProxySpec, ownIP string) (Exit, error) {
	return withTunnelDocker(&p.fence, func(d tunnelDocker) (Exit, error) { return testProxy(ctx, d, spec, ownIP) })
}
