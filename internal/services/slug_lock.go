package services

import (
	"context"
	"errors"
	"log"
	"maps"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// Each service has one lock, its slug's (internal/slughold). Whatever changes
// the service's containers, its deployment row or its proxied copies holds it
// for the whole change, the Docker requests included: a deploy (copy 1,
// copies 2..N and the row), a proxied copy's add, start, stop, removal and
// rollback, the cap's stops and starts, a removal, Stop, Start, Restart, an
// automatic restart, the stop CASHPILOT_PROXIED_ONLY makes (HoldDirect), a
// restore, and each row a refresh writes. So two changes of one service never
// interleave, in this process or in another Desktop process on the same data
// folder, and a change never acts on what another one is about to replace.
//
// The lock is proved, not trusted. Taking it gives a HeldSlug, and every
// function here that changes a service takes the HeldSlug of that service and
// checks it first (Manager.held). The public entry points take the lock, read
// the service again under it, and pass the token on. The runtime's own
// changes (a set-aside recovery, a proxied copy the status read starts, a
// fence-gated node the fence starts) take the same lock through the Locker
// NewManager gives the provider.
//
// One holder takes one slug at a time. Two holders take more:
//   - the Secure VM sweep (HoldSlugs), which takes them in sorted order and
//     waits for each, so two sweeps never wait on each other in a circle;
//   - a refresh, which never waits: it leaves a service whose lock is taken
//     for the next refresh.
//
// A holder of one slug never waits for another slug's lock, so neither of
// them can wait on it in a circle either. Where another lock goes with it, the
// order is: an automatic restart's stop lock (stops.lock), then the slug's
// lock, then the custom services' lock (customMu), the fence's reconcile lock
// and a replacement's lock. A wait for a slug's lock ends with its context.

// HeldSlug proves that its holder holds one service's lock.
type HeldSlug = slughold.HeldSlug

// SetLockWaitedForTest makes f run each time a change is about to wait for a
// slug's lock another holder keeps, until restore runs. For tests outside this
// package.
func SetLockWaitedForTest(f func(slug string)) (restore func()) {
	return slughold.SetWaitedForTest(f)
}

// ErrSlugLock is the error of a change that cannot take its service's lock:
// the lock file cannot be made or flock fails for another reason than a
// holder. The change is refused, never made under this process's half alone,
// since another process would not see it.
var ErrSlugLock = slughold.ErrLock

// Locks is the Locker of this manager's data folder: the one its changes
// take, and the one the runtime's own changes must take too.
func (m *Manager) Locks() *slughold.Locker {
	m.deployLocksMu.Lock()
	defer m.deployLocksMu.Unlock()
	if m.deployLocks == nil {
		m.deployLocks = slughold.New("")
		if m.store != nil && m.store.Dir() != "" {
			m.deployLocks = slughold.ForDataDir(m.store.Dir())
		}
	}
	return m.deployLocks
}

// lockSlug takes slug's lock, waiting while another holder keeps it, until
// ctx ends. It fails, holding nothing, when the lock cannot be taken.
func (m *Manager) lockSlug(ctx context.Context, slug string) (HeldSlug, func(), error) {
	return m.Locks().Lock(ctx, slug)
}

// tryLockSlug takes slug's lock only if nobody holds it now. A lock that
// cannot be taken at all is logged and left as one a holder keeps.
func (m *Manager) tryLockSlug(slug string) (HeldSlug, func(), bool) {
	h, release, err := m.Locks().TryLock(slug)
	if err != nil {
		if !errors.Is(err, slughold.ErrBusy) {
			log.Printf("services: %v", err)
		}
		return h, nil, false // the zero token TryLock gives on a failure
	}
	return h, release, true
}

// autoBound is how long a change the app makes on its own may hold a
// service's lock: two minutes beyond the service's stop grace of
// graceSeconds. Every change of the service in every Desktop process waits
// for that lock, and the runtime's calls have no deadline of their own.
var autoBound = func(graceSeconds int) time.Duration {
	return 2*time.Minute + time.Duration(graceSeconds)*time.Second
}

// lockWithin is lockSlug for a change the app makes on its own (a health
// restart, a start retry): it also returns the context the change runs with,
// which ends autoBound after the lock was taken, and at release.
func (m *Manager) lockWithin(ctx context.Context, slug string) (context.Context, HeldSlug, func(), error) {
	return m.Locks().LockWithin(ctx, slug, autoBound(m.stopTimeout(slug)))
}

// tryLockWithin is tryLockSlug for a change the app makes on its own, with
// the bounded context of lockWithin.
func (m *Manager) tryLockWithin(ctx context.Context, slug string) (context.Context, HeldSlug, func(), bool) {
	hctx, h, release, err := m.Locks().TryLockWithin(ctx, slug, autoBound(m.stopTimeout(slug)))
	if err != nil {
		if !errors.Is(err, slughold.ErrBusy) {
			log.Printf("services: %v", err)
		}
		return ctx, h, nil, false
	}
	return hctx, h, release, true
}

// lockOrTryWithin is lockWithin when wait is set, and tryLockWithin
// otherwise, which fails with errSlugBusy when it does not get the lock.
func (m *Manager) lockOrTryWithin(ctx context.Context, slug string, wait bool) (context.Context, HeldSlug, func(), error) {
	if wait {
		return m.lockWithin(ctx, slug)
	}
	hctx, h, release, ok := m.tryLockWithin(ctx, slug)
	if !ok {
		return ctx, h, nil, errSlugBusy
	}
	return hctx, h, release, nil
}

// errSlugBusy is a lock lockOrTryWithin did not wait for.
var errSlugBusy = errors.New("another change holds this service")

// held is nil when h holds slug's lock now. Every function that changes a
// service calls it first.
func (m *Manager) held(h HeldSlug, slug string) error {
	return m.Locks().Check(h, slug)
}

// heldSlugs is the context key of the tokens a HoldSlugs caller holds.
type heldSlugs struct{ m *Manager }

// HoldSlugs takes the lock of each slug, in sorted order, waiting for each
// until ctx ends, and returns a context that carries the tokens, with the
// release. A removal (RemoveOnEngine) run with that context uses the token it
// carries for its slug and takes no lock of its own. A lock that cannot be
// taken, or a ctx that ends, fails it, holding none.
//
// The context it returns also ends holdSlugsBound after the locks were taken,
// and at release: the sweep that calls it is a change the app makes on its own.
func (m *Manager) HoldSlugs(ctx context.Context, slugs []string) (context.Context, func(), error) {
	hctx, held, release, err := m.Locks().LockAllWithin(ctx, slugs, holdSlugsBound)
	if err != nil {
		return ctx, func() {}, err
	}
	return context.WithValue(hctx, heldSlugs{m}, maps.Clone(held)), release, nil
}

// holdSlugsBound is HoldSlugs' bound: longer than the sweep's own two
// minutes, so the sweep's deadline is the one that ends it.
var holdSlugsBound = 10 * time.Minute

// lockUnlessHeld is lockWithin, or the token ctx carries when this manager's
// caller holds slug already (HoldSlugs).
//
// The sweep, a change the app makes on its own, is its one caller: the
// context it returns is HoldSlugs' bounded one, or lockWithin's.
func (m *Manager) lockUnlessHeld(ctx context.Context, slug string) (context.Context, HeldSlug, func(), error) {
	if held, _ := ctx.Value(heldSlugs{m}).(map[string]HeldSlug); held != nil {
		if h, ok := held[slug]; ok {
			return ctx, h, func() {}, nil
		}
	}
	return m.lockWithin(ctx, slug)
}

// SetUpdateBoundForTest makes DeployUpdate's bound d, until restore runs.
func SetUpdateBoundForTest(d time.Duration) (restore func()) {
	prev := updateBound
	updateBound = func(int, int) time.Duration { return d }
	return func() { updateBound = prev }
}
