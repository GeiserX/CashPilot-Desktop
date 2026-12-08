package enginesession

import (
	"context"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/GeiserX/CashPilot-Desktop/internal/engineid"
)

// openSocket opens the socket file at path, which must be the path after
// symlinks, without following a link there. A link, or a file whose path is
// another one now, fails with ErrEngineChanged, and another kind of file
// with ErrNotSocket. Each
// dial then goes to that file through /proc/self/fd, so a link or another
// socket that takes the path's place later cannot take a request to
// another engine. The SocketID is fstat of the held fd.
func openSocket(path string) (*heldSocket, error) {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		f.Close()
		return nil, &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	proc := "/proc/self/fd/" + strconv.Itoa(fd)
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFSOCK:
	case unix.S_IFLNK:
		f.Close()
		return nil, fmt.Errorf("%s is a link now: %w", path, ErrEngineChanged)
	default:
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, ErrNotSocket)
	}
	if at, err := os.Readlink(proc); err != nil || at != path {
		f.Close()
		return nil, fmt.Errorf("%s is at %q now: %w", path, at, ErrEngineChanged)
	}
	return &heldSocket{
		id: engineid.SocketID{Dev: uint64(st.Dev), Ino: st.Ino},
		connect: func(ctx context.Context) (net.Conn, error) {
			d := net.Dialer{}
			return d.DialContext(ctx, "unix", proc)
		},
		close: f.Close,
	}, nil
}
