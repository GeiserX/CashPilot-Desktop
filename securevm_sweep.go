package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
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
// a later run finds the finished record and does nothing. Two processes can
// still run it at once. Then the store adds the second record to the first,
// so the line that says what Desktop removed stays. A sweep that fails keeps
// what it removed in a record that is not done, and runs again at most once
// a minute; the retry adds to that record. The slugs whose removal through
// the services it still owes go in the record too, each with the address of
// the engine its copies were last read on, so the other process or a later
// start takes them on, done or not, on that engine only. A run writes only
// the owed slugs whose copies it read: the record keeps the ones it carries
// until a process settles them. A run sends a slug it carries to the
// services only once it claimed the record's entry of it, so a process
// whose view of the record is stale never removes a slug another process
// settled. An entry it settled stays settled in this process when the
// record write fails. Before each removal it reads install.json
// again, and stops without a record once that no longer names this install
// closed: Undo finished, and a host copy made after it is the user's.

// sweepRetry is how long a sweep that failed waits before it runs again.
const sweepRetry = 60 * time.Second

// sweepTimeout bounds one sweep.
const sweepTimeout = 2 * time.Minute

// sweepLease is how long a claim on an owed slug keeps other processes off
// it (store.ClaimSweepOwed). It outlasts a sweep by far: a run that claimed
// a slug ends long before its claim does.
const sweepLease = 10 * time.Minute

// errSweepInstallGone stops a sweep whose install is no longer closed.
var errSweepInstallGone = errors.New("the Secure VM install is no longer the one the sweep started for")

// errSweepEngineMoved is the engine Desktop resolves not being the one a
// slug's copies were last read on, before a removal through the services.
var errSweepEngineMoved = errors.New("the Docker engine changed since the list")

type sweepStore interface {
	RecordSecureVMSweep(store.SecureVMSweep) error
	GetSecureVMSweep(installID string) (store.SecureVMSweep, bool, error)
	ClaimSweepOwed(installID string, o store.SweepOwed, lease string, now time.Time, ttl time.Duration) (store.SweepOwed, bool, error)
}

type hostCopySweeper struct {
	list func(context.Context) (allow.Scan, error)
	// removeSlug removes a service Desktop deployed, the way the Remove
	// button does: the settings stay. engine is the address it is pinned to
	// (services.Manager.RemoveOnEngine): on another engine it fails and
	// touches nothing. "" pins nothing.
	removeSlug func(ctx context.Context, slug, engine string) error
	// removeID removes one container on one engine; addr is the address the
	// list dialled.
	removeID func(ctx context.Context, engine, addr, id string) error
	// resolved is the address of the engine Desktop resolves now
	// (runtime.ResolvedEngine); nil checks nothing.
	resolved func() (string, error)
	// canon names an engine by its address with a unix socket's path after
	// symlinks (runtime.CanonicalEngine), so two names of one socket are one
	// engine; nil keeps the address as it is.
	canon func(string) string
	store sweepStore
	now   func() time.Time
	// closed reports that root's install.json still names installID with
	// the gate closed.
	closed func(installID string) bool

	// lease names this process in its claims on owed slugs.
	lease string

	mu      sync.Mutex
	running map[string]bool
	lastTry map[string]time.Time
	// pending is, by install, what failed runs removed; the slugs whose
	// copies this process read and whose manager removal is still owed, when
	// the record write that carried them failed and no record owes them yet;
	// and the record's entries this process settled when the record write
	// that settles them failed. A record carries its owed slugs for every
	// process until one settles them, so pending keeps none of them as owed,
	// and a run hands none of them back to the record: another process may
	// settle them, and this one must not remove them again. An entry in
	// settled is never sent to the manager again while the record holds it:
	// the next record write settles it. Each goes once a record write that
	// carries it succeeds.
	pending map[string]sweepPending
}

type sweepPending struct {
	removed []string
	owed    []store.SweepOwed
	settled []store.SweepOwed
}

func newHostCopySweeper(list func(context.Context) (allow.Scan, error), removeSlug func(context.Context, string, string) error,
	removeID func(context.Context, string, string, string) error, st sweepStore) *hostCopySweeper {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return &hostCopySweeper{list: list, removeSlug: removeSlug, removeID: removeID, store: st, now: time.Now, lease: hex.EncodeToString(b),
		running: map[string]bool{}, lastTry: map[string]time.Time{}, pending: map[string]sweepPending{}}
}

// wireSecureVMSweep sets up the sweep on Linux, once the store and the
// services are there. startCore runs it in every Desktop process, the
// --daemon helper too, so the gate there can start the sweep.
func (a *App) wireSecureVMSweep() {
	if goos() != "linux" || a.store == nil || a.services == nil {
		return
	}
	a.secureVMSweeper = newHostCopySweeper(runtime.ListHostCopies,
		func(ctx context.Context, slug, engine string) error {
			return a.services.RemoveOnEngine(ctx, slug, engine)
		},
		runtime.RemoveHostCopy, a.store)
	a.secureVMSweeper.resolved = runtime.ResolvedEngine
	a.secureVMSweeper.canon = runtime.CanonicalEngine
	a.secureVMSweeper.closed = func(installID string) bool {
		st := allow.ReadGate(allow.InstallFile, os.Getuid())
		return st.Closed && st.InstallID == installID
	}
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
// lines for Changes, once it finished; until then nothing, after it starts
// the sweep. A finished sweep that still owes a slug runs again too.
func (s *hostCopySweeper) seen(installID string) []string {
	if rec, ok, err := s.store.GetSecureVMSweep(installID); err == nil && ok && rec.Done {
		if len(rec.Owed) > 0 || s.owes(installID) {
			s.trigger(installID)
		}
		return sweepLines(rec)
	}
	s.trigger(installID)
	return nil
}

// owes reports a slug this process still owes the services for installID.
func (s *hostCopySweeper) owes(installID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending[installID].owed) > 0
}

// sweep runs once per install, and again while a slug is owed. It reports
// whether it ran. A run that fails records what it removed and what it
// owes, not done, so a later read runs it again, at most once a minute, and
// that run adds to the record. A run stopped because the install is no
// longer closed records nothing. The record's entries this process settled
// before a record write failed are never carried again while the record
// holds them: the next record write settles them.
func (s *hostCopySweeper) sweep(ctx context.Context, installID string) (bool, error) {
	if !s.claim(installID) {
		return false, nil
	}
	defer s.release(installID)
	prev, ok, err := s.store.GetSecureVMSweep(installID)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	p := s.pending[installID]
	s.mu.Unlock()
	// This process's owed slugs are there only when their record write
	// failed and no record owed them. Once the record owes one, the
	// record's entry is the one that counts.
	read := slices.DeleteFunc(slices.Clone(p.owed), func(o store.SweepOwed) bool { return owesSlug(prev.Owed, o.Slug) })
	// The entries this process settled and could not record, while the
	// record still holds them, are settled: this run never carries them.
	settledBefore := slices.DeleteFunc(slices.Clone(p.settled), func(e store.SweepOwed) bool { return !slices.ContainsFunc(prev.Owed, e.Same) })
	carried := slices.DeleteFunc(slices.Clone(prev.Owed), func(e store.SweepOwed) bool { return slices.ContainsFunc(settledBefore, e.Same) })
	if ok && prev.Done && len(prev.Owed) == 0 && len(read) == 0 {
		return false, nil
	}
	var keep func() bool
	if s.closed != nil {
		keep = func() bool { return s.closed(installID) }
	}
	run, err := s.removeOurs(ctx, keep, installID, carried, read)
	settled := append(settledBefore, run.settled...)
	if errors.Is(err, errSweepInstallGone) {
		p.settled = settled
		s.setPending(installID, p)
		return true, err
	}
	removed := slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(p.removed), run.removed...))))
	if err != nil {
		pend := sweepPending{removed: removed}
		if len(removed) > 0 || len(run.owed) > 0 || len(settled) > 0 || len(run.released) > 0 {
			if werr := s.store.RecordSecureVMSweep(store.SecureVMSweep{InstallID: installID, Removed: removed,
				Owed: run.owed, Settled: settled, Released: run.released}); werr != nil {
				// The record keeps a slug it already owes until a process
				// settles it, so only the others stay here.
				pend.owed = slices.DeleteFunc(slices.Clone(run.owed), func(o store.SweepOwed) bool { return owesSlug(prev.Owed, o.Slug) })
				pend.settled = settled
				err = errors.Join(err, werr)
			}
		}
		s.setPending(installID, pend)
		return true, err
	}
	rec := store.SecureVMSweep{InstallID: installID, Removed: removed, Others: linuxvm.OtherCopyCommands(run.left),
		Skipped: run.left.Skipped, Done: true, Settled: settled, Released: run.released}
	if err := s.store.RecordSecureVMSweep(rec); err != nil {
		s.setPending(installID, sweepPending{removed: removed, settled: settled})
		return true, err
	}
	s.mu.Lock()
	delete(s.pending, installID)
	s.mu.Unlock()
	return true, nil
}

// engine is addr as canon names it.
func (s *hostCopySweeper) engine(addr string) string {
	if s.canon == nil {
		return addr
	}
	return s.canon(addr)
}

// owesSlug reports that owed holds slug.
func owesSlug(owed []store.SweepOwed, slug string) bool {
	return slices.ContainsFunc(owed, func(o store.SweepOwed) bool { return o.Slug == slug })
}

func (s *hostCopySweeper) setPending(installID string, p sweepPending) {
	s.mu.Lock()
	s.pending[installID] = p
	s.mu.Unlock()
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

// sweepRun is what removeOurs did: the names it removed; the slugs whose
// copies this process read, this run or in a run whose record write failed,
// and whose manager removal is still owed, with the address of the engine
// their copies were last read on; the record's entries whose manager
// removal it finished; the entries it claimed and did not settle, which its
// record gives back; and the second list without Desktop's copies. A slug
// it only carried from the record is never in owed: the record keeps it
// until a process settles it, and a write that named it again would bring
// it back after another process settled it.
type sweepRun struct {
	removed  []string
	owed     []store.SweepOwed
	settled  []store.SweepOwed
	released []store.SweepOwed
	left     allow.Scan
}

// removeOurs removes every host copy Desktop made, on every engine, and
// keeps their settings. Services on the engine Desktop resolves go the way
// the Remove button takes them, so the dashboard drops them too. carried
// and read are slugs an earlier run still owes that removal, with the
// address of the engine their copies were last read on: carried are the
// record of installID's entries, read are the ones this process read and no
// record owes yet. A slug whose copies the first list reads on the resolved
// engine takes that list's address, as canon names it, and counts as read.
// Engines compare as canon names them, so two names of one socket are one
// engine. run.owed holds only the read slugs still owed. A slug only
// carried goes to the manager only once this run claimed its entry in the
// record (store.ClaimSweepOwed): an entry another process settled, wrote
// again or holds since the record was read is not this run's, and the slug
// leaves this run untouched. A slug it read claims the record's entry too,
// when there is one, and goes either way. The manager resolves the engine again, and a
// "no such container" there clears the row, so a slug with an address goes
// to it only pinned to that address: not while the engine Desktop resolves
// is another one, and the manager itself fails without touching anything
// once it resolves another one. The slug then stays owed with its address.
// A slug whose address is not known goes to the manager unpinned. A second
// list then finds what is left, and each copy of Desktop's left there is
// removed by ID. A slug whose manager removal failed is tried again once
// its copy went by ID, so its deployment row goes too. When the second list
// read the slug's engine and no copy of Desktop's of it is left there, that
// retry goes to the engine Desktop resolves now, pinned to it: the first
// engine holds nothing to come back. A slug whose retry there fails stays
// owed with the address it had. A name counts as removed only once its
// removal succeeded. The second list's other copies are never touched.
// keep, when set, runs before each removal: once it says no, removeOurs
// stops at once with errSweepInstallGone.
func (s *hostCopySweeper) removeOurs(ctx context.Context, keep func() bool, installID string, carried, read []store.SweepOwed) (sweepRun, error) {
	var run sweepRun
	// todo is each slug still owed, with its address; fresh are the slugs
	// whose copies this process read; entry is the record's entry of each
	// carried slug, as read, and claimed the ones this run claimed.
	todo, fresh := map[string]string{}, map[string]bool{}
	entry, claimed := map[string]store.SweepOwed{}, map[string]store.SweepOwed{}
	for _, o := range carried {
		todo[o.Slug], entry[o.Slug] = o.Addr, o
	}
	for _, o := range read {
		todo[o.Slug], fresh[o.Slug] = o.Addr, true
	}
	// owing is what run.owed holds: the read slugs still owed.
	owing := func() []store.SweepOwed {
		var out []store.SweepOwed
		for _, slug := range slices.Sorted(maps.Keys(todo)) {
			if fresh[slug] {
				out = append(out, store.SweepOwed{Slug: slug, Addr: todo[slug]})
			}
		}
		return out
	}
	// finish ends the run with err: what it owes, and the claims it did
	// not settle, which it gives back.
	finish := func(err error) (sweepRun, error) {
		run.owed = owing()
		for _, slug := range slices.Sorted(maps.Keys(claimed)) {
			if _, owed := todo[slug]; owed {
				run.released = append(run.released, claimed[slug])
			}
		}
		return run, err
	}
	gone := func() bool { return keep != nil && !keep() }
	scan, err := s.list(ctx)
	if err != nil {
		return finish(err)
	}
	names := map[string][]string{}
	for _, c := range scan.Copies {
		if c.Ours && c.Engine == "" {
			names[c.Slug] = append(names[c.Slug], c.Name)
			todo[c.Slug], fresh[c.Slug] = s.engine(c.Addr), true
		}
	}
	// pinned fails when the engine Desktop resolves is not addr.
	pinned := func(addr string) error {
		if s.resolved == nil || addr == "" {
			return nil
		}
		now, err := s.resolved()
		if err != nil {
			return err
		}
		if s.engine(now) != s.engine(addr) {
			return fmt.Errorf("%s: %w", addr, errSweepEngineMoved)
		}
		return nil
	}
	var errs []error
	slugErrs := map[string]error{}
	// claim claims the record's entry of a slug, once per run, and reports
	// whether the slug is this run's to remove. A carried slug whose entry
	// another process settled, wrote again or holds is not this run's any
	// more: it leaves todo. A slug this process read is its to remove
	// either way; its claim only keeps other processes off the entry while
	// this run removes it.
	claim := func(slug string) (bool, error) {
		o, has := entry[slug]
		if _, done := claimed[slug]; done || !has {
			return true, nil
		}
		c, ok, err := s.store.ClaimSweepOwed(installID, o, s.lease, s.now(), sweepLease)
		switch {
		case ok:
			claimed[slug] = c
			return true, nil
		case fresh[slug]:
			return true, nil
		case err == nil:
			delete(todo, slug)
		}
		return false, err
	}
	// removeSlug sends slug to the manager pinned to addr, a carried slug
	// only once this run claimed it. Only a removal that succeeds ends the
	// slug's entry in todo: one that fails leaves the address it had there.
	removeSlug := func(slug, addr string) error {
		if gone() {
			return errSweepInstallGone
		}
		err := pinned(addr)
		if err == nil {
			var ours bool
			if ours, err = claim(slug); err == nil && !ours {
				delete(slugErrs, slug)
				return nil
			}
		}
		if err == nil {
			err = s.removeSlug(ctx, slug, addr)
		}
		if err != nil {
			slugErrs[slug] = fmt.Errorf("%s: %w", slug, err)
			return nil
		}
		delete(slugErrs, slug)
		delete(todo, slug)
		if c, ok := claimed[slug]; ok {
			run.settled = append(run.settled, c)
		} else if e, ok := entry[slug]; ok {
			run.settled = append(run.settled, e)
		}
		run.removed = append(run.removed, names[slug]...)
		return nil
	}
	for _, slug := range slices.Sorted(maps.Keys(todo)) {
		if err := removeSlug(slug, todo[slug]); err != nil {
			return finish(err)
		}
	}
	after, err := s.list(ctx)
	if err != nil {
		return finish(errors.Join(append(append(orderedErrs(slugErrs), errs...), err)...))
	}
	run.left = allow.Scan{Skipped: after.Skipped, Read: after.Read}
	stays := map[string]bool{}
	// kept are slug and engine of each copy of Desktop's still there, and
	// listed the engines the second list read, each as canon names it.
	type at struct{ slug, addr string }
	kept, listed := map[at]bool{}, map[string]bool{}
	for _, addr := range after.Read {
		listed[s.engine(addr)] = true
	}
	for _, c := range after.Copies {
		if !c.Ours {
			run.left.Copies = append(run.left.Copies, c)
			continue
		}
		if gone() {
			return finish(errSweepInstallGone)
		}
		if err := s.removeID(ctx, c.Engine, c.Addr, c.ID); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.Name, err))
			kept[at{c.Slug, s.engine(c.Addr)}] = true
			if c.Engine == "" {
				stays[c.Slug] = true
			}
			continue
		}
		run.removed = append(run.removed, c.Name)
	}
	// A slug owed on an engine the second list read, with no copy of
	// Desktop's left there, goes to the engine Desktop resolves now: its
	// copies on the first engine are gone, so a "no such container" on the
	// resolved one is the answer. An engine no list read keeps the slug.
	// Only that one attempt goes there: when it fails, the slug stays owed
	// on the engine its copies were last read on, since no list read a copy
	// of it on the resolved one.
	retry := maps.Clone(todo)
	if s.resolved != nil {
		if now, err := s.resolved(); err == nil {
			for slug := range slugErrs {
				addr, now := s.engine(todo[slug]), s.engine(now)
				if addr != "" && addr != now && listed[addr] && !kept[at{slug, addr}] {
					retry[slug] = now
				}
			}
		}
	}
	for _, slug := range slices.Sorted(maps.Keys(slugErrs)) {
		if stays[slug] {
			continue
		}
		if err := removeSlug(slug, retry[slug]); err != nil {
			return finish(err)
		}
	}
	slices.Sort(run.removed)
	run.removed = slices.Compact(run.removed)
	return finish(errors.Join(append(orderedErrs(slugErrs), errs...)...))
}

// orderedErrs are the manager's errors by slug, in slug order.
func orderedErrs(m map[string]error) []error {
	var out []error
	for _, slug := range slices.Sorted(maps.Keys(m)) {
		out = append(out, m[slug])
	}
	return out
}

// sweepLines are the Changes lines of a recorded sweep.
func sweepLines(rec store.SecureVMSweep) []string {
	var out []string
	if len(rec.Removed) > 0 {
		out = append(out, i18n.T("go.linuxvm.sweptOurs", "names", strings.Join(rec.Removed, ", ")))
	}
	if len(rec.Others) > 0 {
		out = append(out, i18n.T("go.linuxvm.sweptOthers", "commands", strings.Join(rec.Others, "; ")))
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
	run, err := a.secureVMSweeper.removeOurs(a.bg(), nil, "", nil, nil)
	removed := run.removed
	if err != nil {
		return removed, err
	}
	e, err := a.secureVMEngine()
	if err != nil {
		return removed, err
	}
	return removed, e.Install(a.bg(), a.secureVMProgress)
}
