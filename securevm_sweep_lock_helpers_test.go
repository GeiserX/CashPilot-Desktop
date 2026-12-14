//go:build !windows

package main

import (
	"context"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/services"
)

// sweepHold makes s take the services' slug locks, as wireSecureVMSweepOn
// does.
func sweepHold(s *hostCopySweeper, m *services.Manager) { s.hold = m.HoldSlugs }

// sweepQueued runs op in the background and returns once op waits for a
// slug's lock, or has returned. done closes when op returns.
func sweepQueued(t *testing.T, op func()) (done <-chan struct{}) {
	t.Helper()
	waiting := make(chan struct{}, 1)
	t.Cleanup(services.SetLockWaitedForTest(func(string) {
		select {
		case waiting <- struct{}{}:
		default:
		}
	}))
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		op()
	}()
	select {
	case <-waiting:
	case <-finished:
	}
	return finished
}

// sweepHoldAround makes s take the services' slug locks, as sweepHold does,
// and runs before once the services are named and before their locks are
// taken, and after once they are, each on the first run only.
func sweepHoldAround(s *hostCopySweeper, m *services.Manager, before, after func()) {
	ran := false
	s.hold = func(ctx context.Context, slugs []string) (context.Context, func(), error) {
		first := !ran
		ran = true
		if first && before != nil {
			before()
		}
		ctx, release, err := m.HoldSlugs(ctx, slugs)
		if first && after != nil && err == nil {
			after()
		}
		return ctx, release, err
	}
}

// sweepOnce is one removeOurs of s with nothing carried.
func sweepOnce(ctx context.Context, s *hostCopySweeper) (sweepRun, error) {
	return s.removeOurs(ctx, nil, nil, nil, nil)
}

// otherProcessHolds takes slugs' locks in m, as a change in another process
// would, runs op under them and lets go.
func otherProcessHolds(ctx context.Context, m *services.Manager, slugs []string, op func()) error {
	_, release, err := m.HoldSlugs(ctx, slugs)
	if err != nil {
		return err
	}
	defer release()
	op()
	return nil
}
