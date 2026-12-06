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

// MainDefaultArgv is the command status_json reads the main default route
// with (:1291-1296). Desktop runs the same command as the user, so both read
// the same routes in the same order.
var MainDefaultArgv = []string{"ip", "-4", "route", "show", "default", "table", "main"}

// MainDefault reads the output of MainDefaultArgv exactly as status_json's
// awk and read do. Only the first line counts. Its dev and gateway are the
// words after "dev" and "via", from the second word to the one before the
// last. So a multipath route ("default proto static metric 100", with its
// nexthops on the lines after) or a reject route has dev "" and gateway "".
// The shell's read then drops a leading blank: a line with a via but no dev
// gives the gateway as the device. nil means there is no default route.
func MainDefault(ipRouteShow []byte) *Route {
	if len(ipRouteShow) == 0 {
		return nil
	}
	line, _, _ := strings.Cut(string(ipRouteShow), "\n")
	f := strings.Fields(line)
	var dev, via string
	for i := 1; i < len(f)-1; i++ {
		switch f[i] {
		case "dev":
			dev = f[i+1]
		case "via":
			via = f[i+1]
		}
	}
	// awk prints "dev via"; read -r a v splits it again on blanks.
	w := strings.Fields(dev + " " + via)
	r := &Route{}
	if len(w) > 0 {
		r.Dev = w[0]
	}
	if len(w) > 1 {
		r.Gateway = w[1]
	}
	return r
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
