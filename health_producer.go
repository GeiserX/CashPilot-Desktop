package main

import (
	"context"
	"slices"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/health"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// The windowed health check restarts a service through the manager it reads the
// logs from; if the manager stops satisfying it, a restart: true signal would only
// ever be shown.
var _ health.Restarter = (*services.Manager)(nil)

// The same for every other copy: copies 2 and up, and copies through a proxy.
var _ health.CopyRestarter = (*services.Manager)(nil)

// producerStates gathers the per-service "is it actually earning?" verdicts that
// container state cannot give (see internal/health). It is the wiring only: every
// judgement lives in that package, and every log read is bounded there.
//
// Note what is deliberately NOT wired in: store.HealthScores' crash count. That
// counts rows matching '%_error', and every such row production writes is a user
// action that failed — deploy_error, stop_error, start_error, restart_error,
// remove_error (internal/services/manager.go). Three failed Deploy clicks while the
// container runtime was off would have put a red "it keeps stopping unexpectedly"
// badge on a service that is up and earning, for the rest of the day. Desktop
// records no event at all for a container that exits on its own. What is wired in
// is the runtime's own answer, read now for each service's first copy
// (deployedNow): its restart count and the start of its current run, which say a
// container it keeps starting again is looping even in the second it is "running".
func (a *App) producerStates(deployments []store.Deployment) map[string]health.Report {
	_, reports := a.liveHealth(deployments)
	return reports
}

// liveHealth is the deployment rows with each status the runtime's word now, and the
// verdicts worked out from that same read, so the status a row draws and its loop
// verdict never disagree. GetAppState hands both to the window.
func (a *App) liveHealth(deployments []store.Deployment) ([]store.Deployment, map[string]health.Report) {
	lookup := a.healthLookup()
	// Before the early return: a routed service has no deployment row, and its copy
	// through the proxy is checked all the same.
	if a.services != nil && lookup != nil {
		health.CheckCopies(a.services, lookup, otherCopies(a.services.Copies(), a.services.ProxiedCopies()))
	}
	if len(deployments) == 0 {
		return deployments, nil
	}
	deployed := a.deployedNow(a.ctx, deployments)
	return withRuntimeStatus(deployments, deployed), health.Collect(a.ctx, a.healthLogs(), lookup, deployed)
}

// healthLookup is the catalog for internal/health, or nil: a.catalog is nil before
// startup finishes, and health treats a nil lookup as "could not look" rather than
// dereferencing it.
func (a *App) healthLookup() health.ServiceLookup {
	if a.catalog == nil {
		return nil
	}
	return a.catalog
}

// healthLogs is the log reader for internal/health, or nil: a.services is nil in the
// scheduler tests.
func (a *App) healthLogs() health.LogReader {
	if a.services == nil {
		return nil
	}
	return a.services
}

// withRuntimeStatus is a copy of rows with each status the one deployedNow worked out
// to draw. A refresh during a loop writes "restarting" into the row, and the
// dashboard would keep drawing a recovered service as degraded with a Start button.
// Nothing is written to the database: the next refresh does that.
func withRuntimeStatus(rows []store.Deployment, deployed []health.Deployed) []store.Deployment {
	out := slices.Clone(rows)
	for i := range out {
		if i < len(deployed) && deployed[i].Slug == out[i].Slug {
			out[i].Status = deployed[i].ContainerState
		}
	}
	return out
}

// runFactsTimeout bounds the runtime read behind the loop status, so a wedged runtime
// costs a missing loop verdict (the rows' own word is used, see deployedNow), never
// a frozen window.
const runFactsTimeout = 3 * time.Second

// deployedNow is the deployment rows with what the runtime says about each service's
// first copy right now, each ContainerState the status the window draws for it: the
// runtime's word when it answered for the container the row names, else the row's.
// The one exception is a row that says "restarting" when no answer came (the read
// failed or timed out, or that container is gone): a refresh caught that state in
// passing, so it is no evidence of a loop now, and the row is drawn as unknown ("")
// until the next read answers. Any other word in the row is kept, as before.
func (a *App) deployedNow(ctx context.Context, deployments []store.Deployment) []health.Deployed {
	var facts map[string][]health.RunFacts
	if a.services != nil && len(deployments) > 0 {
		if ctx == nil {
			ctx = context.Background()
		}
		readCtx, cancel := context.WithTimeout(ctx, runFactsTimeout)
		facts = a.services.RunFacts(readCtx)
		cancel()
	}
	deployed := make([]health.Deployed, 0, len(deployments))
	for _, dep := range deployments {
		d := health.Deployed{
			Slug:           dep.Slug,
			ContainerState: dep.Status,
			Runtime:        dep.Runtime,
			ContainerID:    dep.ContainerID,
		}
		for _, f := range facts[dep.Slug] {
			if health.SameContainer(f.ContainerID, dep.ContainerID) {
				d.Run = &f
				break
			}
		}
		switch {
		case d.Run != nil && d.Run.Status != "":
			d.ContainerState = d.Run.Status
		case d.Run == nil && a.services != nil && dep.Runtime != health.NativeRuntime && dep.Status == "restarting":
			d.ContainerState = ""
		}
		deployed = append(deployed, d)
	}
	return deployed
}

// otherCopies is every copy the windowed check judges besides a service's first:
// copies 2 and up as the last refresh listed them, and every copy through a proxy as
// the last status read saw it, a routed service's included (web CashPilot #809). A
// proxied copy counts as running only while its tunnel runs and has proved its exit:
// an earner in a tunnel that is down or still coming up has nothing to judge, and
// the owner and the cap stop a copy by stopping its tunnel.
func otherCopies(copies map[string][]runtime.ContainerInfo, proxied []runtime.ProxiedCopy) []health.Copy {
	var out []health.Copy
	for slug, infos := range copies {
		for _, info := range infos {
			if info.Instance > 1 {
				out = append(out, health.Copy{Slug: slug, Instance: info.Instance, State: info.Status})
			}
		}
	}
	for _, c := range proxied {
		if c.ProxyID <= 0 {
			continue
		}
		state := c.Status
		if c.TunnelStatus != "running" || c.ExitIP == "" {
			state = "tunnel " + c.TunnelStatus
		}
		out = append(out, health.Copy{Slug: c.Slug, ProxyID: c.ProxyID, State: state})
	}
	return out
}
