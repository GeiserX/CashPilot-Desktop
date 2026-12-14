package slughold

import (
	"context"
	"time"
)

// The Within forms are how a change the app makes on its own (a tick, a
// status read, a sweep, a recovery, a supervisor) takes a service's lock.
// Every change of the service in every Desktop process waits for that lock,
// and the runtime's calls have no deadline of their own, so such a change
// must not hold it on a call that never returns. Each Within form returns,
// with the token, a context that ends bound after the lock was taken, and
// its release ends that context too. The change runs its calls with that
// context. The bare Lock, TryLock and LockAll stay for changes a person
// starts and waits for; TestEveryLockIsTakenWithinABound keeps the list of
// the places that use them.

// LockWithin is Lock that also returns ctx bounded by bound from the moment
// the lock is taken.
func (l *Locker) LockWithin(ctx context.Context, slug string, bound time.Duration) (context.Context, HeldSlug, func(), error) {
	h, release, err := l.take(ctx, slug, true)
	return within(ctx, h, release, err, bound)
}

// TryLockWithin is TryLock that also returns ctx bounded by bound from the
// moment the lock is taken.
func (l *Locker) TryLockWithin(ctx context.Context, slug string, bound time.Duration) (context.Context, HeldSlug, func(), error) {
	h, release, err := l.take(context.Background(), slug, false)
	return within(ctx, h, release, err, bound)
}

// LockAllWithin is LockAll that also returns ctx bounded by bound from the
// moment the last lock is taken.
func (l *Locker) LockAllWithin(ctx context.Context, slugs []string, bound time.Duration) (context.Context, map[string]HeldSlug, func(), error) {
	held, release, err := l.LockAll(ctx, slugs)
	if err != nil {
		return ctx, held, release, err
	}
	bounded, cancel := context.WithTimeout(ctx, bound)
	return bounded, held, func() { cancel(); release() }, nil
}

func within(ctx context.Context, h HeldSlug, release func(), err error, bound time.Duration) (context.Context, HeldSlug, func(), error) {
	if err != nil {
		return ctx, h, release, err
	}
	bounded, cancel := context.WithTimeout(ctx, bound)
	return bounded, h, func() { cancel(); release() }, nil
}
