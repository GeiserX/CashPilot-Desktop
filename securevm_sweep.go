package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// The sweep of host copies (docs/design/secure-linux-vm.md, "Docker itself
// restarts containers"). A host copy can appear between the list Install
// ran and root's first write of install.json. So the first Desktop process
// that reads an install.json of this user with a new install_id lists the
// host copies once more. It removes the ones Desktop made, keeps their
// settings, and records what it did, which the page shows in Changes. It
// names the others and leaves them. The window's status read and the gate
// in the --daemon helper both start it; whichever comes first runs it, and
// a later run finds the record and does nothing. Two processes can still
// run it at once. Then the store adds the second record to the first, so
// the line that says what Desktop removed stays.

// sweepRetry is how long a sweep that failed waits before it runs again.
const sweepRetry = 60 * time.Second

// sweepTimeout bounds one sweep.
const sweepTimeout = 2 * time.Minute

type sweepStore interface {
	RecordSecureVMSweep(store.SecureVMSweep) error
	GetSecureVMSweep(installID string) (store.SecureVMSweep, bool, error)
}

type hostCopySweeper struct {
	list func(context.Context) (allow.Scan, error)
	// removeSlug removes a service Desktop deployed on the engine it
	// resolves, the way the Remove button does: the settings stay.
	removeSlug func(ctx context.Context, slug string) error
	// removeID removes one container on one engine.
	removeID func(ctx context.Context, engine, id string) error
	store    sweepStore
	now      func() time.Time

	mu      sync.Mutex
	running map[string]bool
	lastTry map[string]time.Time
}

func newHostCopySweeper(list func(context.Context) (allow.Scan, error), removeSlug func(context.Context, string) error,
	removeID func(context.Context, string, string) error, st sweepStore) *hostCopySweeper {
	return &hostCopySweeper{list: list, removeSlug: removeSlug, removeID: removeID, store: st, now: time.Now,
		running: map[string]bool{}, lastTry: map[string]time.Time{}}
}

// wireSecureVMSweep sets up the sweep on Linux, once the store and the
// services are there. startCore runs it in every Desktop process, the
// --daemon helper too, so the gate there can start the sweep.
func (a *App) wireSecureVMSweep() {
	if goos() != "linux" || a.store == nil || a.services == nil {
		return
	}
	a.secureVMSweeper = newHostCopySweeper(runtime.ListHostCopies,
		func(ctx context.Context, slug string) error { return a.services.Remove(ctx, slug, false, false) },
		runtime.RemoveHostCopy, a.store)
	runtime.SetSecureVMInstallSeen(a.secureVMSweeper.trigger)
}

// trigger runs the sweep of installID in the background.
func (s *hostCopySweeper) trigger(installID string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), sweepTimeout)
		defer cancel()
		_, _ = s.sweep(ctx, installID)
	}()
}

// seen is the engine's InstallSeen: what the sweep of installID did, as
// lines for Changes, or nothing yet, after it starts the sweep.
func (s *hostCopySweeper) seen(installID string) []string {
	if rec, ok, err := s.store.GetSecureVMSweep(installID); err == nil && ok {
		return sweepLines(rec)
	}
	s.trigger(installID)
	return nil
}

// sweep runs once per install. It reports whether it ran. An error records
// nothing, so a later read runs it again, at most once a minute.
func (s *hostCopySweeper) sweep(ctx context.Context, installID string) (bool, error) {
	if !s.claim(installID) {
		return false, nil
	}
	defer s.release(installID)
	if _, ok, err := s.store.GetSecureVMSweep(installID); err != nil || ok {
		return false, err
	}
	removed, scan, err := s.removeOurs(ctx)
	if err != nil {
		return true, err
	}
	_, others := linuxvm.HostCopyNames(scan)
	return true, s.store.RecordSecureVMSweep(store.SecureVMSweep{InstallID: installID, Removed: removed, Others: others, Skipped: scan.Skipped})
}

// claim takes installID's turn: none runs, and the last try is over a
// minute old.
func (s *hostCopySweeper) claim(installID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if last, ok := s.lastTry[installID]; s.running[installID] || ok && now.Sub(last) < sweepRetry {
		return false
	}
	s.running[installID], s.lastTry[installID] = true, now
	return true
}

func (s *hostCopySweeper) release(installID string) {
	s.mu.Lock()
	delete(s.running, installID)
	s.mu.Unlock()
}

// removeOurs removes every host copy Desktop made, on every engine, and
// keeps their settings. Services on the engine Desktop resolves go the way
// the Remove button takes them, so the dashboard drops them too. A second
// list then finds what is left, and each copy of Desktop's left there is
// removed by ID. It returns the names it removed and the second list,
// whose other copies it never touches.
func (s *hostCopySweeper) removeOurs(ctx context.Context) ([]string, allow.Scan, error) {
	scan, err := s.list(ctx)
	if err != nil {
		return nil, allow.Scan{}, err
	}
	var removed, slugs []string
	for _, c := range scan.Copies {
		if c.Ours {
			removed = append(removed, c.Name)
			if c.Engine == "" {
				slugs = append(slugs, c.Slug)
			}
		}
	}
	slices.Sort(slugs)
	var errs []error
	for _, slug := range slices.Compact(slugs) {
		if err := s.removeSlug(ctx, slug); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", slug, err))
		}
	}
	after, err := s.list(ctx)
	if err != nil {
		return nil, allow.Scan{}, errors.Join(append(errs, err)...)
	}
	left := allow.Scan{Skipped: after.Skipped}
	for _, c := range after.Copies {
		if !c.Ours {
			left.Copies = append(left.Copies, c)
			continue
		}
		if err := s.removeID(ctx, c.Engine, c.ID); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.Name, err))
			continue
		}
		removed = append(removed, c.Name)
	}
	slices.Sort(removed)
	removed = slices.Compact(removed)
	return removed, left, errors.Join(errs...)
}

// sweepLines are the Changes lines of a recorded sweep.
func sweepLines(rec store.SecureVMSweep) []string {
	var out []string
	if len(rec.Removed) > 0 {
		out = append(out, i18n.T("go.linuxvm.sweptOurs", "names", strings.Join(rec.Removed, ", ")))
	}
	if len(rec.Others) > 0 {
		out = append(out, i18n.T("go.linuxvm.sweptOthers", "names", strings.Join(rec.Others, ", ")))
	}
	if len(rec.Skipped) > 0 {
		out = append(out, i18n.T("go.linuxvm.socketsSkipped", "sockets", strings.Join(rec.Skipped, ", ")))
	}
	return out
}

// SecureVMRemoveHostCopies removes the host copies Desktop made of the
// earners the Linux Secure VM runs, and keeps their settings. It is the
// page's offer before the first install. Then it runs Install again, so the
// command shows once nothing is left. It returns the names it removed.
func (a *App) SecureVMRemoveHostCopies() ([]string, error) {
	if a.secureVMSweeper == nil {
		return nil, errors.New(i18n.T("go.securevm.unavailable"))
	}
	removed, _, err := a.secureVMSweeper.removeOurs(a.bg())
	if err != nil {
		return removed, err
	}
	e, err := a.secureVMEngine()
	if err != nil {
		return removed, err
	}
	return removed, e.Install(a.bg(), a.secureVMProgress)
}
