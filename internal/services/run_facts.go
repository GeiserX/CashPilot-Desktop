package services

import (
	"context"
	"fmt"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/health"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
)

// runFactsLister is a provider that can read its services' first copies' run facts
// (the Docker one, which Podman's Docker-compatible socket goes through too).
type runFactsLister interface {
	RunFacts(ctx context.Context) ([]runtime.RunFacts, error)
}

// RunFacts reads, right now, what every provider's runtime says about the first copy
// of each service, keyed by slug. The caller picks the one its deployment row names:
// two can be listed for an instant, across a redeploy. Nothing is kept between calls
// and nothing is written: the loop status is worked out from this answer alone
// (health.Looping), so two processes reading the same runtime get the same answer and
// can count nothing twice. A provider whose read failed adds nothing, and its services fall back to
// their deployment rows.
func (m *Manager) RunFacts(ctx context.Context) map[string][]health.RunFacts {
	readAt := time.Now()
	out := map[string][]health.RunFacts{}
	read := map[runtime.Provider]bool{}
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
		for _, f := range facts {
			if f.Slug == "" || f.ContainerID == "" {
				continue
			}
			factReadAt := f.ReadAt
			if factReadAt.IsZero() {
				factReadAt = readAt
			}
			out[f.Slug] = append(out[f.Slug], health.RunFacts{
				ContainerID:  f.ContainerID,
				Status:       f.Status,
				RestartCount: f.RestartCount,
				StartedAt:    f.StartedAt,
				FinishedAt:   f.FinishedAt,
				ReadAt:       factReadAt,
			})
		}
	}
	return out
}

// runWindowReader is a provider that can read one run's window of a container's log.
type runWindowReader interface {
	RunWindowLogs(ctx context.Context, containerID string, since, until time.Time, lines int) (string, error)
}

// RunWindowLogs returns what slug's container printed between since and until (see
// runtime.DockerProvider.RunWindowLogs); any other runtime answers with an error, so
// no explanation is given from a log that may mix runs.
func (m *Manager) RunWindowLogs(ctx context.Context, slug, containerID string, since, until time.Time, lines int) (string, error) {
	reader, ok := m.providerForSlug(slug).(runWindowReader)
	if !ok {
		return "", fmt.Errorf("this runtime cannot read one run's window of logs")
	}
	return reader.RunWindowLogs(ctx, containerID, since, until, lines)
}
