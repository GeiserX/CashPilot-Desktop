package main

import (
	"context"
	"errors"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// The Linux Secure VM's view of this App. It has no build tag, so its tests
// run on every OS; securevm_linux.go wires it in on Linux only.

// linuxVMDeps are the engine's dependencies on the App. Each reads the App
// when it is called, not when the engine is made, because the engine can be
// made before Startup has opened the store.
func (a *App) linuxVMDeps() linuxvm.Deps {
	d := linuxvm.Deps{HostCopies: runtime.ListHostCopies, LocalHostname: runtime.DeviceHostname}
	if a == nil {
		return d
	}
	d.HostCopies = a.linuxHostCopies
	d.InstallSeen = func(installID string) []string {
		if a.secureVMSweeper == nil {
			return nil
		}
		return a.secureVMSweeper.seen(installID)
	}
	d.Placements = appPlacements{a}
	d.Service = func(slug string) (catalog.Service, bool) {
		if a.catalog == nil {
			return catalog.Service{}, false
		}
		return a.catalog.Get(slug)
	}
	d.Settings = func(slug string) (map[string]string, bool, error) {
		if a.store == nil {
			return nil, false, errors.New(i18n.T("go.securevm.unavailable"))
		}
		stored, err := a.store.GetCredentials(slug)
		if err != nil {
			return nil, false, err
		}
		return stored, a.credsConfigured(slug, stored), nil
	}
	d.HostnamePrefix = func() string {
		if a.cfg == nil {
			return ""
		}
		return a.cfg.Config().HostnamePrefix
	}
	d.Apps = func() []linuxvm.AppSpec {
		var out []linuxvm.AppSpec
		for _, s := range a.secureVMAppsLinux() {
			out = append(out, linuxvm.AppSpec{Slug: s.Slug, Name: s.Name, OnHost: s.OnHost})
		}
		return out
	}
	return d
}

// linuxHostCopies is the host-copy list Install and Place read. Desktop's
// own deployments count too. A deployment of an allowlisted earner that no
// engine lists sits on an engine that is not running now, for example
// rootless Docker that the user stopped. That engine starts it again by its
// restart policy, without Desktop. So the list fails and names it, as a list
// that cannot be read does. The way out is the dashboard's Remove: once the
// engine Desktop uses answers that it holds no such container, Remove clears
// the row (services.Manager.Remove). While the engine cannot be reached, the
// row and the refusal stay.
func (a *App) linuxHostCopies(ctx context.Context) (allow.Scan, error) {
	if a.store == nil {
		return allow.Scan{}, errors.New(i18n.T("go.securevm.unavailable"))
	}
	scan, err := runtime.ListHostCopies(ctx)
	if err != nil {
		return scan, err
	}
	deployed, err := a.store.Deployments()
	if err != nil {
		return allow.Scan{}, err
	}
	listed := map[string]bool{}
	for _, c := range scan.Copies {
		listed[c.Slug] = true
	}
	var names []string
	for _, dep := range deployed {
		if !allow.Allowed(dep.Slug) || listed[dep.Slug] {
			continue
		}
		name := dep.Slug
		if a.catalog != nil {
			if svc, ok := a.catalog.Get(dep.Slug); ok && svc.Name != "" {
				name = svc.Name
			}
		}
		names = append(names, name)
	}
	if len(names) > 0 {
		return allow.Scan{}, errors.New(i18n.T("go.linuxvm.deployedEngineDown", "names", strings.Join(names, ", ")))
	}
	return scan, nil
}

// appPlacements is the store's placement table, read through the App so a
// store opened after the engine was made is the one used.
type appPlacements struct{ a *App }

var errNoStore = errors.New("the store is not open")

func (p appPlacements) st() (*store.Store, error) {
	if p.a.store == nil {
		return nil, errNoStore
	}
	return p.a.store, nil
}

func (p appPlacements) UpsertSecureVMPlacement(rec store.SecureVMPlacement) error {
	st, err := p.st()
	if err != nil {
		return err
	}
	return st.UpsertSecureVMPlacement(rec)
}

func (p appPlacements) GetSecureVMPlacement(slug string) (store.SecureVMPlacement, bool, error) {
	st, err := p.st()
	if err != nil {
		return store.SecureVMPlacement{}, false, err
	}
	return st.GetSecureVMPlacement(slug)
}

func (p appPlacements) ListSecureVMPlacements() ([]store.SecureVMPlacement, error) {
	st, err := p.st()
	if err != nil {
		return nil, err
	}
	return st.ListSecureVMPlacements()
}

func (p appPlacements) DeleteSecureVMPlacement(slug string) error {
	st, err := p.st()
	if err != nil {
		return err
	}
	return st.DeleteSecureVMPlacement(slug)
}

func (p appPlacements) ClearSecureVMPlacements(keep string) (int64, error) {
	st, err := p.st()
	if err != nil {
		return 0, err
	}
	return st.ClearSecureVMPlacements(keep)
}

// secureVMAppsLinux is the Security page's list on Linux: the allowlisted
// earners only, in the catalog's names, with whether each is deployed on
// this computer. No guest block or terms filter applies there.
func (a *App) secureVMAppsLinux() []secureVMApp {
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
	for _, slug := range allow.Slugs {
		s, ok := a.catalog.Get(slug)
		if !ok {
			continue
		}
		out = append(out, secureVMApp{Slug: slug, Name: s.Name, OnHost: onHost[slug]})
	}
	return out
}

// placeInLinuxVM is SecureVMPlace on Linux, under secureVMPlaceMu. It also
// takes the slug's deploy lock, so a deploy of the earner here and its
// placement never run at once. It never stops or starts the earner on this
// computer: the engine refuses while a host copy exists, and Host only
// takes the guest's copy out. Its error, MayStillRun included, is the
// engine's own.
func (a *App) placeInLinuxVM(e securevm.Engine, slug string, where securevm.Placement) error {
	if a.catalog != nil {
		lock := a.deployCredentialsLock(slug)
		lock.startDeploy(&a.credentialsMu)
		defer lock.deploy.Unlock()
	}
	return e.Place(a.bg(), slug, where, a.secureVMProgress)
}
