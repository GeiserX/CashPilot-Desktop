package main

import (
	"context"
	"time"
)

// restartWatchInterval is how often the restart watch reads the runtime. A read is one
// container list and one inspect per running earner, no stats, so it is cheap. A
// container that keeps exiting waits up to a minute between starts under Docker's
// back-off, so fifteen seconds sees most of its exits while Docker still holds their
// exit code.
const restartWatchInterval = 15 * time.Second

// startRestartWatch starts the loop that turns restarts the runtime made on its own
// into health events (services.Manager.WatchRestarts). It runs on its own timer, not
// on a refresh: the dashboard after a deploy reads the stored state and never asks
// for a refresh, so a container failing its login would have shown as healthy until
// someone pressed Refresh. When the watch finds something new it tells the window,
// which reads the state again.
func (a *App) startRestartWatch(ctx context.Context) {
	if ctx == nil || a.store == nil || a.services == nil {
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

// watchRestarts is one pass of the watch. It reports whether it told the window.
func (a *App) watchRestarts(ctx context.Context) bool {
	if !a.services.WatchRestarts(ctx) || ctx.Err() != nil {
		return false
	}
	a.emitEvent("deployment:changed", "")
	return true
}

// stopRestartWatch stops the loop and waits for it, so Shutdown never closes the
// store under an event being written.
func (a *App) stopRestartWatch() {
	if a.restartWatchStop != nil {
		a.restartWatchStop()
		a.restartWatchStop = nil
	}
}
