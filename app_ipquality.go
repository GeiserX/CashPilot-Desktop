package main

// IP checks (internal/ipquality): how good each egress is for earning, from
// lists this computer downloads in bulk. This file starts the hourly refresh,
// gives the proxy views their scores and works out this computer's own line.
// Nothing here sends an egress address anywhere; in "off" nothing is downloaded.

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/activity"
	"github.com/GeiserX/CashPilot-Desktop/internal/filelock"
	"github.com/GeiserX/CashPilot-Desktop/internal/ipquality"
	"github.com/GeiserX/CashPilot-Desktop/internal/ipscore"
)

// ipqCheckEvery is how often the app looks whether a list is due; ipqFirstCheck
// is the first look after the start, so the downloads never slow the start down.
var (
	ipqCheckEvery = time.Hour
	ipqFirstCheck = 30 * time.Second
)

// ipqKick asks the refresh loop for a check at once, when IP checks are turned
// back on. The check runs in the loop, so stopIPQuality waits for it to end.
// Tests replace it to see when it fires.
var ipqKick = func(a *App) {
	if a.ipq.kick == nil {
		return
	}
	select {
	case a.ipq.kick <- struct{}{}:
	default: // a check is already asked for
	}
}

// ipqRun is the refresh of this process; the window and the background helper
// also share a lock file (ipqCheck), so only one of them downloads.
var ipqRun sync.Mutex

type ipqState struct {
	engine *ipquality.Engine
	stop   func()
	kick   chan struct{}
	// runMu guards cancelRun, the cancel of the check in progress, so turning
	// IP checks off stops its downloads (ipqCancelRun).
	runMu     sync.Mutex
	cancelRun context.CancelFunc
}

// IPChecksView is the Settings card: the mode, each list and the network table.
type IPChecksView struct {
	Mode     string                 `json:"mode"`
	Lists    []ipquality.ListStatus `json:"lists"`
	Networks activity.IPGeoStatus   `json:"networks"`
}

// activityTable is the Activity page's network table, read when it exists. One
// table and one download for both features (refreshActivityNetworks).
type activityTable struct{ a *App }

func (t activityTable) ASRows(ips []string) map[string]activity.ASRow {
	if t.a.activity.geo == nil {
		return map[string]activity.ASRow{}
	}
	return t.a.activity.geo.ASRows(ips)
}

func (a *App) ipqMode() string {
	if a.cfg == nil {
		return ipquality.ModeOff
	}
	return ipquality.Mode(a.cfg.Config().IPChecks)
}

// startIPQuality wires the engine into the proxy views and starts the refresh:
// a first look shortly after the start, then one an hour and one on each kick,
// each doing nothing while IP checks are off. Call it after
// startActivitySampler, which makes the network table.
func (a *App) startIPQuality(ctx context.Context) {
	if ctx == nil || a.cfg == nil {
		return
	}
	a.ipq.engine = &ipquality.Engine{Dir: a.cfg.DataDir(), Geo: activityTable{a}}
	if a.services != nil {
		a.services.SetExitScorer(func(ips []string) map[string]ipscore.Score {
			return a.ipq.engine.Scores(ips, a.ipqMode())
		})
	}
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	kick := make(chan struct{}, 1)
	a.ipq.kick = kick
	a.ipq.stop = func() {
		cancel()
		<-done
	}
	go func() {
		defer close(done)
		wait := ipqFirstCheck
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-time.After(wait):
			case <-kick:
			}
			a.ipqCheck(loopCtx)
			wait = ipqCheckEvery
		}
	}()
}

func (a *App) stopIPQuality() {
	if a.ipq.stop != nil {
		a.ipq.stop()
		a.ipq.stop = nil
	}
}

// ipqCheck downloads the lists that are due and the network table when it is
// old, unless IP checks are off. One run at a time across the window and the
// helper. A failed list keeps its old copy and is tried again next hour.
func (a *App) ipqCheck(ctx context.Context) {
	if a.ipq.engine == nil || a.ipqMode() == ipquality.ModeOff {
		return
	}
	if !ipqRun.TryLock() {
		return
	}
	defer ipqRun.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.ipq.runMu.Lock()
	a.ipq.cancelRun = cancel
	a.ipq.runMu.Unlock()
	defer func() {
		a.ipq.runMu.Lock()
		a.ipq.cancelRun = nil
		a.ipq.runMu.Unlock()
	}()
	// Read the mode again now that a save to off can cancel this run: a save
	// between the first read and here finds no run to cancel.
	if a.ipqMode() == ipquality.ModeOff {
		return
	}
	unlock, ok := filelock.Acquire(ctx, filepath.Join(a.cfg.DataDir(), "ipquality.lock"), 0)
	if !ok {
		return
	}
	defer unlock()
	if due := a.ipq.engine.Due(); len(due) > 0 {
		_, errs, err := a.ipq.engine.Refresh(ctx, due)
		if err != nil && !errors.Is(err, ipquality.ErrBusy) {
			log.Printf("IP checks: %v", err)
		}
		for id, err := range errs {
			log.Printf("IP checks: list %s not refreshed: %v", id, err)
		}
	}
	// The network table, whether or not Activity is on. Its own lock file keeps
	// it to one process at a time, against the Activity triggers too.
	if ctx.Err() != nil || a.ipqMode() == ipquality.ModeOff {
		return
	}
	if a.activity.geo != nil && a.activity.geo.NeedsRefresh() {
		if err := a.refreshActivityNetworks(ctx); err != nil && !errors.Is(err, activity.ErrDownloadBusy) {
			log.Printf("IP checks: network table not refreshed: %v", err)
		}
	}
}

// ipqCancelRun stops the check in progress, if any: IP checks were turned off.
// The lists left undownloaded keep their old copies. The Activity page's own
// downloads of the network table are not this run's and go on.
func (a *App) ipqCancelRun() {
	a.ipq.runMu.Lock()
	defer a.ipq.runMu.Unlock()
	if a.ipq.cancelRun != nil {
		a.ipq.cancelRun()
	}
}

// ipChecksView is what the Settings card shows.
func (a *App) ipChecksView() IPChecksView {
	view := IPChecksView{Mode: a.ipqMode(), Lists: []ipquality.ListStatus{}}
	if a.ipq.engine != nil {
		view.Lists = a.ipq.engine.Status()
	}
	if a.activity.geo != nil {
		view.Networks = a.activity.geo.Status()
	}
	return view
}

// knownEgress is the fence's cached egress read; DockerProvider has it.
type knownEgress interface {
	KnownEgressIP() string
}

// thisLine is this computer's public address, as the fence's existing egress
// lookup last found it, with its score. nil when no lookup has found one yet: it
// never asks the echo service itself.
func (a *App) thisLine() *ipscore.Score {
	known, ok := a.fence.(knownEgress)
	if !ok || a.ipq.engine == nil {
		return nil
	}
	ip := known.KnownEgressIP()
	if ip == "" {
		return nil
	}
	// Desktop has no guess of its own about its line (the worker's DMI hint on
	// the web), so there is no hint.
	s := a.ipq.engine.Scores([]string{ip}, a.ipqMode())[ip]
	return &s
}
