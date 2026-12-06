//go:build !linux

package linuxvm

import (
	"errors"
	"net"
	"net/netip"
	"syscall"
)

// bindDialer off Linux refuses every dial: only Linux can bind a socket to
// cpvm-host, and an unbound dial is exactly what the client must never make.
func bindDialer(netip.Addr, string) *net.Dialer {
	return &net.Dialer{Control: func(string, string, syscall.RawConn) error {
		return errors.New("the Secure VM's client binds to cpvm-host, which only Linux has")
	}}
}
