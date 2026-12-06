//go:build !linux

package linuxvm

import "errors"

// errNotLinux is every /proc reader off Linux. The engine is wired only on
// Linux; these keep the package building, and its pure logic testing, on the
// macOS and Windows CI runners.
var errNotLinux = errors.New("the Linux Secure VM reads /proc, which only Linux has")

func procUptime() (float64, error)          { return 0, errNotLinux }
func procBootID() (string, error)           { return "", errNotLinux }
func procLockHeld(string) (bool, error)     { return false, errNotLinux }
func procHostView(string) (HostView, error) { return HostView{}, errNotLinux }
func isCharDevice(string) bool              { return false }
