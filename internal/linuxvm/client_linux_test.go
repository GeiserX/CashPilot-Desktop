//go:build linux

package linuxvm

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Without cpvm-host the device-bound dial fails in setsockopt(SO_BINDTODEVICE)
// with ENODEV, before any connect: the listener never sees a connection. The
// controls are the same dialer bound to lo, and the same dialer with no
// device binding, which both connect. So only the binding stops the dial.
func TestClientNeedsVeth(t *testing.T) {
	if _, err := net.InterfaceByName(VethHost); err == nil {
		t.Skip("this computer has a " + VethHost + " link")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var accepted atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			c.Close()
		}
	}()
	waitAccepted := func(n int32) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for accepted.Load() < n && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if got := accepted.Load(); got != n {
			t.Fatalf("the listener saw %d connections, want %d", got, n)
		}
	}
	lo := netip.MustParseAddr("127.0.0.1")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// The product dialer, with a target whose source is lo's address, so
	// that only the device binding can stop it.
	local := Target{VH: lo, VN: lo}
	began := time.Now()
	_, err = DeviceDial(local)(ctx, "tcp4", ln.Addr().String())
	if !errors.Is(err, unix.ENODEV) {
		t.Fatalf("the product dialer without %s gives %v, want ENODEV from SO_BINDTODEVICE", VethHost, err)
	}
	if took := time.Since(began); took > time.Second {
		t.Fatalf("the failed dial took %v; it must fail before any connect", took)
	}
	time.Sleep(200 * time.Millisecond)
	if n := accepted.Load(); n != 0 {
		t.Fatalf("the listener saw %d connections from a dial without the veth", n)
	}

	// Control 1: the same dialer without the binding connects.
	plain := bindDialer(lo, VethHost)
	plain.Control = nil
	c, err := plain.DialContext(ctx, "tcp4", ln.Addr().String())
	if err != nil {
		t.Fatalf("the dialer without the device binding does not connect: %v", err)
	}
	c.Close()
	waitAccepted(1)

	// Control 2: the same dialer bound to lo connects.
	c, err = bindDialer(lo, "lo").DialContext(ctx, "tcp4", ln.Addr().String())
	if err != nil {
		t.Fatalf("the control, bound to lo, does not connect: %v", err)
	}
	c.Close()
	waitAccepted(2)

	// The whole product client, as the engine builds it: with no veth,
	// Status fails in setsockopt, and the worker is never asked.
	tg := targetFixture(t)
	cl := NewDeviceClient(tg, "/nonexistent", 0)
	began = time.Now()
	if _, err := cl.HTTP.Get(tg.URL + "/api/status"); !errors.Is(err, unix.ENODEV) {
		t.Fatalf("the product client without the veth gives %v, want ENODEV from SO_BINDTODEVICE", err)
	}
	if took := time.Since(began); took > time.Second {
		t.Fatalf("the product client's failed call took %v", took)
	}
}
