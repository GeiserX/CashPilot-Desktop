package services

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/filelock"
)

// Each service has one lock, its slug's. Whatever changes the service's
// containers or its deployment row holds it for the whole change, the Docker
// requests included: a deploy (copy 1, copies 2..N and the row), a proxied
// copy's add and its rollback, a removal, Stop, Start, Restart, the stop
// CASHPILOT_PROXIED_ONLY makes (HoldDirect), a restore, and each row a
// refresh writes. So two changes of one service never interleave, and a
// change never acts on what another one is about to replace.
//
// The lock has two halves. The first is a mutex of this process. The second
// is a flock on <data folder>/locks/<slug>.lock, which every Desktop process
// on this computer takes too: the window and the --daemon helper both run the
// services on the one data folder (config.AppDataDir). A flock goes with the
// process that holds it, so a crash never leaves a service locked.
//
// One holder takes one slug at a time. Two holders take more:
//   - the Secure VM sweep (HoldSlugs), which takes them in sorted order and
//     waits for each, so two sweeps never wait on each other in a circle;
//   - a refresh (tryLockDeploy), which never waits: it leaves a service whose
//     lock is taken for the next refresh.
//
// The stop CASHPILOT_PROXIED_ONLY makes (HoldDirect) never waits either: it
// leaves a service another change holds to its next pass, so the fence's guard
// that runs after it is never held up.
//
// A holder of one slug never waits for another slug's lock, so neither of
// them can wait on it in a circle either. Where another lock goes with it, the
// order is: an automatic restart's stop lock (stops.lock), then the slug's
// lock, then a proxied copy's lock (copyLock).

// lockWaited runs when a slug's lock is taken and the caller is about to wait
// for it. Tests replace it to see that one change waits for another.
var lockWaited = func(slug string) {}

// SetLockWaitedForTest makes f run each time a change is about to wait for a
// slug's lock another holder keeps, until restore runs. For tests outside this
// package.
func SetLockWaitedForTest(f func(slug string)) (restore func()) {
	prev := lockWaited
	lockWaited = f
	return func() { lockWaited = prev }
}

// ErrSlugLock is the error of a change that cannot take its service's lock:
// the lock file cannot be made or flock fails for another reason than a
// holder. The change is refused, never made under this process's half alone,
// since another process would not see it.
var ErrSlugLock = errors.New("this service's lock cannot be taken, so the change was not made")

// lockDeploy takes slug's lock, waiting for as long as another holder keeps
// it, and returns its release. It fails, holding nothing, when the lock cannot
// be taken.
func (m *Manager) lockDeploy(slug string) (func(), error) {
	return m.lockSlug(context.Background(), slug, true)
}

// tryLockDeploy takes slug's lock only if nobody holds it now. A lock that
// cannot be taken at all is logged and left as one a holder keeps.
func (m *Manager) tryLockDeploy(slug string) (func(), bool) {
	release, err := m.lockSlug(context.Background(), slug, false)
	if err != nil {
		if !errors.Is(err, filelock.ErrBusy) {
			log.Printf("services: %v", err)
		}
		return nil, false
	}
	return release, true
}

// slugMutex is this process's half of a slug's lock: a mutex a waiter can
// stop waiting for when its context ends. It holds one token while locked.
type slugMutex chan struct{}

// lockSlug takes slug's lock. Without wait, a lock another holder keeps is
// filelock.ErrBusy. With wait, it waits until the lock is free or ctx ends,
// and then answers ctx.Err() holding nothing.
func (m *Manager) lockSlug(ctx context.Context, slug string, wait bool) (func(), error) {
	m.deployLocksMu.Lock()
	if m.deployLocks == nil {
		m.deployLocks = map[string]slugMutex{}
	}
	l := m.deployLocks[slug]
	if l == nil {
		l = make(slugMutex, 1)
		m.deployLocks[slug] = l
	}
	m.deployLocksMu.Unlock()
	unlockHere := func() { <-l }
	select {
	case l <- struct{}{}:
	default:
		if !wait {
			return nil, filelock.ErrBusy
		}
		lockWaited(slug)
		select {
		case l <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	path := m.slugLockPath(slug)
	if path == "" {
		return unlockHere, nil
	}
	unlock, err := filelock.TryAcquire(path)
	if errors.Is(err, filelock.ErrBusy) {
		if !wait {
			unlockHere()
			return nil, err
		}
		lockWaited(slug)
		unlock, err = filelock.Wait(ctx, path)
	}
	if err != nil {
		unlockHere()
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return nil, err
		}
		return nil, fmt.Errorf("%s: %w: %s: %w", slug, ErrSlugLock, path, err)
	}
	return func() {
		unlock()
		unlockHere()
	}, nil
}

// plainSlug is a slug that is a file name as it is on every system, and is
// not one of the encoded names (x-<hex>): those are disjoint, so no two slugs
// share a lock file.
var plainSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// slugLockPath is the file of slug's lock, "" with no data folder to put it in.
// A plain slug names its file as it is; any other, and any that starts with
// "x-", is x-<hex of the slug>. So the names of two slugs never meet.
func (m *Manager) slugLockPath(slug string) string {
	if m.store == nil || m.store.Dir() == "" {
		return ""
	}
	name := slug
	if !plainSlug.MatchString(slug) || strings.HasPrefix(slug, "x-") {
		name = "x-" + hex.EncodeToString([]byte(slug))
	}
	return filepath.Join(m.store.Dir(), "locks", name+".lock")
}

// heldSlugs is the context key of the slugs a HoldSlugs caller holds.
type heldSlugs struct{ m *Manager }

// HoldSlugs takes the lock of each slug, in sorted order, waiting for each
// until ctx ends, and returns a context that says this manager holds them,
// with the release. A removal (RemoveOnEngine) run with that context takes no
// lock of a slug in it: its caller holds it already. A lock that cannot be
// taken, or ctx ending first, fails it, holding none.
func (m *Manager) HoldSlugs(ctx context.Context, slugs []string) (context.Context, func(), error) {
	slugs = slices.Compact(slices.Sorted(slices.Values(slugs)))
	releases := make([]func(), 0, len(slugs))
	releaseAll := func() {
		for _, release := range slices.Backward(releases) {
			release()
		}
	}
	for _, slug := range slugs {
		release, err := m.lockSlug(ctx, slug, true)
		if err != nil {
			releaseAll()
			return ctx, func() {}, err
		}
		releases = append(releases, release)
	}
	held := map[string]bool{}
	for _, slug := range slugs {
		held[slug] = true
	}
	return context.WithValue(ctx, heldSlugs{m}, held), releaseAll, nil
}

// lockUnlessHeld is lockDeploy, or nothing when ctx says this manager's
// caller holds slug already (HoldSlugs).
func (m *Manager) lockUnlessHeld(ctx context.Context, slug string) (func(), error) {
	if held, _ := ctx.Value(heldSlugs{m}).(map[string]bool); held[slug] {
		return func() {}, nil
	}
	return m.lockDeploy(slug)
}
