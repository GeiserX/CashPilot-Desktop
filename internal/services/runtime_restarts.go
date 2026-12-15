package services

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/health"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// runtimeRestarts turns the runtime's own restarts into health events.
//
// A container whose app exits (a wrong login, a crash) is started again by the
// runtime's restart policy, never by this app, so no event was written for it, and
// the health score read "100 · 0 restarts · 0 crashes" for a container started again
// ten times in a minute. WatchRestarts reads the runtime's facts on a timer of its
// own (App.startRestartWatch), so the dashboard learns of a loop without anyone
// pressing Refresh, and writes what is new since its last read:
//
//   - a "restarted" event per restart the runtime counted (RestartCount went up);
//   - an "exit_error" crash per run it saw end with a non-zero code. Docker sets the
//     exit code back to 0 when a run begins, so an exit is judged only while the
//     container is "restarting", and each run's end (FinishedAt) once. A restart
//     whose run ended while nobody looked is counted as a restart and not judged:
//     a crash is never made up from another run's code.
//
// A read that failed changes nothing: the last good count stays the baseline, so a
// count of 10, then no answer, then 10 again adds nothing. The baseline is kept in
// the store, so a restart of the app neither counts old restarts again nor forgets
// the ones made while it was closed.
type runtimeRestarts struct {
	// pass lets one WatchRestarts run at a time.
	pass sync.Mutex

	mu sync.Mutex
	// since is when the manager began watching. A container made before it, seen
	// for the first time, keeps the restarts it had: nobody knows which of them were
	// counted, so none are.
	since  time.Time
	loaded bool
	seen   map[string]*restartsSeen
}

type restartsSeen struct {
	checkpoint store.RestartCheckpoint
	// status and startedAt are the runtime's word and the start of the current run
	// at the last read; restarts are when the watch saw each restart, within
	// restartHistory, oldest first; looping is the verdict that read gave.
	status    string
	startedAt time.Time
	restarts  []time.Time
	looping   bool
}

// runFactsLister is a provider that can read its containers' run facts.
type runFactsLister interface {
	RunFacts(ctx context.Context) ([]runtime.RunFacts, error)
}

// maxRestartEvents bounds the events one read writes for one service, so a loop that
// ran for hours while the app was closed costs a bounded write. Past it the health
// score is 0 already.
const maxRestartEvents = 100

// restartHistory is how long the times of restarts are kept for the loop verdict,
// which looks back ten minutes (health.Looping).
const restartHistory = 10 * time.Minute

// restartNow is the clock of the watch; a test sets it.
var restartNow = time.Now

// WatchRestarts reads every provider's run facts and records what is new since the
// last read. It reports whether anything a window shows changed: new restarts or
// crashes, or a service starting or ending a loop. A provider whose read failed is
// skipped, and what was known of its containers stays as it was.
func (m *Manager) WatchRestarts(ctx context.Context) bool {
	if !m.restarts.pass.TryLock() {
		return false
	}
	defer m.restarts.pass.Unlock()
	m.loadRestartCheckpoints()
	read := map[runtime.Provider]bool{}
	changed := false
	for _, p := range m.providers {
		lister, ok := p.(runFactsLister)
		if !ok || read[p] {
			continue
		}
		read[p] = true
		facts, err := lister.RunFacts(ctx)
		if err != nil {
			continue
		}
		now := restartNow()
		for _, f := range facts {
			if f.Slug == "" || f.ContainerID == "" || f.Instance > 1 {
				continue
			}
			if m.noteRunFacts(f, now) {
				changed = true
			}
		}
	}
	return changed
}

// loadRestartCheckpoints reads the stored baselines once. A failed read leaves the
// watch to start from what it sees, as on a new install, and tries again next pass.
func (m *Manager) loadRestartCheckpoints() {
	m.restarts.mu.Lock()
	defer m.restarts.mu.Unlock()
	if m.restarts.loaded {
		return
	}
	if m.restarts.seen == nil {
		m.restarts.seen = map[string]*restartsSeen{}
	}
	if m.store == nil {
		m.restarts.loaded = true
		return
	}
	stored, err := m.store.ListRestartCheckpoints()
	if err != nil {
		return
	}
	for slug, c := range stored {
		if _, ok := m.restarts.seen[slug]; !ok {
			m.restarts.seen[slug] = &restartsSeen{checkpoint: c}
		}
	}
	m.restarts.loaded = true
}

// noteRunFacts records what f, a service's first copy, shows that the last read had
// not, and reports whether anything a window shows changed.
func (m *Manager) noteRunFacts(f runtime.RunFacts, now time.Time) bool {
	added, crashed, changed, ok := m.advanceRestarts(f, now)
	if !ok || m.store == nil {
		return changed
	}
	for range min(added, maxRestartEvents) {
		m.store.RecordEvent(f.Slug, "restarted", "the container runtime started it again after it stopped on its own")
	}
	if crashed {
		m.store.RecordEvent(f.Slug, "exit_error", fmt.Sprintf("it stopped on its own with exit code %d", f.ExitCode))
	}
	return changed
}

// advanceRestarts moves slug's baseline to f and returns what is new: how many
// restarts, whether the run that just ended crashed, whether a window should redraw,
// and false when the baseline could not be stored (nothing then changes).
func (m *Manager) advanceRestarts(f runtime.RunFacts, now time.Time) (added int, crashed, changed, ok bool) {
	m.restarts.mu.Lock()
	defer m.restarts.mu.Unlock()
	prev := m.restarts.seen[f.Slug]
	same := prev != nil && prev.checkpoint.ContainerID == f.ContainerID

	// The restarts since the last read.
	switch {
	case same && f.RestartCount >= prev.checkpoint.RestartCount:
		added = f.RestartCount - prev.checkpoint.RestartCount
	case same:
		// Started by hand since, which set the count back to 0: all of it is new.
		added = f.RestartCount
	default:
		// A container not seen before is new, and all its restarts with it, when it
		// was made after the last read of this service, or after the watch began.
		after := m.restarts.since
		if prev != nil && !prev.checkpoint.SeenAt.IsZero() {
			after = prev.checkpoint.SeenAt
		}
		if !f.Created.IsZero() && f.Created.After(after) {
			added = f.RestartCount
		}
	}

	// The run that just ended, judged once, and only while Docker still holds its
	// exit code. An exit before the watch began, or before the last judged one, was
	// judged already or belongs to history.
	lastExit := m.restarts.since
	if same && prev.checkpoint.LastExitAt.After(lastExit) {
		lastExit = prev.checkpoint.LastExitAt
	}
	judgedExit := time.Time{}
	if same {
		judgedExit = prev.checkpoint.LastExitAt
	}
	if f.Status == "restarting" && !f.FinishedAt.IsZero() && f.FinishedAt.After(lastExit) {
		crashed = f.ExitCode != 0
		judgedExit = f.FinishedAt
	}

	next := restartsSeen{
		checkpoint: store.RestartCheckpoint{Slug: f.Slug, ContainerID: f.ContainerID, RestartCount: f.RestartCount, LastExitAt: judgedExit, SeenAt: now},
		status:     f.Status,
		startedAt:  f.StartedAt,
	}
	if same {
		next.restarts = prev.restarts
	}
	for range min(added, maxRestartEvents) {
		next.restarts = append(next.restarts, now)
	}
	kept := next.restarts[:0:0]
	for _, at := range next.restarts {
		if ago := now.Sub(at); ago >= 0 && ago < restartHistory {
			kept = append(kept, at)
		}
	}
	next.restarts = kept
	next.looping = health.Looping(health.Deployed{ContainerState: "running", ContainerID: f.ContainerID, Run: next.facts()}, now)

	moved := prev == nil || prev.checkpoint.ContainerID != next.checkpoint.ContainerID ||
		prev.checkpoint.RestartCount != next.checkpoint.RestartCount || !prev.checkpoint.LastExitAt.Equal(next.checkpoint.LastExitAt)
	if moved && m.store != nil {
		// The baseline first: should the events below not all be written, a restart
		// goes uncounted, which is better than one counted twice on the next start.
		if err := m.store.SetRestartCheckpoint(next.checkpoint); err != nil {
			return 0, false, false, false // nothing recorded; the next read tries again from the old baseline
		}
	} else if !moved && prev != nil {
		next.checkpoint.SeenAt = prev.checkpoint.SeenAt
	}
	changed = added > 0 || crashed || prev == nil || prev.looping != next.looping
	m.restarts.seen[f.Slug] = &next
	return added, crashed, changed, true
}

// facts is s as the health package reads it.
func (s *restartsSeen) facts() *health.RunFacts {
	return &health.RunFacts{
		ContainerID: s.checkpoint.ContainerID,
		Status:      s.status,
		StartedAt:   s.startedAt,
		Restarts:    append([]time.Time(nil), s.restarts...),
	}
}

// RunFacts returns what the restart watch last read of slug's first copy, or nil
// when it has read nothing since the app started.
func (m *Manager) RunFacts(slug string) *health.RunFacts {
	m.restarts.mu.Lock()
	defer m.restarts.mu.Unlock()
	seen := m.restarts.seen[slug]
	if seen == nil || seen.status == "" {
		return nil
	}
	return seen.facts()
}
