package runtime

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/internal/dockerhost"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// The host-copy list of the Linux Secure VM (docs/design/secure-linux-vm.md,
// "Before the command is shown"). It reads every engine Desktop can open: the
// one it resolves for its own work, the default socket, each socket a common
// runtime leaves in the home folder and Podman's. Each list is unfiltered
// and asks for every state, and allow.IsHostCopy picks the copies.

// hostCopyListTimeout bounds the list on one engine.
const hostCopyListTimeout = 5 * time.Second

// hostCopyInfoTimeout bounds each of the two reads of /info that name one
// engine (engineID), as pinInfoTimeout bounds the read that checks it.
const hostCopyInfoTimeout = pinInfoTimeout

// hostCopyDialTimeout bounds the dial that tells an engine from a socket
// nobody listens on.
const hostCopyDialTimeout = 2 * time.Second

// ListHostCopies lists the host copies of the allowlisted earners on every
// engine Desktop can open, and names in Read each engine it read, empty or
// not. A socket is named by its path after symlinks, and each engine by the
// socket file there and the ID it gives (engineID). A socket this account
// may not open is skipped and named in Skipped: Desktop cannot read it, so
// it does not check it for copies. An ssh context is skipped the same way,
// because Desktop refuses to use it. A list that fails, or a socket nobody
// listens on, fails the whole call, naming the engine: a copy there cannot
// be ruled out.
func ListHostCopies(ctx context.Context) (allow.Scan, error) {
	l := &hostCopyLister{seen: map[string]bool{}}
	if err := l.resolved(ctx); err != nil {
		return allow.Scan{}, err
	}
	home, _ := os.UserHomeDir()
	for _, path := range append([]string{dockerhost.DefaultSocket}, dockerhost.FallbackCandidates(home)...) {
		if err := l.socket(ctx, path, "unix://"+path); err != nil {
			return allow.Scan{}, err
		}
	}
	// A socket read through one of Podman's paths is Podman's, whatever
	// its own name after symlinks. One read before through another path
	// keeps what that read found.
	l.podman = true
	for _, path := range dockerhost.PodmanCandidates() {
		if err := l.socket(ctx, path, "unix://"+path); err != nil {
			return allow.Scan{}, err
		}
	}
	return l.scan, nil
}

type hostCopyLister struct {
	scan allow.Scan
	// seen are the sockets already read, by their path after symlinks.
	seen map[string]bool
	// context, config, certPath and tlsVerify say how Desktop reached the
	// resolved engine over tcp, for the command that removes a copy there
	// (allow.HostCopy).
	context, config, certPath string
	tlsVerify                 bool
	// podman is set while the list reads a socket through one of Podman's
	// paths, so its copies carry HostCopy.Podman.
	podman bool
}

// resolveEndpoint is dockerhost.Resolve; tests change the context store
// right after it.
var resolveEndpoint = dockerhost.Resolve

// resolved reads the engine Desktop resolves for its own work, through the
// same client, so DOCKER_HOST and a TLS context behave as they do there.
func (l *hostCopyLister) resolved(ctx context.Context) error {
	ep := resolveEndpoint()
	if ep.SSH != "" {
		l.scan.Skipped = append(l.scan.Skipped, ep.SSH)
		return nil
	}
	cli, err := dockerClient()
	if err != nil {
		return err
	}
	host := cli.DaemonHost()
	cli.Close()
	if path, ok := strings.CutPrefix(host, "unix://"); ok {
		// DOCKER_HOST or a context names the engine Desktop works with. Its
		// socket goes away when the engine stops, and its copies come back
		// when it starts. A missing socket there is an engine that cannot
		// be read, not an empty one. The client's default socket and the
		// sockets found in the home folder are only guesses: a missing one
		// is no engine. A socket file that nobody listens on fails the list
		// wherever it is (socketAt).
		named := os.Getenv("DOCKER_HOST") != "" || ep.Named
		l.podman = onPodmanPath(path)
		defer func() { l.podman = false }()
		return l.socketAt(ctx, path, "", named)
	}
	// The command that removes a copy here names this engine the way Desktop
	// reached it: by the context that named it, in the config folder Desktop
	// read it from, or by DOCKER_HOST's address with DOCKER_CERT_PATH's TLS.
	// A terminal's own DOCKER_HOST, DOCKER_CONFIG or context then cannot
	// send it to another engine.
	if os.Getenv("DOCKER_HOST") == "" {
		// The client resolved the engine again. When the context moved in
		// between, its address and the context read first name two
		// engines, and a command built from them would miss the copies.
		if host != ep.Host {
			return fmt.Errorf("%s: %w", host, ErrEngineChanged)
		}
		if ep.Named {
			l.context, l.config = ep.Context, ep.Config
		}
	} else if certs := os.Getenv("DOCKER_CERT_PATH"); certs != "" {
		// The client reads a relative folder from Desktop's working
		// directory; the command runs in a terminal with its own.
		if abs, err := filepath.Abs(certs); err == nil {
			certs = abs
		}
		l.certPath, l.tlsVerify = certs, os.Getenv("DOCKER_TLS_VERIFY") != ""
	}
	return l.list(ctx, "", host, nil)
}

// onPodmanPath reports path as one of Podman's socket paths, however it is
// spelled: relative, with "./" or "//", or through a linked folder. The
// last name is not followed, so a docker path that links to Podman's socket
// is not Podman's path.
func onPodmanPath(path string) bool {
	at, err := os.Lstat(path)
	if err != nil {
		return false
	}
	for _, p := range dockerhost.PodmanCandidates() {
		if info, err := os.Lstat(p); err == nil && os.SameFile(at, info) {
			return true
		}
	}
	return false
}

// socket reads the engine on a unix socket. engine is the address the
// copies carry, "" for the resolved engine. A path with nothing there is
// skipped without a word.
func (l *hostCopyLister) socket(ctx context.Context, path, engine string) error {
	return l.socketAt(ctx, path, engine, false)
}

// socketAt is socket. With named, a path with nothing there fails the list.
// A socket file that nobody listens on fails it, named or not: its engine
// stopped, and it starts its copies again when it starts. The path is
// followed through its symlinks once (realPath), and the copies' addresses
// use that real path, absolute. The socket file there is opened once (openSocket): the dial
// and the list both go to it, and the copies carry its device and inode,
// so a later remove goes only to that file. A link or another socket that
// takes the path's place never passes for the engine read here.
func (l *hostCopyLister) socketAt(ctx context.Context, path, engine string, named bool) error {
	real, err := realPath(path)
	var info fs.FileInfo
	if err == nil {
		info, err = os.Stat(real)
	}
	switch {
	case named && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)):
		return fmt.Errorf("%s: the engine is not running: %w", path, err)
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		// A file where a folder of the path should be holds no socket either.
		return nil
	case errors.Is(err, fs.ErrPermission):
		l.scan.Skipped = append(l.scan.Skipped, path)
		return nil
	case err != nil:
		return fmt.Errorf("%s: %w", path, err)
	case info.Mode()&fs.ModeSocket == 0 && named:
		return fmt.Errorf("%s: not a socket", path)
	case info.Mode()&fs.ModeSocket == 0:
		return nil
	}
	if l.seen[real] {
		return nil
	}
	l.seen[real] = true
	addr := "unix://" + real
	if engine != "" {
		engine = addr
	}
	sock, err := openSocket(real)
	if err == nil {
		defer sock.Close()
		dctx, cancel := context.WithTimeout(ctx, hostCopyDialTimeout)
		var conn net.Conn
		conn, err = sock.dial(dctx)
		cancel()
		if err == nil {
			conn.Close()
		}
	}
	switch dialState(err) {
	case endpointPresent:
		if afterSocketProbe != nil {
			afterSocketProbe()
		}
		return l.list(ctx, engine, addr, sock)
	case endpointAbsent:
		if named {
			return fmt.Errorf("%s: the engine is not running: %w", path, err)
		}
		return nil
	case endpointDenied:
		l.scan.Skipped = append(l.scan.Skipped, path)
		return nil
	}
	return fmt.Errorf("%s: %w", path, err)
}

// afterSocketProbe, when set (tests only), runs in socketAt after the dial
// found an engine on the socket and before the list.
var afterSocketProbe func()

// list adds the host copies on the engine at addr. engine is what they
// carry as their Engine. sock is the socket file of a unix addr, nil over
// tcp.
func (l *hostCopyLister) list(ctx context.Context, engine, addr string, sock *pinnedSocket) error {
	cli, err := clientOn(engine, addr, sock)
	if err != nil {
		return fmt.Errorf("%s: %w", addr, err)
	}
	defer cli.Close()
	var how allow.HostCopy
	if engine == "" && !strings.HasPrefix(addr, "unix://") {
		how = allow.HostCopy{Context: l.context, Config: l.config, CertPath: l.certPath, TLSVerify: l.tlsVerify}
	}
	if sock != nil {
		how.Socket = sock.id
	}
	// Before the list's own bound starts, so a slow /info leaves the list
	// and its inspects all of theirs.
	if how.Daemon, err = engineID(ctx, cli); err != nil {
		return fmt.Errorf("%s: %w", addr, err)
	}
	lctx, cancel := context.WithTimeout(ctx, hostCopyListTimeout)
	defer cancel()
	res, err := cli.ContainerList(lctx, client.ContainerListOptions{All: true})
	if err != nil {
		return fmt.Errorf("%s: %w", addr, err)
	}
	l.scan.Read = append(l.scan.Read, allow.EngineRef{Addr: addr, Socket: how.Socket, Daemon: how.Daemon})
	for _, c := range res.Items {
		name := c.ID
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		slug, ok := allow.IsHostCopy(c.Labels, name, c.Image)
		if !ok && listedByID(c.Image, c.ImageID) {
			// Docker lists the image ID once the tag the container came from
			// has moved. The inspect keeps the name it was made from, as the
			// gate reads it.
			image, gone, err := inspectImage(lctx, cli, c.ID)
			if err != nil {
				return fmt.Errorf("%s: %w", addr, err)
			}
			if gone {
				continue
			}
			slug, ok = allow.IsHostCopy(c.Labels, name, image)
		}
		if !ok {
			continue
		}
		l.scan.Copies = append(l.scan.Copies, allow.HostCopy{
			Engine: engine, Addr: addr, ID: c.ID, Name: name, Slug: slug, State: string(c.State),
			Ours: IsDesktopContainer(c.Labels), Context: how.Context, Config: how.Config, CertPath: how.CertPath, TLSVerify: how.TLSVerify,
			Podman: l.podman && strings.HasPrefix(addr, "unix://"), Socket: how.Socket, Daemon: how.Daemon,
		})
	}
	return nil
}

// engineID is the ID the engine on cli gives on /info, when two reads give
// the same one: Docker keeps it across restarts, so a new socket file of the
// same engine names the same ID (allow.EngineRef.Same). Podman's compat API
// gives a new one on each read, which names nothing, so that engine gets "".
// So does an engine that refuses /info (refusesInfo), as a
// docker-socket-proxy that lets the list through does: each read there gives
// none. On a unix socket such an engine is then named by its address and
// socket file only; over tcp it names nothing to check it by, so a pinned
// request there fails (OnEngine) and its copies are listed but never
// removed. A read that fails in any other way, or takes longer than
// hostCopyInfoTimeout, fails: the engine may give its ID on the next read,
// and copies read with none would then never name the same engine again.
// Each read has its own bound, so a socket-activated engine that starts on
// the first read leaves the second all of its time. The reads come before
// the list's bound starts, so a slow /info uses up none of the time the list
// and its inspects have.
func engineID(ctx context.Context, cli *client.Client) (string, error) {
	var ids [2]string
	for i := range ids {
		ictx, cancel := context.WithTimeout(ctx, hostCopyInfoTimeout)
		res, err := cli.Info(ictx, client.InfoOptions{})
		cancel()
		switch {
		case refusesInfo(err):
			return "", nil
		case err != nil:
			return "", fmt.Errorf("reading the engine's ID: %w", err)
		}
		ids[i] = res.Info.ID
	}
	if ids[0] != ids[1] {
		return "", nil
	}
	return ids[0], nil
}

// refusesInfo reports an answer to /info that refuses it: 401, 403 or 404.
func refusesInfo(err error) bool {
	return cerrdefs.IsUnauthorized(err) || cerrdefs.IsPermissionDenied(err) || cerrdefs.IsNotFound(err)
}

// listedByID reports a list entry whose Image is an image ID, not a name.
func listedByID(image, imageID string) bool {
	if image == "" || image == imageID || strings.HasPrefix(image, "sha256:") {
		return true
	}
	if len(image) < 12 || len(image) > 64 {
		return false
	}
	for _, r := range image {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

// inspectImage is the image name container id was made from. gone is true
// when the container went after the list.
func inspectImage(ctx context.Context, cli *client.Client, id string) (image string, gone bool, err error) {
	r, err := cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if cerrdefs.IsNotFound(err) {
		return "", true, nil
	}
	if err != nil {
		return "", false, err
	}
	if r.Container.Config != nil {
		image = r.Container.Config.Image
	}
	return image, false, nil
}

// ResolvedEngine is the address of the engine Desktop resolves now, as a
// host copy of that engine carries it in HostCopy.Addr. It dials nothing.
func ResolvedEngine() (string, error) {
	cli, err := dockerClient()
	if err != nil {
		return "", err
	}
	defer cli.Close()
	return cli.DaemonHost(), nil
}

// ErrEngineChanged is the engine Desktop resolves moving to another address
// between a list and what follows it, or a request pinned to one engine
// (OnEngine) meeting a client of another.
var ErrEngineChanged = errors.New("the Docker engine changed during the list")

// beforeHostCopyRemove, when set (tests only), runs in RemoveHostCopy
// after its checks and before it sends the remove.
var beforeHostCopyRemove func()

// RemoveHostCopy removes the copy c on its engine (Engine "" is the engine
// Desktop resolves), forced and without its volumes, by its ID. For the
// resolved engine, a remove fails when that engine is another one now. The
// remove is pinned to the engine the list read c on (OnEngine with c's
// ref), over tcp as on a unix socket: it goes only on a connection where
// the engine gave the ID the list read (HostCopy.Daemon), and fails with
// ErrEngineChanged, with nothing but /info sent, when the engine there gives
// another. A copy whose list read no ID names nothing to check its engine
// by over tcp, and its remove fails the same way. On a unix socket it first
// opens the socket file at the path the list read (openRef), and fails
// before anything is sent when a link or another socket file than the one
// the list read (HostCopy.Socket) is there now. On Linux each connection
// then goes to that open file, so a link that takes the path's place after
// the check cannot take the remove to another engine. A container that is
// already gone counts as removed, only on the engine that listed it. A
// fresh list then reads the engine again. A remove is never gated.
func RemoveHostCopy(ctx context.Context, c allow.HostCopy) error {
	at := c.Engine
	if at == "" {
		at = c.Addr
	}
	ref := allow.EngineRef{Addr: at, Socket: c.Socket, Daemon: c.Daemon}
	var sock *pinnedSocket
	if strings.HasPrefix(at, "unix://") {
		s, err := openRef(ref)
		if err != nil {
			return err
		}
		defer s.Close()
		sock = s
	}
	cli, err := clientOn(c.Engine, at, sock)
	if err != nil {
		return err
	}
	defer cli.Close()
	if beforeHostCopyRemove != nil {
		beforeHostCopyRemove()
	}
	_, err = cli.ContainerRemove(OnEngine(ctx, ref), c.ID, client.ContainerRemoveOptions{Force: true})
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	return err
}

// clientOn is a client of the engine at addr. engine is the copies' Engine:
// "" is the engine Desktop resolves, which must still be the one at addr,
// else ErrEngineChanged. A unix socket is compared after symlinks, and the
// client then sends each request through sock, the socket file of addr.
func clientOn(engine, addr string, sock *pinnedSocket) (*client.Client, error) {
	if engine != "" {
		return sock.client(addr)
	}
	cli, err := dockerClient()
	if err != nil {
		return nil, err
	}
	host := cli.DaemonHost()
	if !strings.HasPrefix(addr, "unix://") {
		if host != addr {
			cli.Close()
			// The engine Desktop resolves moved since the list dialled it.
			return nil, fmt.Errorf("%s: %w", addr, ErrEngineChanged)
		}
		return cli, nil
	}
	cli.Close()
	if CanonicalEngine(host) != addr {
		return nil, fmt.Errorf("%s: %w", addr, ErrEngineChanged)
	}
	return sock.client(addr)
}
