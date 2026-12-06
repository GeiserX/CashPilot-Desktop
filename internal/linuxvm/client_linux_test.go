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
)

// Without cpvm-host the device-bound dial fails before any byte is sent: the
// listener never sees a connection. The control is the same dialer bound to
// lo, which connects.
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
	lo := netip.MustParseAddr("127.0.0.1")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err = bindDialer(lo, VethHost).DialContext(ctx, "tcp4", ln.Addr().String())
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "dial" {
		t.Fatalf("a dial without %s gives %v, want a dial error", VethHost, err)
	}
	time.Sleep(200 * time.Millisecond)
	if n := accepted.Load(); n != 0 {
		t.Fatalf("the listener saw %d connections from a dial without the veth", n)
	}

	loName := "lo"
	c, err := bindDialer(lo, loName).DialContext(ctx, "tcp4", ln.Addr().String())
	if err != nil {
		t.Fatalf("the control, bound to %s, does not connect: %v", loName, err)
	}
	c.Close()
	deadline := time.Now().Add(2 * time.Second)
	for accepted.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if accepted.Load() != 1 {
		t.Fatal("the control's connection never reached the listener")
	}

	// The whole client: with no veth, Status fails in the dial, and the
	// worker is never asked.
	tg := targetFixture(t)
	cl := NewClient(tg, "/nonexistent", 0, NewTransport(tg, DeviceDial(tg)))
	if _, err := cl.HTTP.Get(tg.URL + "/api/status"); !errors.As(err, &op) || op.Op != "dial" {
		t.Fatalf("the product transport without the veth gives %v", err)
	}
}
