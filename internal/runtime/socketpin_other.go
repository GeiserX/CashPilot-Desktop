//go:build !linux && !windows

package runtime

import (
	"context"
	"fmt"
	"io/fs"
	"net"
	"os"
	"syscall"

	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// openSocket checks the socket file at path, without following a link
// there, and names it by its device and inode. A link or another kind of
// file fails with ErrEngineChanged. Each dial goes to the path: only Linux
// can dial an open file, and Desktop sweeps only there.
func openSocket(path string) (*pinnedSocket, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSocket == 0 {
		return nil, fmt.Errorf("%s is no socket: %w", path, ErrEngineChanged)
	}
	var id allow.SocketID
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		id = allow.SocketID{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}
	}
	return &pinnedSocket{
		id: id,
		dial: func(ctx context.Context) (net.Conn, error) {
			d := net.Dialer{}
			return d.DialContext(ctx, "unix", path)
		},
		close: func() error { return nil },
	}, nil
}
