package services

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
)

// Route at deploy (web app/route_gate.py, docs/proxies.md "Route a service at
// deploy"). A service can run through one of the owner's proxies from its first
// start, so it never runs once from this machine's own IP. It runs as the proxy's
// copy of it, with the deploy's own device names, and the store keeps its route
// (store.SetRoute) after it is removed. DeployWith is the one way a container of a
// service starts on this machine's own network, and it refuses a routed service
// unless the owner confirms leaving the route.

// ProxiedOnlyEnv set to true makes this machine refuse every service that does not run
// through a proxy. Only whoever starts the app can set it; the app cannot change it.
const ProxiedOnlyEnv = "CASHPILOT_PROXIED_ONLY"

// ProxiedOnly reports whether CASHPILOT_PROXIED_ONLY is set.
func ProxiedOnly() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CASHPILOT_PROXIED_ONLY"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// RouteError is a deploy refused because the service must not run from this machine's
// own IP. Code is "route_locked", "route_unknown" or "proxied_only".
type RouteError struct {
	Code    string
	Message string
}

func (e *RouteError) Error() string { return e.Message }

// IsRouteLocked reports whether err is a refusal the owner can lift by confirming that
// the service leaves its route.
func IsRouteLocked(err error) bool {
	var re *RouteError
	return errors.As(err, &re) && re.Code == "route_locked"
}

// directAllowed refuses a service that would run from this machine's own IP when it
// must not. It returns the proxy the service leaves, when leaveRoute lets it.
func (m *Manager) directAllowed(svc catalog.Service, slug string, leaveRoute bool) (int64, bool, error) {
	name := orText(svc.Name, slug)
	if ProxiedOnly() {
		return 0, false, &RouteError{"proxied_only", fmt.Sprintf(
			"This computer runs services only through a proxy (%s is set), so %s was not started from its own IP. "+
				"Deploy it with a route through one of your proxies.", ProxiedOnlyEnv, name)}
	}
	id, routed, err := m.store.GetRoute(slug)
	if err != nil {
		return 0, false, &RouteError{"route_unknown", fmt.Sprintf(
			"Could not read whether %s runs through a proxy (%v), so it was not started from this computer's own IP.", name, err)}
	}
	if routed && !leaveRoute {
		return 0, false, &RouteError{"route_locked", fmt.Sprintf(
			"%s runs through a proxy on this computer. Running it from this computer's own IP shows that IP to %s. "+
				"Confirm to switch it, or deploy it again with its route. Nothing was deployed.", name, name)}
	}
	return id, routed, nil
}

// RouteLeftError is a deploy from this machine's own IP that failed after the copy
// through the proxy was removed for it (web app/main.py _say_route_left). The
// runtime's own error ("nothing was deployed", "the running container was not
// touched") covers only that deploy; this says the routed copy is gone too. The
// route stays recorded and no deployment is, so DeployRouted takes it back. Err
// is the runtime's error, so errors.As still finds what failed.
type RouteLeftError struct {
	Message string
	Err     error
}

func (e *RouteLeftError) Error() string { return e.Message }
func (e *RouteLeftError) Unwrap() error { return e.Err }

func (m *Manager) routeLeftError(svc catalog.Service, slug string, id int64, err error) error {
	proxy := i18n.T("route.proxyN", "id", id)
	if d, _, lerr := m.loadProxy(id); lerr == nil && strings.TrimSpace(d.Name) != "" {
		proxy = d.Name
	}
	return &RouteLeftError{
		Message: i18n.T("go.services.routeLeftRefused",
			"name", orText(svc.Name, slug),
			"detail", strings.TrimSpace(err.Error()),
			"proxy", proxy),
		Err: err,
	}
}

// startAllowed is the deploy's rule (directAllowed) for a Start or Restart of a
// container that already exists on this machine's own network: one made before
// CASHPILOT_PROXIED_ONLY was set, or before the service was routed, is held to it
// all the same. Leaving a route takes a deploy, so a start never does.
func (m *Manager) startAllowed(slug string) error {
	if err := m.refuseHeld(slug, "started"); err != nil {
		return err
	}
	svc, _ := m.catalog.Get(slug)
	_, _, err := m.directAllowed(svc, slug, false)
	return err
}

// HoldDirect stops every service running from this machine's own IP when
// CASHPILOT_PROXIED_ONLY is set. A deploy, a Start and a Restart refuse one
// already, but one deployed before the setting keeps running, and Docker starts it
// again after a reboot (restart policy unless-stopped). The app runs this at its
// start and every runtime.FenceGuard. A stop counts as the user's for Docker and for
// the LAN fence's guard, so neither brings it back. It returns the slugs it stopped,
// with "-N" for copy N.
//
// It never waits for a service's lock: the fence's loop runs it, and a deploy
// that holds the lock for minutes must not hold the fence back. A service
// whose lock is taken is left to the next run, FenceGuard later; the change
// that holds it is refused from this IP already.
func (m *Manager) HoldDirect(ctx context.Context) []string {
	if !ProxiedOnly() {
		return nil
	}
	units, err := m.List(ctx)
	if err != nil {
		return nil
	}
	var stopped []string
	for _, u := range units {
		// A restarting container runs again as soon as Docker's backoff ends.
		if u.Status != "running" && u.Status != "restarting" {
			continue
		}
		name := u.Slug
		if u.Instance > 1 {
			name = fmt.Sprintf("%s-%d", u.Slug, u.Instance)
		}
		hctx, h, release, ok := m.tryLockWithin(ctx, u.Slug)
		if !ok {
			continue
		}
		err := m.holdDirect(hctx, h, u.Slug, u.Instance)
		release()
		if err != nil {
			m.store.RecordEvent(u.Slug, "stop_error", err.Error())
			continue
		}
		stopped = append(stopped, name)
	}
	return stopped
}

// holdDirect is HoldDirect's stop of copy n of slug, under its lock, as
// Stop and StopCopy.
func (m *Manager) holdDirect(ctx context.Context, h HeldSlug, slug string, n int) error {
	if err := m.held(h, slug); err != nil {
		return err
	}
	if n > 1 {
		if err := m.stopCopy(ctx, h, slug, n); err != nil {
			return err
		}
	} else {
		if err := m.providerForSlug(slug).Stop(ctx, h, slug, m.stopTimeout(slug)); err != nil {
			return err
		}
		if dep, ok, err := m.store.GetDeployment(slug); err == nil && ok {
			dep.Status = "stopped"
			_ = m.store.UpsertDeployment(dep)
		}
	}
	m.store.RecordEvent(slug, "stopped", fmt.Sprintf("%s is set, so nothing runs from this computer's own IP", ProxiedOnlyEnv))
	return nil
}

// Route returns the proxy slug is routed through and whether it runs as that route:
// routed, with a copy through that proxy and no container of its own on this machine.
func (m *Manager) Route(slug string) (int64, bool) {
	id, routed, err := m.store.GetRoute(slug)
	if err != nil || !routed {
		return 0, false
	}
	if _, deployed, err := m.store.GetDeployment(slug); err != nil || deployed {
		return 0, false
	}
	copies, err := m.store.ListProxiedCopies(id)
	if err != nil {
		return 0, false
	}
	for _, c := range copies {
		if c.Slug == slug {
			return id, true
		}
	}
	return 0, false
}

// Routes returns slug -> proxy id of every service that runs as its route.
func (m *Manager) Routes() map[string]int64 {
	out := map[string]int64{}
	all, err := m.store.ListRoutes()
	if err != nil {
		return out
	}
	for slug := range all {
		if id, ok := m.Route(slug); ok {
			out[slug] = id
		}
	}
	return out
}

// DeployRouted deploys slug through proxy id, never from this machine's own IP. The
// route is recorded before the copy exists, so no other deploy can start the service
// from this machine's IP meanwhile; a deploy that fails puts the earlier route back.
// It holds the service's deploy lock throughout, as DeployWith does, so that rollback
// never undoes another deploy's route.
func (m *Manager) DeployRouted(ctx context.Context, slug string, credentials map[string]string, id int64, acknowledged ...string) (ProxiedResult, error) {
	h, releaseLock, lockErr := m.lockSlug(ctx, slug)
	if lockErr != nil {
		return ProxiedResult{}, lockErr
	}
	defer releaseLock()
	return m.deployRouted(ctx, h, slug, credentials, id, acknowledged)
}

// deployRouted is DeployRouted under slug's lock.
func (m *Manager) deployRouted(ctx context.Context, h HeldSlug, slug string, credentials map[string]string, id int64, acknowledged []string) (ProxiedResult, error) {
	if err := m.held(h, slug); err != nil {
		return ProxiedResult{}, err
	}
	svc, ok := m.catalog.Get(slug)
	if !ok {
		return ProxiedResult{}, errors.New(i18n.T("go.services.unknownService", "slug", slug))
	}
	if svc.ManualOnly {
		return ProxiedResult{}, errors.New(i18n.T("go.services.manual", "name", svc.Name))
	}
	if err := refuseRetired(svc); err != nil {
		return ProxiedResult{}, err
	}
	if svc.Custom {
		return ProxiedResult{}, errors.New(i18n.T("go.services.route.custom", "name", svc.Name))
	}
	if why := m.ProxyRefusal(slug); why != "" {
		return ProxiedResult{}, errors.New(why)
	}
	if err := m.refuseHeld(slug, "deployed"); err != nil {
		return ProxiedResult{}, err
	}
	if _, deployed, err := m.store.GetDeployment(slug); err != nil {
		return ProxiedResult{}, err
	} else if deployed {
		return ProxiedResult{}, errors.New(i18n.T("go.services.route.ownIP", "name", svc.Name))
	}
	before, had, err := m.store.GetRoute(slug)
	if err != nil {
		return ProxiedResult{}, err
	}
	if had && before != id {
		if _, running := m.Route(slug); running {
			return ProxiedResult{}, errors.New(i18n.T("go.services.route.otherProxy", "name", svc.Name))
		}
	}
	if _, _, err := m.store.SetRoute(slug, id); err != nil {
		return ProxiedResult{}, fmt.Errorf("%s: %w", i18n.T("go.services.route.notRecorded", "name", svc.Name), err)
	}
	result, err := m.runProxied(ctx, h, slug, id, svc, credentials, true, acknowledged)
	if err != nil {
		if had {
			_, _, _ = m.store.SetRoute(slug, before)
		} else {
			_ = m.store.DeleteRoute(slug)
		}
		return ProxiedResult{}, err
	}
	return result, nil
}

// RouteLogs is the log tail of a routed service's copy.
func (m *Manager) RouteLogs(ctx context.Context, slug string, id int64, lines int) (string, error) {
	p, err := m.proxier()
	if err != nil {
		return "", err
	}
	logger, ok := p.(interface {
		ProxiedLogs(ctx context.Context, slug string, proxyID int64, lines int) (string, error)
	})
	if !ok {
		return "", errors.New("this runtime cannot read a proxied copy's logs")
	}
	return logger.ProxiedLogs(ctx, slug, id, lines)
}
