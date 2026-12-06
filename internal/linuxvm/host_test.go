package linuxvm

import (
	"net/netip"
	"slices"
	"testing"
)

const routeHeader = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"

func TestMainDefaultReadsProcNetRouteAsIPRouteDoes(t *testing.T) {
	cases := []struct {
		name, table string
		want        *Route
	}{
		// 192.0.2.1 is C0.00.02.01, little-endian 010200C0.
		{"via a gateway", routeHeader +
			"eth0\t000200C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n" +
			"eth0\t00000000\t010200C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n", routep("eth0", "192.0.2.1")},
		{"first of two defaults", routeHeader +
			"wlan0\t00000000\t016433C6\t0003\t0\t0\t600\t00000000\t0\t0\t0\n" +
			"eth0\t00000000\t010200C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n", routep("wlan0", "198.51.100.1")},
		{"point to point", routeHeader + "wg0\t00000000\t00000000\t0001\t0\t0\t0\t00000000\t0\t0\t0\n", routep("wg0", "")},
		{"reject route", routeHeader + "*\t00000000\t00000000\t0201\t0\t0\t0\t00000000\t0\t0\t0\n", routep("", "")},
		{"no default", routeHeader + "eth0\t000200C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n", nil},
	}
	for _, c := range cases {
		got, err := MainDefault([]byte(c.table))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
	for _, bad := range []string{"", "eth0\t00000000\n", routeHeader + "eth0\tzz\t00000000\t0003\t0\t0\t0\t00000000\n"} {
		if _, err := MainDefault([]byte(bad)); err == nil {
			t.Errorf("%q read without error", bad)
		}
	}
}

func TestHostAddrsDropLoopbackAndTheGuestsWholeSlash24(t *testing.T) {
	in := []netip.Addr{
		netip.MustParseAddr("198.51.100.7"), netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("10.213.0.5"),
		netip.MustParseAddr("10.213.0.200"), netip.MustParseAddr("10.214.0.5"), netip.MustParseAddr("192.0.2.10"),
		netip.MustParseAddr("192.0.2.10"), netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("::ffff:203.0.113.4"),
	}
	want := []string{"10.214.0.5", "192.0.2.10", "198.51.100.7", "203.0.113.4"}
	if got := HostAddrs(in, "10.213.0"); !slices.Equal(got, want) {
		t.Fatalf("HostAddrs = %q, want %q", got, want)
	}
}

func TestPathMatchesOnlyAnExactView(t *testing.T) {
	p := GuestPath{MainDefault: routep("eth0", "192.0.2.1"), Addrs: []string{"192.0.2.10", "198.51.100.7"}}
	h := HostView{MainDefault: routep("eth0", "192.0.2.1"), Addrs: []string{"198.51.100.7", "192.0.2.10"}}
	if !PathMatches(p, h) {
		t.Fatal("the same view in another order does not match")
	}
	for name, v := range map[string]HostView{
		"other gateway": {MainDefault: routep("eth0", "192.0.2.254"), Addrs: h.Addrs},
		"other device":  {MainDefault: routep("wlan0", "192.0.2.1"), Addrs: h.Addrs},
		"no default":    {Addrs: h.Addrs},
		"one more addr": {MainDefault: h.MainDefault, Addrs: append([]string{"203.0.113.9"}, h.Addrs...)},
		"one less addr": {MainDefault: h.MainDefault, Addrs: h.Addrs[:1]},
	} {
		if PathMatches(p, v) {
			t.Errorf("%s matches", name)
		}
	}
}

func TestFlockHeldReadsProcLocks(t *testing.T) {
	locks := []byte("1: POSIX  ADVISORY  WRITE 812 00:19:4242 0 EOF\n" +
		"2: FLOCK  ADVISORY  WRITE 900 00:1a:777 0 EOF\n" +
		"2: -> FLOCK  ADVISORY  WRITE 901 00:1b:4242 0 EOF\n" +
		"3: FLOCK  ADVISORY  WRITE 902 103:02:5555 0 EOF\n")
	if !FlockHeld(locks, 0, 0x1a, 777) {
		t.Fatal("a held FLOCK reads free")
	}
	if !FlockHeld(locks, 0x103, 2, 5555) {
		t.Fatal("a FLOCK on a device with a three-digit major reads free")
	}
	for _, c := range []struct {
		maj, min uint32
		ino      uint64
		why      string
	}{
		{0, 0x19, 4242, "a POSIX lock is not the install lock"},
		{0, 0x1b, 4242, "a waiter holds nothing"},
		{0, 0x1a, 778, "another inode"},
		{0, 0x1c, 777, "another device"},
	} {
		if FlockHeld(locks, c.maj, c.min, c.ino) {
			t.Errorf("%s, but reads held", c.why)
		}
	}
}

func TestParseUptime(t *testing.T) {
	if v, err := ParseUptime([]byte("5000.25 19000.50\n")); err != nil || v != 5000.25 {
		t.Fatalf("ParseUptime = %v, %v", v, err)
	}
	for _, bad := range []string{"", "x 1", "-1 2"} {
		if _, err := ParseUptime([]byte(bad)); err == nil {
			t.Errorf("%q read", bad)
		}
	}
}
