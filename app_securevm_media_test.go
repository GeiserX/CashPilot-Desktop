package main

import (
	"context"
	"errors"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// mediaEngine is an engine that takes the Windows media, as winvm's does.
type mediaEngine struct {
	securevm.Engine
	got []string
	err error
}

func (m *mediaEngine) SetMedia(_ context.Context, iso, edition, key string) error {
	m.got = []string{iso, edition, key}
	return m.err
}

// noMediaEngine installs a system of its own, as macvm does.
type noMediaEngine struct{ securevm.Engine }

func useSecureVMEngine(t *testing.T, e securevm.Engine) {
	t.Helper()
	secureVMOnce.Do(func() {})
	old, oldErr := secureVM, secureVMErr
	secureVM, secureVMErr = e, nil
	t.Cleanup(func() { secureVM, secureVMErr = old, oldErr })
}

func TestSecureVMSetMediaReachesAnEngineThatTakesIt(t *testing.T) {
	m := &mediaEngine{}
	useSecureVMEngine(t, m)
	a := &App{}
	if err := a.SecureVMSetMedia(`C:\Win11.iso`, "pro", "AAAAA-BBBBB-CCCCC-DDDDD-EEEEE"); err != nil {
		t.Fatal(err)
	}
	if len(m.got) != 3 || m.got[0] != `C:\Win11.iso` || m.got[1] != "pro" {
		t.Errorf("engine got %q", m.got)
	}
	m.err = errors.New("no Pro image on this ISO")
	if err := a.SecureVMSetMedia("x.iso", "pro", "k"); err == nil || err.Error() != m.err.Error() {
		t.Errorf("the engine's refusal came back as %v", err)
	}
}

func TestSecureVMSetMediaRefusesAnEngineThatTakesNoMedia(t *testing.T) {
	useSecureVMEngine(t, noMediaEngine{})
	if err := (&App{}).SecureVMSetMedia("x.iso", "home", "k"); err == nil {
		t.Error("an engine with no media step took the media")
	}
	useSecureVMEngine(t, nil)
	if err := (&App{}).SecureVMSetMedia("x.iso", "home", "k"); err == nil {
		t.Error("no engine took the media")
	}
}

func TestSecureVMPickISOAsksForAnISO(t *testing.T) {
	var asked wailsruntime.OpenDialogOptions
	a := &App{openDialog: func(o wailsruntime.OpenDialogOptions) (string, error) { asked = o; return `C:\Win11.iso`, nil }}
	got, err := a.SecureVMPickISO()
	if err != nil || got != `C:\Win11.iso` {
		t.Fatalf("got %q, %v", got, err)
	}
	if len(asked.Filters) != 1 || asked.Filters[0].Pattern != "*.iso" || asked.Title == "" {
		t.Errorf("dialog options = %+v", asked)
	}
}
