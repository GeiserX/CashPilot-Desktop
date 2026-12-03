package main

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/miners"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// minerReader holds the latest reading of the LAN miners named in Settings
// (CASHPILOT_MINERS), as the web worker's _miner_loop does.
type minerReader struct {
	mu sync.Mutex
	// snap is the snapshot Fleet and the heartbeat show, nil while no list is set.
	// It is replaced whole and never changed after it is stored.
	snap *miners.Snapshot
	// list is the CASHPILOT_MINERS value snap was read from.
	list string
	// rev counts list changes. A read stores its result only when no change came
	// while it ran, so a slow read of an older list never replaces a newer one,
	// even when the list went back to the same text (A, B, A).
	rev uint64
	// wake starts a read at once, after Settings changed the list.
	wake chan struct{}
	// read reads the targets. nil reads the network; a test replaces it.
	read func(ctx context.Context, targets []miners.Target) miners.Snapshot
}

// minerSnapshot is the latest snapshot of this computer's LAN miners, or nil when
// none are listed.
func (a *App) minerSnapshot() *miners.Snapshot {
	a.minerRead.mu.Lock()
	defer a.minerRead.mu.Unlock()
	return a.minerRead.snap
}

// wakeMinerReader reads the list again now, after Settings saved a new one.
func (a *App) wakeMinerReader() {
	a.minerRead.mu.Lock()
	wake := a.minerRead.wake
	a.minerRead.mu.Unlock()
	if wake == nil {
		return
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

// startList shows list at once, before its first read: its errors and no device,
// so a miner taken off the list is never shown. A list whose entries were all
// refused is complete as it is, so it gets a read time. nil when the list is empty.
func startList(list string, now time.Time) *miners.Snapshot {
	targets, errs := miners.ParseTargets(list)
	if len(targets) == 0 && len(errs) == 0 {
		return nil
	}
	snap := &miners.Snapshot{Errors: errs, Devices: []miners.Device{}}
	if len(targets) == 0 {
		at := miners.FormatTime(now)
		snap.ReadAt = &at
	}
	return snap
}

// syncMinerList makes the saved CASHPILOT_MINERS list the one Fleet and the
// heartbeat show, and makes any read of another list still running drop its result.
// It reads the config and installs the list under one lock, so a save that lands
// at the same time cannot be undone by an older copy of the list. It returns the
// list, its revision, and whether it changed.
func (a *App) syncMinerList() (list string, rev uint64, changed bool) {
	a.minerRead.mu.Lock()
	defer a.minerRead.mu.Unlock()
	list = a.cfg.Config().Miners
	if minerConfigRead != nil {
		minerConfigRead()
	}
	if a.minerRead.snap != nil && a.minerRead.list == list {
		return list, a.minerRead.rev, false
	}
	a.minerRead.rev++
	a.minerRead.list = list
	a.minerRead.snap = startList(list, time.Now())
	return list, a.minerRead.rev, true
}

// minerConfigRead runs in syncMinerList right after it read the config. Only tests
// set it, to save another list at that moment.
var minerConfigRead func()

// minerListSet runs in readMiners right after the list is set. Only tests set it,
// to change the list at that moment.
var minerListSet func()

// readMiners reads the listed miners once.
func (a *App) readMiners(ctx context.Context) {
	list, rev, _ := a.syncMinerList()
	if minerListSet != nil {
		minerListSet()
	}
	targets, errs := miners.ParseTargets(list)
	if len(targets) == 0 {
		return
	}
	if errs == nil {
		errs = []string{}
	}
	a.minerRead.mu.Lock()
	read := a.minerRead.read
	a.minerRead.mu.Unlock()
	if read == nil {
		reader := &miners.Reader{}
		read = reader.ReadAll
	}
	snap := read(ctx, targets)
	snap.Errors = errs
	a.minerRead.mu.Lock()
	defer a.minerRead.mu.Unlock()
	if a.minerRead.rev == rev {
		a.minerRead.snap = &snap
	}
}

// startMinerReader reads the listed miners every miners.ReadInterval, and at once
// when Settings changes the list.
func (a *App) startMinerReader(ctx context.Context) {
	if ctx == nil || a.cfg == nil {
		return
	}
	// The first heartbeat may go out before the first read: it carries the list
	// waiting, as the web worker's does.
	a.syncMinerList()
	wake := make(chan struct{}, 1)
	a.minerRead.mu.Lock()
	a.minerRead.wake = wake
	a.minerRead.mu.Unlock()
	go func() {
		for {
			a.readMiners(ctx)
			timer := time.NewTimer(miners.ReadInterval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			case <-wake:
				timer.Stop()
			}
		}
	}()
}

// fleetMiners is FleetState.Miners: this computer's snapshot under "0", and each
// worker's from its last heartbeat. nil when the stored reports cannot be read, so
// the window keeps the readings it has rather than drawing every miner gone.
func (a *App) fleetMiners(devices []store.FleetDevice) map[string]*miners.Snapshot {
	reports, err := a.store.FleetReports()
	if err != nil {
		return nil
	}
	out := map[string]*miners.Snapshot{}
	if snap := a.minerSnapshot(); snap != nil {
		out["0"] = snap
	}
	for _, d := range devices {
		if r, ok := reports[d.ID]; ok && d.ID > 0 && r.Miners != nil {
			out[strconv.FormatInt(d.ID, 10)] = r.Miners
		}
	}
	return out
}

// minersSettingError is a refused CASHPILOT_MINERS entry in the language of the
// window. A malformed entry is named by its position only: it can hold a password.
func minersSettingError(e miners.TargetError) error {
	switch e.Kind {
	case "too many":
		return errors.New(i18n.T("go.app.settings.error.minersTooMany", "max", strconv.Itoa(miners.MaxDevices)))
	case "not allowed":
		return errors.New(i18n.T("go.app.settings.error.minersNotAllowed", "entry", e.Entry))
	}
	return errors.New(i18n.T("go.app.settings.error.minersEntry", "n", strconv.Itoa(e.Index)))
}
