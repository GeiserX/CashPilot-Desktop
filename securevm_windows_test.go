//go:build windows

package main

import (
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/winvm"
)

// The Security page on Windows reaches the Hyper-V engine. Before the engine
// was wired, newSecureVMEngine returned nil and the page said "not available".
func TestWindowsSecurityPageReachesTheHyperVEngine(t *testing.T) {
	a := &App{}
	e, err := newSecureVMEngine(a)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := e.(*winvm.Engine); !ok {
		t.Fatalf("newSecureVMEngine = %T, want *winvm.Engine", e)
	}
	st := a.SecureVMStatus()
	if st.Platform != "windows" {
		t.Errorf("platform = %q, want windows", st.Platform)
	}
	if st.Unavailable == "" && !st.Available {
		t.Error("an unavailable status must say why")
	}
	if err := a.SecureVMSetMedia(`C:\nowhere\win11.iso`, "pro", "not a key"); err == nil {
		t.Error("SecureVMSetMedia took a malformed key")
	}
}
