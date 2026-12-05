package main

import (
	"context"
	"errors"
	"sync"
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
	wasLazy := false
	secureVMOnce.Do(func() { wasLazy = true })
	old, oldErr := secureVM, secureVMErr
	secureVM, secureVMErr = e, nil
	t.Cleanup(func() {
		secureVM, secureVMErr = old, oldErr
		if wasLazy {
			secureVMOnce = sync.Once{}
		}
	})
}

func TestUseSecureVMEngineRestoresCacheState(t *testing.T) {
	// Keep the surrounding suite's cache isolated while setting up both states.
	useSecureVMEngine(t, nil)
	t.Cleanup(func() { secureVMOnce.Do(func() {}) })

	a := &App{}
	for _, tc := range []struct {
		name        string
		initialized bool
		cached      securevm.Engine
	}{
		{name: "lazy"},
		{name: "cached engine", initialized: true, cached: &mediaEngine{}},
		{name: "cached unavailable", initialized: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secureVMOnce = sync.Once{}
			secureVM, secureVMErr = nil, nil
			if tc.initialized {
				secureVMOnce.Do(func() { secureVM = tc.cached })
			}
			t.Run("temporary engine", func(t *testing.T) {
				stub := &mediaEngine{}
				useSecureVMEngine(t, stub)
				if got, err := a.secureVMEngine(); got != stub || err != nil {
					t.Fatalf("temporary engine = %v, %v; want the stub", got, err)
				}
			})

			// Probe the same Once used by secureVMEngine, without constructing a
			// platform engine. Only a cache that was lazy should run the probe.
			initialized := false
			built := &mediaEngine{}
			secureVMOnce.Do(func() {
				initialized = true
				secureVM = built
			})
			if initialized == tc.initialized {
				t.Fatalf("initializer ran = %t; want %t after helper cleanup", initialized, !tc.initialized)
			}
			want := tc.cached
			if !tc.initialized {
				want = built
			}
			if got, err := a.secureVMEngine(); got != want || (err != nil) != (want == nil) {
				t.Fatalf("restored engine = %v, %v; want %v", got, err, want)
			}
		})
	}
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
