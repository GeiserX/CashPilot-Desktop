//go:build linux

package linuxvm

import (
	"net"
	"net/netip"
	"syscall"

	"golang.org/x/sys/unix"
)

// bindDialer binds each socket to device before it binds or connects
// (SO_BINDTODEVICE, which an unprivileged process may set since Linux 5.7),
// and its source to local. When the device is gone, setsockopt fails with
// ENODEV and the dial ends before any byte is sent.
func bindDialer(local netip.Addr, device string) *net.Dialer {
	return &net.Dialer{
		Timeout:   ReadTimeout,
		LocalAddr: &net.TCPAddr{IP: local.AsSlice()},
		Control: func(_, _ string, c syscall.RawConn) error {
			var serr error
			if err := c.Control(func(fd uintptr) {
				serr = unix.SetsockoptString(int(fd), unix.SOL_SOCKET, unix.SO_BINDTODEVICE, device)
			}); err != nil {
				return err
			}
			return serr
		},
	}
}
