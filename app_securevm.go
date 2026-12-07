package main

import (
	"context"
	"errors"
	"sync"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// The Secure VM bindings. The Security page renders securevm.Status and calls
// these; the engine is per platform (securevm_darwin.go, securevm_windows.go,
// securevm_linux.go, securevm_other.go).

var (
	secureVMOnce sync.Once
	secureVM     securevm.Engine
	secureVMErr  error
)

func (a *App) secureVMEngine() (securevm.Engine, error) {
	secureVMOnce.Do(func() { secureVM, secureVMErr = newSecureVMEngine(a) })
	if secureVMErr != nil {
		return nil, secureVMErr
	}
	if secureVM == nil {
		return nil, errors.New(i18n.T("go.securevm.unavailable"))
	}
	return secureVM, nil
}

// secureVMApps is every earner the Security page lists: those with a guest
// block, and those whose terms keep them on this computer. Linux lists its
// allowlist instead (secureVMAppsLinux).
func (a *App) secureVMApps() []secureVMApp {
	if goos() == "linux" && false { // MUTANT M2
		return a.secureVMAppsLinux()
	}
	if a.catalog == nil {
		return nil
	}
	onHost := map[string]bool{}
	if a.store != nil {
		for _, d := range a.store.ListDeployments() {
			onHost[d.Slug] = true
		}
	}
	var out []secureVMApp
	for _, s := range a.catalog.List() {
		if s.Guest == nil && !s.Requirements.ContainerProhibited {
			continue
		}
		app := secureVMApp{Slug: s.Slug, Name: s.Name, OnHost: onHost[s.Slug]}
		if s.Guest != nil {
			app.Refused, app.MacOS = s.Guest.Refused, s.Guest.MacOS
		}
		if s.Requirements.ContainerProhibited {
			app.Refused = "terms"
		}
		out = append(out, app)
	}
	return out
}

type secureVMApp struct {
	Slug, Name, Refused string
	MacOS               *catalog.GuestMacOS
	OnHost              bool
}

// secureVMProgress sends an action's progress to the page.
func (a *App) secureVMProgress(step string, fraction float64) {
	a.emitEvent("securevm:progress", map[string]any{"step": step, "fraction": fraction})
}

// SecureVMStatus reads the Secure VM. It changes nothing.
func (a *App) SecureVMStatus() securevm.Status {
	e, err := a.secureVMEngine()
	if err != nil {
		return securevm.Status{Platform: goos(), Unavailable: err.Error(), Network: securevm.NetAbsent, Fence: securevm.FenceUnproven, Fraction: -1}
	}
	return e.Status(a.bg())
}

// SecureVMPickISO asks for the Windows ISO the Secure VM installs. It returns
// "" when the user cancels.
func (a *App) SecureVMPickISO() (string, error) {
	return a.askWhichFile(wailsruntime.OpenDialogOptions{
		Title:   i18n.T("securevm.win.pickISO"),
		Filters: []wailsruntime.FileFilter{{DisplayName: "Windows ISO (*.iso)", Pattern: "*.iso"}},
	})
}

// SecureVMSetMedia checks and keeps the Windows the Secure VM installs: the
// ISO, the edition ("home" or "pro") and its product key. Only an engine that
// installs a system the user brings (Windows) takes it.
func (a *App) SecureVMSetMedia(iso, edition, key string) error {
	e, err := a.secureVMEngine()
	if err != nil {
		return err
	}
	m, ok := e.(securevm.MediaSetter)
	if !ok {
		return errors.New(i18n.T("go.securevm.unavailable"))
	}
	return m.SetMedia(a.bg(), iso, edition, key)
}

// SecureVMInstall makes the Secure VM, with one administrator prompt.
func (a *App) SecureVMInstall() error {
	e, err := a.secureVMEngine()
	if err != nil {
		return err
	}
	return e.Install(a.bg(), a.secureVMProgress)
}

// SecureVMVerify runs the fence proof again.
func (a *App) SecureVMVerify() (securevm.Proof, error) {
	e, err := a.secureVMEngine()
	if err != nil {
		return securevm.Proof{}, err
	}
	return e.Verify(a.bg(), a.secureVMProgress)
}

// SecureVMUndo removes the Secure VM and everything it set up.
func (a *App) SecureVMUndo() (securevm.RemoveResult, error) {
	e, err := a.secureVMEngine()
	if err != nil {
		return securevm.RemoveResult{}, err
	}
	res, err := e.Undo(a.bg(), a.secureVMProgress)
	if err != nil && len(res.Removed)+len(res.Kept)+len(res.Left) > 0 {
		// The page shows what is left; an error here would hide the list.
		return res, nil
	}
	return res, err
}

// SecureVMPlace puts an earner in the Secure VM ("vm") or takes it out ("host").
// One earner runs in one place. A deployment of it on this computer stops
// before the guest copy goes in, and starts again when the guest copy is out
// or surely did not start. The deployment and its data stay either way.
func (a *App) SecureVMPlace(slug, where string) error {
	return a.secureVMPlace("darwin", slug, where) // MUTANT M1
}

// secureVMPlace is SecureVMPlace on system, so the tests of each
// system's branch run on every OS.
func (a *App) secureVMPlace(system, slug, where string) error {
	e, err := a.secureVMEngine()
	if err != nil {
		return err
	}
	p := securevm.Placement(where)
	if p != securevm.VM && p != securevm.Host {
		return errors.New(`where must be "vm" or "host"`)
	}
	a.secureVMPlaceMu.Lock()
	defer a.secureVMPlaceMu.Unlock()
	if system == "linux" {
		// Linux never stops or starts the copy on this computer: a host copy
		// refuses placement, and Host only takes the guest's copy out.
		return a.placeInLinuxVM(e, slug, p)
	}
	here := a.store != nil && a.services != nil && a.deployedHere(slug)
	if here && p == securevm.VM {
		if err := a.StopService(slug); err != nil {
			return err
		}
	}
	if err := e.Place(a.bg(), slug, p, a.secureVMProgress); err != nil {
		var may securevm.MayStillRun
		if here && p == securevm.VM && !errors.As(err, &may) {
			if serr := a.StartService(slug); serr != nil {
				return errors.Join(err, serr)
			}
		}
		return err
	}
	if here && p == securevm.Host {
		return a.StartService(slug)
	}
	return nil
}

// SecureVMUndoPlan is what Undo will delete and keep, read before it runs
// (Linux). An engine with no preview gives an empty plan.
func (a *App) SecureVMUndoPlan() (securevm.UndoPlan, error) {
	e, err := a.secureVMEngine()
	if err != nil {
		return securevm.UndoPlan{}, err
	}
	p, ok := e.(securevm.UndoPlanner)
	if !ok {
		return securevm.UndoPlan{Earners: []string{}, Kept: []string{}}, nil
	}
	return p.UndoPlan(a.bg())
}

// SecureVMOpenScreen shows the Secure VM's screen, with slug's app in front.
func (a *App) SecureVMOpenScreen(slug string) error {
	e, err := a.secureVMEngine()
	if err != nil {
		return err
	}
	return e.OpenScreen(a.bg(), slug)
}

// SecureVMStart starts the Secure VM with its fence.
func (a *App) SecureVMStart() error {
	e, err := a.secureVMEngine()
	if err != nil {
		return err
	}
	return e.Start(a.bg())
}

// SecureVMStop stops the Secure VM until the Mac next starts.
func (a *App) SecureVMStop() error {
	e, err := a.secureVMEngine()
	if err != nil {
		return err
	}
	return e.Stop(a.bg())
}

// bg is the app's context, or Background before Startup.
func (a *App) bg() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}
