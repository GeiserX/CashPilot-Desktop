package runtime

import (
	"context"
	"sync"
)

// ctxMutex is a mutex whose wait ends with a context. The fence's reconcile
// lock is one: a deploy holds it across Docker calls, and a change made under
// a service's lock with a deadline must not wait past that deadline for it.
// The zero value is unlocked.
type ctxMutex struct {
	once sync.Once
	ch   chan struct{}
}

func (m *ctxMutex) sem() chan struct{} {
	m.once.Do(func() { m.ch = make(chan struct{}, 1) })
	return m.ch
}

// Lock waits for the lock with no bound. Only tests use it; the guard in
// slughold/acquire_guard_test.go refuses it in the app.
func (m *ctxMutex) Lock() { m.sem() <- struct{}{} }

// LockCtx takes the lock, or returns ctx's error without it once ctx ends.
func (m *ctxMutex) LockCtx(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case m.sem() <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Unlock lets the lock go. Unlocking an unlocked ctxMutex panics, as it does
// for sync.Mutex.
func (m *ctxMutex) Unlock() {
	select {
	case <-m.sem():
	default:
		panic("runtime: unlock of unlocked ctxMutex")
	}
}
