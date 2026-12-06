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

// hostCopyDialTimeout bounds the dial that tells an engine from a socket
// nobody listens on.
const hostCopyDialTimeout = 2 * time.Second

// ListHostCopies lists the host copies of the allowlisted earners on every
// engine Desktop can open. A socket this account may not open is skipped and
// named in Skipped: Desktop could never have started an earner there. An
// ssh context is skipped the same way, because Desktop refuses to use it. A
// list that fails, or a socket nobody listens on, fails the whole call,
// naming the engine: a copy there cannot be ruled out.
func ListHostCopies(ctx context.Context) (allow.Scan, error) {
	l := &hostCopyLister{seen: map[string]bool{}}
	if err := l.resolved(ctx); err != nil {
		return allow.Scan{}, err
	}
	home, _ := os.UserHomeDir()
	paths := append([]string{dockerhost.DefaultSocket}, dockerhost.FallbackCandidates(home)...)
	for _, path := range append(paths, dockerhost.PodmanCandidates()...) {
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
}

// resolved reads the engine Desktop resolves for its own work, through the
// same client, so DOCKER_HOST and a TLS context behave as they do there.
func (l *hostCopyLister) resolved(ctx context.Context) error {
	if ep := dockerhost.Resolve(); ep.SSH != "" {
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
		return l.socket(ctx, path, "")
	}
	return l.list(ctx, "", host)
}

// socket reads the engine on a unix socket. engine is the address the
// copies carry, "" for the resolved engine. A path with nothing there is
// skipped without a word.
func (l *hostCopyLister) socket(ctx context.Context, path, engine string) error {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		// A file where a folder of the path should be holds no socket either.
		return nil
	case errors.Is(err, fs.ErrPermission):
		l.scan.Skipped = append(l.scan.Skipped, path)
		return nil
	case err != nil:
		return fmt.Errorf("%s: %w", path, err)
	case info.Mode()&fs.ModeSocket == 0:
		return nil
	}
	key := path
	if real, err := filepath.EvalSymlinks(path); err == nil {
		key = real
	}
	if l.seen[key] {
		return nil
	}
	l.seen[key] = true
	d := net.Dialer{Timeout: hostCopyDialTimeout}
	conn, err := d.DialContext(ctx, "unix", path)
	if err == nil {
		conn.Close()
	}
	switch dialState(err) {
	case endpointPresent:
		return l.list(ctx, engine, "unix://"+path)
	case endpointAbsent:
		return nil
	case endpointDenied:
		l.scan.Skipped = append(l.scan.Skipped, path)
		return nil
	}
	return fmt.Errorf("%s: %w", path, err)
}

// list adds the host copies on the engine at addr. engine is what they
// carry as their Engine.
func (l *hostCopyLister) list(ctx context.Context, engine, addr string) error {
	var cli *client.Client
	var err error
	if engine == "" {
		cli, err = dockerClient()
	} else {
		cli, err = dockerClient(addr)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", addr, err)
	}
	defer cli.Close()
	lctx, cancel := context.WithTimeout(ctx, hostCopyListTimeout)
	defer cancel()
	res, err := cli.ContainerList(lctx, client.ContainerListOptions{All: true})
	if err != nil {
		return fmt.Errorf("%s: %w", addr, err)
	}
	for _, c := range res.Items {
		name := c.ID
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		slug, ok := allow.IsHostCopy(c.Labels, name, c.Image)
		if !ok {
			continue
		}
		l.scan.Copies = append(l.scan.Copies, allow.HostCopy{
			Engine: engine, ID: c.ID, Name: name, Slug: slug, State: string(c.State),
			Ours: IsDesktopContainer(c.Labels),
		})
	}
	return nil
}

// RemoveHostCopy removes the container id on engine ("" is the engine
// Desktop resolves), forced and without its volumes. A container that is
// already gone counts as removed. A remove is never gated.
func RemoveHostCopy(ctx context.Context, engine, id string) error {
	var cli *client.Client
	var err error
	if engine == "" {
		cli, err = dockerClient()
	} else {
		cli, err = dockerClient(engine)
	}
	if err != nil {
		return err
	}
	defer cli.Close()
	_, err = cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true})
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	return err
}
