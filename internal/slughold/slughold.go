// Package slughold is the lock of one service, and the token that proves its
// holder holds it.
//
// Each service has one lock, its slug's. Whatever changes the service's
// containers, its deployment row or its proxied copies holds it for the whole
// change, the Docker requests included. The lock has two halves. The first is
// a slot of this process. The second is a flock on <dir>/<slug>.lock, which
// every Desktop process on this computer takes too: the window and the
// --daemon helper run the services on one data folder. A flock goes with the
// process that holds it, so a crash never leaves a service locked.
//
// A HeldSlug is the proof. Only a Locker makes one, when it takes the lock,
// and the release ends it. A function that changes a service takes the
// HeldSlug of that service, so a call that does not hold the lock does not
// compile, and Check refuses a token that was released, names another service
// or comes from another Locker.
package slughold

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/filelock"
)

// ErrBusy is a lock another holder keeps now, from TryLock.
var ErrBusy = filelock.ErrBusy

// Busy reports whether err, from TryLock, is only another holder keeping the
// lock now: a caller skips the service and comes back later. Any other
// non-nil error is a lock that failed, which the caller reports.
func Busy(err error) bool { return errors.Is(err, ErrBusy) }

// ErrLock is a lock that cannot be taken: the lock file cannot be made, or
// flock fails for another reason than a holder. The change is refused, never
// made under this process's half alone, since another process would not see
// it.
var ErrLock = errors.New("this service's lock cannot be taken, so the change was not made")

// ErrNotHeld is a change asked for with a token that does not hold its
// service's lock now.
var ErrNotHeld = errors.New("the change does not hold its service's lock")

// HeldSlug proves that its holder holds the lock of one service. The zero
// value holds nothing. Only a Locker makes one.
type HeldSlug struct{ t *token }

type token struct {
	locker   *Locker // nil for a token of MintForTest
	slug     string
	released atomic.Bool
}

// MintForTest is a token of slug that no lock stands behind, for a test that
// calls a change directly: a fake provider, a runtime or store test. It
// panics outside a test binary, so the app can never make one. Verify takes
// it, and Check refuses it, since no Locker made it.
func MintForTest(slug string) HeldSlug {
	if !testing.Testing() {
		panic("slughold.MintForTest is for tests only: a change outside a test takes its service's lock")
	}
	return HeldSlug{&token{slug: slug}}
}

// Slug is the service whose lock h holds, "" for the zero value.
func (h HeldSlug) Slug() string {
	if h.t == nil {
		return ""
	}
	return h.t.slug
}

// Locker takes the locks of the services of one data folder.
type Locker struct {
	dir   string
	mu    sync.Mutex
	slots map[string]chan struct{}
}

// New is a Locker whose lock files go in dir. With dir "" the lock has this
// process's half only: for a process with no data folder, and for tests.
func New(dir string) *Locker {
	return &Locker{dir: dir, slots: map[string]chan struct{}{}}
}

// ForDataDir is the Locker of the services of the data folder dataDir, whose
// lock files are in its locks folder. Every Desktop process on the folder
// takes these.
func ForDataDir(dataDir string) *Locker {
	return New(filepath.Join(dataDir, "locks"))
}

// waited runs when a lock is taken and the caller is about to wait for it.
var waited = func(slug string) {}

// SetWaitedForTest makes f run each time a caller is about to wait for a
// slug's lock another holder keeps, until restore runs.
func SetWaitedForTest(f func(slug string)) (restore func()) {
	prev := waited
	waited = f
	return func() { waited = prev }
}

// Lock takes slug's lock, waiting while another holder keeps it, until ctx
// is done. It returns the token and its release. It fails, holding nothing,
// when ctx ends first or the lock cannot be taken (ErrLock).
func (l *Locker) Lock(ctx context.Context, slug string) (HeldSlug, func(), error) {
	return l.take(ctx, slug, true)
}

// TryLock takes slug's lock only if nobody holds it now: ErrBusy otherwise.
func (l *Locker) TryLock(slug string) (HeldSlug, func(), error) {
	return l.take(context.Background(), slug, false)
}

// LockAll takes the lock of each slug, in sorted order, waiting for each
// until ctx is done, and returns the tokens by slug with one release. Two
// holders of several locks never wait on each other in a circle. A lock it
// cannot take, or a ctx that ends, releases the ones it took and fails.
func (l *Locker) LockAll(ctx context.Context, slugs []string) (map[string]HeldSlug, func(), error) {
	slugs = slices.Compact(slices.Sorted(slices.Values(slugs)))
	held := make(map[string]HeldSlug, len(slugs))
	releases := make([]func(), 0, len(slugs))
	releaseAll := func() {
		for _, release := range slices.Backward(releases) {
			release()
		}
	}
	for _, slug := range slugs {
		h, release, err := l.Lock(ctx, slug)
		if err != nil {
			releaseAll()
			return nil, func() {}, err
		}
		held[slug] = h
		releases = append(releases, release)
	}
	return held, releaseAll, nil
}

// Check is nil when h holds slug's lock now and l made it. Otherwise the
// change is a bug: in a test binary it panics, so the test fails loudly, and
// in the app it returns an ErrNotHeld the change must stop on.
func (l *Locker) Check(h HeldSlug, slug string) error {
	if h.t != nil && h.t.locker != l {
		return refuse(slug, "the lock was taken through another Locker")
	}
	return Verify(h, slug)
}

// Verify is Check for a holder that has no Locker to compare with: the
// runtime and the store, which a Manager calls with its token. It is nil when
// h holds slug's lock now, or is a token of MintForTest for slug. Like Check,
// it panics in a test binary and returns an ErrNotHeld in the app.
func Verify(h HeldSlug, slug string) error {
	switch {
	case h.t == nil:
		return refuse(slug, "no lock was taken")
	case h.t.slug != slug:
		return refuse(slug, fmt.Sprintf("the lock held is %s's", h.t.slug))
	case h.t.released.Load():
		return refuse(slug, "the lock was released")
	}
	return nil
}

// returnRefusals counts the tests that asked, with ReturnRefusalsForTest, for
// a refusal as an error instead of a panic.
var returnRefusals atomic.Int32

// ReturnRefusalsForTest makes Check and Verify return their refusal as an
// error, the way the app gets it, until tb ends. It is for a test of a
// refusal itself: that the change is refused and nothing is written. Every
// other test keeps the panic, so a change that forgets its lock fails loudly.
func ReturnRefusalsForTest(tb testing.TB) {
	tb.Helper()
	returnRefusals.Add(1)
	tb.Cleanup(func() { returnRefusals.Add(-1) })
}

func refuse(slug, why string) error {
	err := fmt.Errorf("%s: %w: %s", slug, ErrNotHeld, why)
	if testing.Testing() && returnRefusals.Load() == 0 {
		panic(err)
	}
	return err
}

func (l *Locker) slot(slug string) chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.slots == nil {
		l.slots = map[string]chan struct{}{}
	}
	s := l.slots[slug]
	if s == nil {
		s = make(chan struct{}, 1)
		l.slots[slug] = s
	}
	return s
}

func (l *Locker) take(ctx context.Context, slug string, wait bool) (HeldSlug, func(), error) {
	if err := ctx.Err(); err != nil {
		return HeldSlug{}, nil, fmt.Errorf("%s: %w", slug, err)
	}
	s := l.slot(slug)
	select {
	case s <- struct{}{}:
	default:
		if !wait {
			return HeldSlug{}, nil, ErrBusy
		}
		waited(slug)
		select {
		case s <- struct{}{}:
		case <-ctx.Done():
			return HeldSlug{}, nil, fmt.Errorf("%s: %w", slug, ctx.Err())
		}
	}
	unlock := func() {}
	if path := l.Path(slug); path != "" {
		u, err := filelock.TryAcquire(path)
		if errors.Is(err, filelock.ErrBusy) {
			if !wait {
				<-s
				return HeldSlug{}, nil, ErrBusy
			}
			waited(slug)
			u, err = filelock.Wait(ctx, path)
		}
		if err != nil {
			<-s
			if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
				return HeldSlug{}, nil, fmt.Errorf("%s: %w", slug, ctxErr)
			}
			return HeldSlug{}, nil, fmt.Errorf("%s: %w: %s: %w", slug, ErrLock, path, err)
		}
		unlock = u
	}
	t := &token{locker: l, slug: slug}
	var once sync.Once
	return HeldSlug{t}, func() {
		once.Do(func() {
			t.released.Store(true)
			unlock()
			<-s
		})
	}, nil
}

// plainSlug is a slug that is a file name as it is on every system.
var plainSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// Path is the file of slug's lock, "" with no folder to put it in. A plain
// slug names its file as it is; any other, and any that starts with "x-", is
// x-<hex of the slug>. So the names of two slugs never meet.
func (l *Locker) Path(slug string) string {
	if l.dir == "" {
		return ""
	}
	name := slug
	if !plainSlug.MatchString(slug) || strings.HasPrefix(slug, "x-") {
		name = "x-" + hex.EncodeToString([]byte(slug))
	}
	return filepath.Join(l.dir, name+".lock")
}
