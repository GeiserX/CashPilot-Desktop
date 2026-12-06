package linuxvm

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// HostView is Desktop's own reading of this computer's network, in the shape
// status.json's path has, so the two can be compared exactly. A difference
// means the network changed after root's last write.
type HostView struct {
	MainDefault *Route
	Addrs       []string
}

// rtfGateway is RTF_GATEWAY in /proc/net/route's flags.
const rtfGateway = 0x2

// MainDefault reads the first default route of table main from
// /proc/net/route, as status_json reads the first line of `ip -4 route show
// default table main` (:1291-1296). /proc/net/route lists table main only.
// Its gateway is little-endian hex. A route with no gateway (dev wg0) has
// gateway "". A reject route has the device "*", which the script reads as no
// device. nil means there is no default route.
func MainDefault(procNetRoute []byte) (*Route, error) {
	sc := bufio.NewScanner(bytes.NewReader(procNetRoute))
	first := true
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if first {
			first = false
			if len(f) == 0 || f[0] != "Iface" {
				return nil, errors.New("/proc/net/route has no header")
			}
			continue
		}
		if len(f) < 8 {
			if len(f) == 0 {
				continue
			}
			return nil, fmt.Errorf("/proc/net/route line %q is short", sc.Text())
		}
		dst, err1 := strconv.ParseUint(f[1], 16, 32)
		gw, err2 := strconv.ParseUint(f[2], 16, 32)
		flags, err3 := strconv.ParseUint(f[3], 16, 32)
		mask, err4 := strconv.ParseUint(f[7], 16, 32)
		if err := errors.Join(err1, err2, err3, err4); err != nil {
			return nil, fmt.Errorf("/proc/net/route line %q: %w", sc.Text(), err)
		}
		if dst != 0 || mask != 0 {
			continue
		}
		r := &Route{Dev: f[0]}
		if r.Dev == "*" {
			r.Dev = ""
		}
		if flags&rtfGateway != 0 && gw != 0 {
			r.Gateway = netip.AddrFrom4([4]byte{byte(gw), byte(gw >> 8), byte(gw >> 16), byte(gw >> 24)}).String()
		}
		return r, nil
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if first {
		return nil, errors.New("/proc/net/route is empty")
	}
	return nil, nil
}

// HostAddrs is host_addrs (:264-267): every IPv4 address on every interface,
// down ones included, without 127.* and without the guest's whole
// <net_base>.* /24, sorted and without repeats.
func HostAddrs(addrs []netip.Addr, netBase string) []string {
	out := []string{}
	for _, a := range addrs {
		a = a.Unmap()
		if !a.Is4() {
			continue
		}
		s := a.String()
		if strings.HasPrefix(s, "127.") || (netBase != "" && strings.HasPrefix(s, netBase+".")) {
			continue
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// PathMatches is whether Desktop's own view equals the path root wrote: the
// same main default route (or none on both) and the same address set.
func PathMatches(p GuestPath, h HostView) bool {
	if (p.MainDefault == nil) != (h.MainDefault == nil) {
		return false
	}
	if p.MainDefault != nil && *p.MainDefault != *h.MainDefault {
		return false
	}
	a, b := slices.Clone(p.Addrs), slices.Clone(h.Addrs)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}

// ParseUptime reads the first field of /proc/uptime: seconds since boot,
// suspend included.
func ParseUptime(b []byte) (float64, error) {
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0, errors.New("/proc/uptime is empty")
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("/proc/uptime: %q is not a time", f[0])
	}
	return v, nil
}

// FlockHeld is whether /proc/locks has a FLOCK held on the file with this
// device and inode. Lines read "1: FLOCK  ADVISORY  WRITE 1234 00:19:5678 0
// EOF", with the device's major and minor in hex and the inode in decimal
// (fs/locks.c lock_get_status). A waiter's line has "->" after the number and
// holds nothing. A PID reused after a crash cannot make a lock read held: the
// kernel drops a lock with the last descriptor on it.
func FlockHeld(procLocks []byte, major, minor uint32, ino uint64) bool {
	want := fmt.Sprintf("%02x:%02x:%d", major, minor, ino)
	sc := bufio.NewScanner(bytes.NewReader(procLocks))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 6 || f[1] == "->" || f[1] != "FLOCK" {
			continue
		}
		if f[5] == want {
			return true
		}
	}
	return false
}
