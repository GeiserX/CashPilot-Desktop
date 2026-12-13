//go:build !windows

package main

import (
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
