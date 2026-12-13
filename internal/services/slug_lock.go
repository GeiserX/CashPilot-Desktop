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
	"sync"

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
var ErrSlugLock = errors.New("the lock CashPilot takes to change this service cannot be taken")

// lockDeploy takes slug's lock, waiting for as long as another holder keeps
// it, and returns its release. It fails, holding nothing, when the lock cannot
// be taken.
func (m *Manager) lockDeploy(slug string) (func(), error) {
	return m.lockSlug(slug, true)
}

// tryLockDeploy takes slug's lock only if nobody holds it now. A lock that
// cannot be taken at all is logged and left as one a holder keeps.
func (m *Manager) tryLockDeploy(slug string) (func(), bool) {
	release, err := m.lockSlug(slug, false)
	if err != nil {
		if !errors.Is(err, filelock.ErrBusy) {
			log.Printf("services: %v", err)
		}
		return nil, false
	}
	return release, true
}

// lockSlug takes slug's lock. Without wait, a lock another holder keeps is
// filelock.ErrBusy.
func (m *Manager) lockSlug(slug string, wait bool) (func(), error) {
	m.deployLocksMu.Lock()
	if m.deployLocks == nil {
		m.deployLocks = map[string]*sync.Mutex{}
	}
	l := m.deployLocks[slug]
	if l == nil {
		l = &sync.Mutex{}
		m.deployLocks[slug] = l
	}
	m.deployLocksMu.Unlock()
	if !l.TryLock() {
		if !wait {
			return nil, filelock.ErrBusy
		}
		lockWaited(slug)
		l.Lock()
	}
	path := m.slugLockPath(slug)
	if path == "" {
		return l.Unlock, nil
	}
	unlock, err := filelock.TryAcquire(path)
	if errors.Is(err, filelock.ErrBusy) {
		if !wait {
			l.Unlock()
			return nil, err
		}
		lockWaited(slug)
		unlock, err = filelock.Wait(context.Background(), path)
	}
	if err != nil {
		l.Unlock()
		return nil, fmt.Errorf("%s: %w: %s: %w", slug, ErrSlugLock, path, err)
	}
	return func() {
		unlock()
		l.Unlock()
	}, nil
}

// plainSlug is a slug that is a file name as it is on every system.
var plainSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// slugLockPath is the file of slug's lock, "" with no data folder to put it in.
func (m *Manager) slugLockPath(slug string) string {
	if m.store == nil || m.store.Dir() == "" {
		return ""
	}
	name := slug
	if !plainSlug.MatchString(slug) {
		name = "x-" + hex.EncodeToString([]byte(slug))
	}
	return filepath.Join(m.store.Dir(), "locks", name+".lock")
}

// heldSlugs is the context key of the slugs a HoldSlugs caller holds.
type heldSlugs struct{ m *Manager }

// HoldSlugs takes the lock of each slug, in sorted order, waiting for each,
// and returns a context that says this manager holds them, with the release.
// A removal (RemoveOnEngine) run with that context takes no lock of a slug in
// it: its caller holds it already. A lock that cannot be taken fails it,
// holding none.
func (m *Manager) HoldSlugs(ctx context.Context, slugs []string) (context.Context, func(), error) {
	slugs = slices.Compact(slices.Sorted(slices.Values(slugs)))
	releases := make([]func(), 0, len(slugs))
	releaseAll := func() {
		for _, release := range slices.Backward(releases) {
			release()
		}
	}
	for _, slug := range slugs {
		release, err := m.lockDeploy(slug)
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
