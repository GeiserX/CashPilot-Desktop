package enginesession

import (
	"context"
	"fmt"
	"io/fs"
	"net"
	"os"
)

// openSocket checks the socket file at path, without following a link
// there. A link or another kind of file fails with ErrEngineChanged. Windows
// names no inode, and each dial goes to the path.
func openSocket(path string) (*heldSocket, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSocket == 0 {
		return nil, fmt.Errorf("%s is no socket: %w", path, ErrEngineChanged)
	}
	return &heldSocket{
		connect: func(ctx context.Context) (net.Conn, error) {
			d := net.Dialer{}
			return d.DialContext(ctx, "unix", path)
		},
		close: func() error { return nil },
	}, nil
}
