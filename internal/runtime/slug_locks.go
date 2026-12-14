package runtime

import (
	"sync/atomic"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// The provider makes a few changes of its own, outside a call from the
// services: a set-aside recovery at app start (setaside.go), the start or
// restart of a proxied copy's earner whose tunnel is ready (proxied.go
// readProxied) and the start of a fence-gated node behind a fence just applied
// (fence_gated_start.go). Each takes the service's lock, the one every change
// of the service takes in every Desktop process (services.Manager.Locks), and
// reads what it acts on again under it. A change the services make holds that
// lock already when it calls the provider.

// slugLocks is the Locker the provider's own changes take.
type slugLocks struct {
	l atomic.Pointer[slughold.Locker]
}

// get is the Locker set with SetSlugLocks, or one of this process alone when
// none was: a provider no services.Manager owns (a test, a lab) still never
// runs two of its own changes of one service at once.
func (s *slugLocks) get() *slughold.Locker {
	if l := s.l.Load(); l != nil {
		return l
	}
	s.l.CompareAndSwap(nil, slughold.New(""))
	return s.l.Load()
}

// SetSlugLocks makes the provider's own changes take the services' locks of
// l. services.NewManager calls it with its own Locker.
func (p *DockerProvider) SetSlugLocks(l *slughold.Locker) {
	p.fence.slugs.l.Store(l)
}
