package runtime

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/internal/dockerhost"
	"github.com/GeiserX/CashPilot-Desktop/internal/enginesession"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// The host-copy list of the Linux Secure VM (docs/design/secure-linux-vm.md,
// "Before the command is shown"). It reads every engine Desktop can open: the
// one it resolves for its own work, the default socket, each socket a common
// runtime leaves in the home folder and Podman's. Each list is unfiltered
// and asks for every state, and allow.IsHostCopy picks the copies.

// hostCopyListTimeout bounds the list on one engine.
const hostCopyListTimeout = 5 * time.Second

// ListHostCopies lists the host copies of the allowlisted earners on every
// engine Desktop can open, and names in Read each engine it read, empty or
// not. Each engine is read through one session (enginesession.Session):
// the engine's ID, the list and the inspects all ride one connection, so
// they are all about the one engine that connection reached. A socket is
// named by its path after symlinks, and each engine by the socket file
// there and the ID it gives on that connection. A socket this account may
// not open is skipped and named in Skipped: Desktop cannot read it, so it
// does not check it for copies. An ssh context is skipped the same way,
// because Desktop refuses to use it. A list that fails, or a socket nobody
// listens on, fails the whole call, naming the engine: a copy there cannot
// be ruled out.
func ListHostCopies(ctx context.Context) (allow.Scan, error) {
	l := &hostCopyLister{seen: map[string]bool{}}
	defer l.close()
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
	// seen are the socket files already read, by the file a Target held:
	// its device and inode, or its path after symlinks where there are none.
	seen map[string]bool
	// podman is set while the list reads a socket through one of Podman's
	// paths, so its copies carry HostCopy.Podman.
	podman bool
	// held are the Targets the list opened. They stay open until the list
	// ends: on Linux a held socket file keeps its inode, so no socket bound
	// later in the list can get the inode seen names and be passed over.
	held []enginesession.Target
}

// hold keeps t open until the list ends (close).
func (l *hostCopyLister) hold(t enginesession.Target) { l.held = append(l.held, t) }

// close lets go of every Target the list opened.
func (l *hostCopyLister) close() {
	for _, t := range l.held {
		t.Close()
	}
	l.held = nil
}

// resolved reads the engine Desktop resolves for its own work, resolved
// once (enginesession.ResolveTarget), so DOCKER_HOST, its TLS and a TLS
// context behave as they do there.
func (l *hostCopyLister) resolved(ctx context.Context) error {
	t, err := enginesession.ResolveTarget()
	l.hold(t)
	if afterResolve != nil {
		afterResolve()
	}
	if t.Context != "" && strings.HasPrefix(t.Host, "ssh://") {
		l.scan.Skipped = append(l.scan.Skipped, t.Host)
		return nil
	}
	if path, ok := strings.CutPrefix(t.Given, "unix://"); ok {
		// DOCKER_HOST or a context names the engine Desktop works with. Its
		// socket goes away when the engine stops, and its copies come back
		// when it starts. A missing socket there is an engine that cannot
		// be read, not an empty one. The client's default socket and the
		// sockets found in the home folder are only guesses: a missing one
		// is no engine. A socket file that nobody listens on fails the list
		// wherever it is (socketAt). The socket file ResolveTarget holds is
		// the one read.
		l.podman = onPodmanPath(path)
		defer func() { l.podman = false }()
		return l.socketAt(ctx, path, "", t.Named, t, err)
	}
	if err != nil {
		return err
	}
	s, err := openSession(ctx, t)
	if err != nil {
		return err
	}
	defer s.Close()
	// The command that removes a copy here names this engine the way Desktop
	// reached it: by the context that named it, in the config folder Desktop
	// read it from, or by DOCKER_HOST's address with DOCKER_CERT_PATH's TLS,
	// as the one resolution read them. A terminal's own DOCKER_HOST,
	// DOCKER_CONFIG or context then cannot send it to another engine.
	how := allow.HostCopy{Context: t.Context, Config: t.Config, CertPath: t.CertPath, TLSVerify: t.TLSVerify}
	return l.list(ctx, "", s, how)
}

// afterResolve, when set (tests only), runs in resolved right after
// ResolveTarget.
var afterResolve func()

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
	t, err := enginesession.SocketTarget(path)
	l.hold(t)
	return l.socketAt(ctx, path, engine, false, t, err)
}

// socketAt is socket for the socket file t holds, which SocketTarget (or
// ResolveTarget) opened at path, with err how that went. With named, a path
// with nothing there fails the list. A socket file that nobody listens on
// fails it, named or not: its engine stopped, and it starts its copies again
// when it starts. Only the file t holds is read and named: the session's one
// connection goes to it, the copies carry its real path, device and inode,
// and the list passes over a socket it read before by that file alone, never
// by another look at the path. A path with nothing there when t was opened
// is not marked read, so a later path that opens a socket there reads it.
func (l *hostCopyLister) socketAt(ctx context.Context, path, engine string, named bool, t enginesession.Target, err error) error {
	missing := errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
	switch {
	case err == nil:
	case named && missing:
		return fmt.Errorf("%s: the engine is not running: %w", path, err)
	case missing:
		// A file where a folder of the path should be holds no socket either.
		return nil
	case errors.Is(err, fs.ErrPermission):
		l.scan.Skipped = append(l.scan.Skipped, path)
		return nil
	case named && errors.Is(err, enginesession.ErrNotSocket):
		return fmt.Errorf("%s: not a socket", path)
	case errors.Is(err, enginesession.ErrNotSocket):
		return nil
	default:
		return fmt.Errorf("%s: %w", path, err)
	}
	held := t.Host
	if id := t.Socket(); id != (allow.SocketID{}) {
		held = fmt.Sprintf("socket %d:%d", id.Dev, id.Ino)
	}
	if l.seen[held] {
		return nil
	}
	l.seen[held] = true
	s, err := openSession(ctx, t)
	switch dialState(err) {
	case endpointPresent:
		defer s.Close()
		if afterEngineOpen != nil {
			afterEngineOpen()
		}
		if engine != "" {
			engine = s.Ref().Addr
		}
		return l.list(ctx, engine, s, allow.HostCopy{})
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

// afterEngineOpen, when set (tests only), runs in socketAt after a session
// opened on the socket and before the list.
var afterEngineOpen func()

// list adds the host copies on the engine of session s. engine is what they
// carry as their Engine, and how says how Desktop reached the resolved
// engine over tcp. Every request goes on the session's one connection, the
// one its ID was read on, so the copies carry the engine that connection
// reached (Session.Ref).
func (l *hostCopyLister) list(ctx context.Context, engine string, s *enginesession.Session, how allow.HostCopy) error {
	ref := s.Ref()
	addr, cli := ref.Addr, s.Client()
	if strings.HasPrefix(addr, "unix://") {
		how = allow.HostCopy{}
	}
	how.Socket, how.Daemon = ref.Socket, ref.Daemon
	// The session read /info when it opened, so the list and its inspects
	// have all of their bound.
	lctx, cancel := context.WithTimeout(ctx, hostCopyListTimeout)
	defer cancel()
	res, err := cli.ContainerList(lctx, client.ContainerListOptions{All: true})
	if err != nil {
		return fmt.Errorf("%s: %w", addr, err)
	}
	l.scan.Read = append(l.scan.Read, ref)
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
		ours, owner := IsDesktopContainer(c.Labels), ""
		if ours {
			owner = c.Labels[LabelService]
		}
		l.scan.Copies = append(l.scan.Copies, allow.HostCopy{
			Owner:  owner,
			Engine: engine, Addr: addr, ID: c.ID, Name: name, Slug: slug, State: string(c.State),
			Ours: ours, Context: how.Context, Config: how.Config, CertPath: how.CertPath, TLSVerify: how.TLSVerify,
			Podman: l.podman && strings.HasPrefix(addr, "unix://"), Socket: how.Socket, Daemon: how.Daemon,
		})
	}
	return nil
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

// beforeHostCopyRemove, when set (tests only), runs in RemoveHostCopy
// after its session opened and before it sends the remove.
var beforeHostCopyRemove func()

// RemoveHostCopy removes the copy c on its engine (Engine "" is the engine
// Desktop resolves), forced and without its volumes, by its ID. It opens one
// session pinned to the engine the list read c on (c's ref): the resolved
// engine must still be at c's address, and a unix engine is reached through
// the socket file at its path now, opened once. The session fails with
// ErrEngineChanged, with nothing but _ping and /info sent, when the engine
// there gives another ID than the list read, when a unix socket with no ID
// is another socket file than the list read, and when c's ref names nothing
// to check the engine by, as a tcp engine that gave the list no ID. The
// remove then goes on the connection the engine was checked on: an engine
// that restarts or closes it fails the remove with enginesession.ErrLost,
// never a redial. A container that is already gone counts as removed, only
// on the engine that listed it. A fresh list then reads the engine again. A
// remove is never gated.
func RemoveHostCopy(ctx context.Context, c allow.HostCopy) error {
	ref := c.Ref()
	if c.Engine != "" {
		ref.Addr = c.Engine
	}
	var t enginesession.Target
	var err error
	switch path, unix := strings.CutPrefix(ref.Addr, "unix://"); {
	case c.Engine == "":
		t, err = enginesession.ResolveTarget()
		if err == nil && enginesession.Canonical(t.Host) != ref.Addr {
			// The engine Desktop resolves moved since the list read it.
			err = fmt.Errorf("%s, not %s: %w", t.Host, ref.Addr, ErrEngineChanged)
		}
	case unix:
		t, err = enginesession.SocketTarget(path)
	default:
		err = fmt.Errorf("%s: no engine of the list's own: %w", ref.Addr, ErrEngineChanged)
	}
	defer t.Close()
	if err != nil {
		return err
	}
	s, err := openPinned(ctx, t, ref)
	if err != nil {
		return err
	}
	defer s.Close()
	if beforeHostCopyRemove != nil {
		beforeHostCopyRemove()
	}
	_, err = s.Client().ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true})
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	return err
}
