package services

import (
	"fmt"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
)

// runtimeRestarts turns the runtime's own restart count into health events.
//
// A container whose app exits (a wrong login, a crash) is started again by the
// runtime's restart policy, never by this app, so no event was written for it, and
// the health score read "100 · 0 restarts · 0 crashes" for a container that had been
// started again ten times in a minute. The runtime counts those restarts itself
// (runtime.ContainerInfo.RestartCount); each refresh writes the new ones as the events
// the native supervisor writes for the same thing: "restarted", and an "exit_error"
// crash when the run ended with a non-zero exit code.
type runtimeRestarts struct {
	mu sync.Mutex
	// since is when the manager began watching. A container made before it keeps the
	// restarts it had at first sight: the run of the app that saw them counted them,
	// and counting them again would add them on every start of the app.
	since time.Time
	seen  map[string]restartsSeen
}

type restartsSeen struct {
	containerID string
	count       int
	startedAt   time.Time
}

// maxRestartEvents bounds the events one refresh writes for one service, so a loop
// that ran for hours while nothing refreshed costs a bounded write. Past it the health
// score is 0 already.
const maxRestartEvents = 100

// noteRestarts records the restarts of info, a service's first copy, that the last
// refresh had not seen. Call it under the service's lock.
func (m *Manager) noteRestarts(info runtime.ContainerInfo) {
	if info.Slug == "" || info.ContainerID == "" {
		return
	}
	m.restarts.mu.Lock()
	if m.restarts.seen == nil {
		m.restarts.seen = map[string]restartsSeen{}
	}
	prev, known := m.restarts.seen[info.Slug]
	m.restarts.seen[info.Slug] = restartsSeen{containerID: info.ContainerID, count: info.RestartCount, startedAt: info.StartedAt}
	since := m.restarts.since
	m.restarts.mu.Unlock()

	var added int
	switch {
	case known && prev.containerID == info.ContainerID && info.RestartCount >= prev.count:
		added = info.RestartCount - prev.count
	case known && prev.containerID == info.ContainerID:
		// The runtime set its count back to 0 (a start by hand); all of it is new.
		added = info.RestartCount
	case info.Created.IsZero() || info.Created.Before(since):
		// First sight of a container older than this watch: its count is the baseline.
	default:
		added = info.RestartCount
	}
	if added <= 0 || m.store == nil {
		return
	}
	added = min(added, maxRestartEvents)
	for range added {
		m.store.RecordEvent(info.Slug, "restarted", fmt.Sprintf("the container runtime started it again after it stopped on its own (exit code %d)", info.ExitCode))
		if info.ExitCode != 0 {
			m.store.RecordEvent(info.Slug, "exit_error", fmt.Sprintf("it stopped on its own with exit code %d", info.ExitCode))
		}
	}
}

// RuntimeRestarts returns how often the runtime has restarted slug's first copy on its
// own and when its current run began, as the last refresh read them; 0 and the zero
// time when it read none.
func (m *Manager) RuntimeRestarts(slug string) (int, time.Time) {
	m.restarts.mu.Lock()
	defer m.restarts.mu.Unlock()
	seen := m.restarts.seen[slug]
	return seen.count, seen.startedAt
}
