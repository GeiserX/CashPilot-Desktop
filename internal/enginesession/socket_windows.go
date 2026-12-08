package enginesession

import (
	"context"
	"fmt"
	"io/fs"
	"net"
	"os"
)

// openSocket checks the socket file at path, without following a link
// there. A link fails with ErrEngineChanged, and another kind of file with
// ErrNotSocket. Windows names no inode, and each dial goes to the path.
func openSocket(path string) (*heldSocket, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return nil, fmt.Errorf("%s is a link now: %w", path, ErrEngineChanged)
	case info.Mode()&fs.ModeSocket == 0:
		return nil, fmt.Errorf("%s: %w", path, ErrNotSocket)
	}
	return &heldSocket{
		connect: func(ctx context.Context) (net.Conn, error) {
			d := net.Dialer{}
			return d.DialContext(ctx, "unix", path)
		},
		close: func() error { return nil },
	}, nil
}
