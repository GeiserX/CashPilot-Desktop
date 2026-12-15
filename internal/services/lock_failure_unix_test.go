//go:build !windows

package services

import (
	"context"
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/filelock"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// breakFlock makes every flock fail with EIO: a lock that cannot be taken,
// which is not another holder.
func breakFlock(t *testing.T) {
	t.Helper()
	t.Cleanup(filelock.SetFlockForTest(func(int, int) error { return syscall.EIO }))
}

// A delete whose lock fails reports that failure, not "being deployed right
// now", and changes nothing.
func TestDeleteCustomReportsALockFailure(t *testing.T) {
	m, _, _ := newCustomManager(t)
	view, err := m.SaveCustom("", validCustom())
	if err != nil {
		t.Fatalf("SaveCustom: %v", err)
	}
	breakFlock(t)
	err = m.DeleteCustom(context.Background(), view.Slug)
	if !errors.Is(err, ErrSlugLock) {
		t.Fatalf("DeleteCustom = %v, want ErrSlugLock", err)
	}
	if strings.Contains(err.Error(), i18n.T("go.services.custom.deploying")) {
		t.Fatalf("a lock failure reads as a deploy in flight: %v", err)
	}
	if _, ok, err := m.customDefinition(view.Slug); err != nil || !ok {
		t.Fatalf("the definition was deleted: ok=%v err=%v", ok, err)
	}
}

// A reset whose wait for a copy's lock fails does not report success: the
// copy did not start, it keeps its mark, and the reset itself stays.
func TestResetProxyReportsALockFailure(t *testing.T) {
	m, p, st := newProxyManager(t)
	ctx := context.Background()
	deployExample(t, st)
	view, _ := m.SaveProxy(ctx, 0, map[string]string{"name": "Gate", "kind": "socks5", "host": "203.0.113.50", "port": "7000", "cap_gb": "1"})
	if _, err := m.DeployProxied(ctx, "example", view.ID); err != nil {
		t.Fatal(err)
	}
	k := key("example", view.ID)
	p.rx[k] = 950_000_000
	if _, err := m.ProxyTick(ctx); err != nil {
		t.Fatal(err)
	}
	if p.running[k] {
		t.Fatal("setup: the cap did not stop the copy")
	}
	p.starts = nil
	breakFlock(t)
	started, err := m.ResetProxy(ctx, view.ID)
	if !errors.Is(err, ErrSlugLock) {
		t.Fatalf("ResetProxy = %v, %v; want ErrSlugLock", started, err)
	}
	if len(started) != 0 || len(p.starts) != 0 || p.running[k] {
		t.Fatalf("the copy started without its lock: started=%v starts=%v", started, p.starts)
	}
	copies, err := st.ListProxiedCopies(view.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(copies, func(c store.ProxiedCopy) bool { return c.Slug == "example" && c.StoppedByCap }) {
		t.Fatalf("the copy lost its cap mark: %+v", copies)
	}
}
