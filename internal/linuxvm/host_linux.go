//go:build linux

package linuxvm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// The /proc readers. They read the real /proc, never Deps.Root: the kernel's
// view of this boot is not a file root writes.

func procUptime() (float64, error) {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, err
	}
	return ParseUptime(b)
}

func procBootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(b))
	if id == "" {
		return "", errors.New("boot_id is empty")
	}
	return id, nil
}

// procLockHeld stats the lock file for its device and inode (Desktop cannot
// open it: root 0600) and looks for a FLOCK on them in /proc/locks. A missing
// file is a free lock.
func procLockHeld(path string) (bool, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	locks, err := os.ReadFile("/proc/locks")
	if err != nil {
		return false, err
	}
	dev := uint64(st.Dev)
	return FlockHeld(locks, unix.Major(dev), unix.Minor(dev), uint64(st.Ino)), nil
}

// procHostView is Desktop's own main default route and IPv4 address set.
// The route comes from the same ip command status_json runs, read the same
// way, so a multipath or nexthop-object route reads alike on both sides.
// net.Interfaces reads every link through netlink, down ones too, as `ip -4
// -o addr show` does.
func procHostView(netBase string) (HostView, error) {
	out, err := runIP(MainDefaultArgv[1:])
	if err != nil {
		return HostView{}, err
	}
	def := MainDefault(out)
	ifs, err := net.Interfaces()
	if err != nil {
		return HostView{}, err
	}
	var addrs []netip.Addr
	for _, ifc := range ifs {
		as, err := ifc.Addrs()
		if err != nil {
			return HostView{}, err
		}
		for _, a := range as {
			if n, ok := a.(*net.IPNet); ok {
				if ip, ok := netip.AddrFromSlice(n.IP); ok {
					addrs = append(addrs, ip)
				}
			}
		}
	}
	return HostView{MainDefault: def, Addrs: HostAddrs(addrs, netBase)}, nil
}

// ipPaths are where iproute2 puts ip when PATH lacks it: a desktop
// session's PATH often has no /usr/sbin.
var ipPaths = []string{"/usr/sbin/ip", "/sbin/ip", "/usr/bin/ip", "/bin/ip"}

// runIP runs ip with args, in the C locale, for at most ReadTimeout.
func runIP(args []string) ([]byte, error) {
	bin, err := exec.LookPath("ip")
	if err != nil {
		for _, p := range ipPaths {
			if fi, serr := os.Stat(p); serr == nil && fi.Mode().IsRegular() {
				bin, err = p, nil
				break
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("ip (iproute2) is not installed: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), ReadTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if line := lastLine(stderr.Bytes()); line != "" {
			return nil, fmt.Errorf("%s: %w (%s)", strings.Join(append([]string{"ip"}, args...), " "), err, line)
		}
		return nil, fmt.Errorf("%s: %w", strings.Join(append([]string{"ip"}, args...), " "), err)
	}
	return out, nil
}

// isCharDevice is whether path is a character device, as preflight's
// [ -c /dev/kvm ] (:2863).
func isCharDevice(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
