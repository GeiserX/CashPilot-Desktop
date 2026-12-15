package main

import (
	"context"
	"maps"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/health"
)

// restartWatchInterval is how often the restart watch asks the runtime. A read is one
// container list and one inspect per service's first copy that is up, no stats, so it
// is cheap.
const restartWatchInterval = 15 * time.Second

// startRestartWatch starts the loop that tells the window when a service starts or
// stops looping. It runs on its own timer, not on a refresh: the dashboard after a
// deploy reads the stored state and never asks for a refresh, so a container failing
// its login would have shown as healthy until someone pressed Refresh.
//
// The watch is only the trigger. It works the loop status out exactly as the
// dashboard does (deployedNow, then health.Looping), from what the runtime says
// right now, and it writes nothing: no event, no count, no checkpoint. So the GUI and
// the headless helper (daemon.go) can never count one restart twice. Only a process
// with a window runs it, because only a window has anything to redraw.
func (a *App) startRestartWatch(ctx context.Context) {
	if ctx == nil || !a.window || a.store == nil || a.services == nil {
		return
	}
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	a.restartWatchStop = func() {
		cancel()
		<-done
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(restartWatchInterval)
		defer ticker.Stop()
		for {
			a.watchRestarts(loopCtx)
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// watchRestarts is one pass of the watch. It reports whether it told the window,
// which it does when the set of looping services differs from the last pass. The
// first pass of a process tells the window only when something loops.
func (a *App) watchRestarts(ctx context.Context) bool {
	now := time.Now()
	looping := map[string]bool{}
	for _, dep := range a.deployedNow(ctx, a.store.ListDeployments()) {
		if health.Looping(dep, now) {
			looping[dep.Slug] = true
		}
	}
	if ctx.Err() != nil {
		return false
	}
	a.loopMu.Lock()
	changed := !maps.Equal(a.looping, looping)
	a.looping = looping
	a.loopMu.Unlock()
	if !changed {
		return false
	}
	a.emitEvent("deployment:changed", "")
	return true
}

// stopRestartWatch stops the loop and waits for it, so Shutdown never closes the
// store under a pass that is reading it.
func (a *App) stopRestartWatch() {
	if a.restartWatchStop != nil {
		a.restartWatchStop()
		a.restartWatchStop = nil
	}
}
