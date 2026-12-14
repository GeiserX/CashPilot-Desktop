package main

import (
	"context"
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
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// The sweep of host copies (docs/design/secure-linux-vm.md, "Docker itself
// restarts containers"). A host copy can appear between the list Install
// ran and root's first write of install.json. So the first Desktop process
// that reads an install.json of this user with a new install_id lists the
// host copies once more. It removes the ones Desktop made, keeps their
// settings, and records what it did, which the page shows in Changes. It
// names the others and leaves them. The window's status read, the gate in
// the --daemon helper, and each process's watch of install.json at start
// and each minute all start it; whichever comes first runs it, and a later
// run finds the finished record and does nothing. Two processes can still
// run it at once. Then the store adds the second record to the first, so
// the line that says what Desktop removed stays. A sweep that fails keeps
// what it removed in a record that is not done. The process that ran it
// reads the record again each minute until install.json names another
// install, no closed gate of this user, or this install in a phase other
// than installing and ready (a read that fails stops the removals, not the
// loop), and runs the sweep while the record is not done or owes an entry.
//
// A removal through the services that is still owed goes in the record as an
// entry: the slug, the engine its copies were last read on (its address,
// the socket file the list read there and the ID the engine gave on that
// list's connection, allow.EngineRef), and the generation
// of the deployment row the sweep read with them. Any process takes it on,
// done or not. The services remove that row only
// (services.Manager.RemoveOnEngine): a row another process removed, or
// deployed again, since the entry was read answers
// services.ErrDeploymentSuperseded and is left as it is. The entry then
// settles once the second list of the same run read its engine and found no
// copy of Desktop's of its slug there, and stays owed until then. So an
// entry a process replays from its memory or from a record it read before
// another process settled it never removes what the user deployed since.
// A run holds the lock of each service it may touch, in every Desktop
// process, from before its first list to its end (services.Manager.HoldSlugs),
// so a deploy, removal or refresh of one of them waits for the run.
// After its first list and before each removal the sweep reads install.json
// again, and stops once that no longer names this install closed in phase
// installing or ready: Undo started, another install is there, or no gate of
// this user is closed. The gate stays closed while Undo runs, but a second
// Undo writes phase removing under the same install_id, and a host copy made
// after the first one is the user's. Its record then says what it removed,
// settled and still owes, never done. A legacy entry, from before the
// generation, names no row: it goes to the services as the Remove button
// does.

// sweepRetry is how long a sweep that failed waits before it runs again.
const sweepRetry = 60 * time.Second

// sweepTimeout bounds one sweep.
const sweepTimeout = 2 * time.Minute

// errSweepInstallGone stops a sweep whose install is no longer closed.
var errSweepInstallGone = errors.New("the Secure VM install is no longer the one the sweep started for")

// errSweepEngineMoved is the engine Desktop resolves not being the one an
// entry's copies were last read on, before a removal through the services.
var errSweepEngineMoved = errors.New("the Docker engine changed since the list")

// errSweepCopyLate is a copy of Desktop's of a slug whose lock the run does
// not hold: it was made after the run took its locks, and the next run takes it.
var errSweepCopyLate = errors.New("deployed while the sweep ran; the next run removes it")

type sweepStore interface {
	RecordSecureVMSweep(store.SecureVMSweep) error
	OweSecureVMSweep(installID string, owed []store.SweepOwed) error
	GetSecureVMSweep(installID string) (store.SecureVMSweep, bool, error)
	GetDeployment(slug string) (store.Deployment, bool, error)
}

type hostCopySweeper struct {
	list func(context.Context) (allow.Scan, error)
	// removeSlug removes a service Desktop deployed, the way the Remove
	// button does: the settings stay. It takes only the row of generation
	// gen, and answers services.ErrDeploymentSuperseded when there is none.
	// ref is the engine it runs on: the manager opens one session on the
	// engine Desktop resolves, pinned to ref, and on another engine it fails
	// and touches nothing. A ref with no address pins nothing
	// (services.Manager.RemoveOnEngine).
	removeSlug func(ctx context.Context, slug string, ref allow.EngineRef, gen string) error
	// hold takes the lock of each slug, in sorted order, and returns the
	// context removeSlug runs with while the run holds them, and the release
	// (services.Manager.HoldSlugs). A lock it cannot take fails it, holding
	// none. nil takes no lock.
	hold func(ctx context.Context, slugs []string) (context.Context, func(), error)
	// removeID removes one copy the list read, by its ID, on a session
	// pinned to the engine the list read it on (runtime.RemoveHostCopy).
	removeID func(ctx context.Context, c allow.HostCopy) error
	// resolved is the address of the engine Desktop resolves now
	// (runtime.ResolvedEngine); nil checks nothing.
	resolved func() (string, error)
	// canon names the address Desktop resolves now as a list names it: a
	// unix socket's path after symlinks (runtime.CanonicalEngine). nil keeps
	// the address as it is.
	canon func(string) string
	store sweepStore
	now   func() time.Time
	// gate is what root's install.json says of installID now.
	gate func(installID string) sweepGate
	// pause waits between two runs of the loop, and reports false to end it.
	pause func() bool
	// install is the install_id that install.json names with the gate closed
	// for this user, "" for none.
	install func() string

	mu      sync.Mutex
	running map[string]bool
	looping map[string]bool
	lastTry map[string]time.Time
	// pending is, by install, what runs whose record write failed removed
	// and still owe. It goes once a record write that carries it succeeds.
	pending map[string]sweepPending
}

type sweepPending struct {
	removed []string
	owed    []store.SweepOwed
	late    []string
}

func newHostCopySweeper(list func(context.Context) (allow.Scan, error), removeSlug func(context.Context, string, allow.EngineRef, string) error,
	removeID func(context.Context, allow.HostCopy) error, st sweepStore) *hostCopySweeper {
	return &hostCopySweeper{list: list, removeSlug: removeSlug, removeID: removeID, store: st, now: time.Now,
		pause:   func() bool { time.Sleep(sweepRetry); return true },
		running: map[string]bool{}, looping: map[string]bool{}, lastTry: map[string]time.Time{}, pending: map[string]sweepPending{}}
}

// wireSecureVMSweep sets up the sweep on Linux, once the store and the
// services are there. startCore runs it in every Desktop process, the
// --daemon helper too. The gate there can start the sweep, and so can a
// watch of install.json at start and each minute until ctx ends.
func (a *App) wireSecureVMSweep(ctx context.Context) {
	a.wireSecureVMSweepOn(ctx, goos(), allow.InstallFile)
}

// wireSecureVMSweepOn is wireSecureVMSweep on the OS named goOS, over the
// install.json at path.
func (a *App) wireSecureVMSweepOn(ctx context.Context, goOS, path string) {
	if goOS != "linux" || a.store == nil || a.services == nil {
		return
	}
	s := newHostCopySweeper(runtime.ListHostCopies, a.services.RemoveOnEngine, runtime.RemoveHostCopy, a.store)
	s.hold = a.services.HoldSlugs
	s.resolved = runtime.ResolvedEngine
	s.canon = runtime.CanonicalEngine
	a.startSecureVMSweep(s, path, func() bool {
		select {
		case <-time.After(sweepRetry):
			return true
		case <-ctx.Done():
			return false
		}
	})
}

// startSecureVMSweep makes s this process's sweeper over the install.json
// at path: the gate's first read of an install starts its sweep, and so
// does a watch of path now and after each wait, until wait reports false.
func (a *App) startSecureVMSweep(s *hostCopySweeper, path string, wait func() bool) {
	s.gate = func(installID string) sweepGate {
		return readSweepGate(allow.ReadGate(path, os.Getuid()), installID)
	}
	s.install = func() string {
		return sweepInstall(allow.ReadGate(path, os.Getuid()))
	}
	a.secureVMSweeper = s
	runtime.SetSecureVMInstallSeen(s.trigger)
	go s.watch(wait)
}

// sweepGate is what install.json says of the install a sweep runs for.
type sweepGate int

const (
	// sweepGateUnread is a read that failed, or a closed gate that names no
	// install or no owner of this user: no removal runs, and the loop goes
	// on.
	sweepGateUnread sweepGate = iota
	// sweepGateClosed names this install with the gate closed, in phase
	// installing or ready.
	sweepGateClosed
	// sweepGateOver names another install, no closed gate of this user, or
	// this install in any other phase: removing, removed, or one the sweep
	// does not know. The loop ends.
	sweepGateOver
)

// readSweepGate is what st says of installID. Only the phases installing and
// ready read as closed: once Undo starts, the gate still refuses host starts,
// but a host copy is no longer the sweep's to take. A second Undo writes
// phase removing under the same install_id, and a host copy the user
// deployed after the first one is the user's. A closed gate whose
// install.json names no owner_uid of this user is unread: the file cannot be
// trusted, so no removal runs and no watch starts a sweep.
func readSweepGate(st allow.GateState, installID string) sweepGate {
	switch {
	case !st.Closed:
		return sweepGateOver
	case !st.Owned:
		return sweepGateUnread
	case st.InstallID == "":
		return sweepGateUnread
	case st.InstallID != installID:
		return sweepGateOver
	case st.Phase == linuxvm.PhaseInstalling || st.Phase == linuxvm.PhaseReady:
		return sweepGateClosed
	}
	return sweepGateOver
}

// sweepInstall is the install whose sweep the watch starts: the one st names
// closed for the sweep, "" for none.
func sweepInstall(st allow.GateState) string {
	if readSweepGate(st, st.InstallID) == sweepGateClosed {
		return st.InstallID
	}
	return ""
}

// trigger starts the loop of installID's sweep in the background, unless
// this process runs it already. The loop runs the sweep, and again each
// minute for as long as install.json does not read as over for this
// install. A run whose record is done and owes nothing reads the record and
// stops there. So the --daemon helper finishes an entry another process
// writes later, with no window open.
func (s *hostCopySweeper) trigger(installID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.looping[installID] {
		return
	}
	s.looping[installID] = true
	go s.loop(installID)
}

// watch reads install.json now and again after each wait, and starts the
// loop of the install it names closed in phase installing or ready (trigger
// ignores one already looping).
// It ends when wait reports false. So a process that sends no gated request,
// such as a --daemon helper started at login or after an update, still
// sweeps.
func (s *hostCopySweeper) watch(wait func() bool) {
	for {
		if id := s.install(); id != "" {
			s.trigger(id)
		}
		if !wait() {
			return
		}
	}
}

func (s *hostCopySweeper) loop(installID string) {
	defer func() {
		s.mu.Lock()
		delete(s.looping, installID)
		s.mu.Unlock()
	}()
	for {
		ctx, cancel := context.WithTimeout(context.Background(), sweepTimeout)
		_, _ = s.sweep(ctx, installID)
		cancel()
		if s.gate != nil && s.gate(installID) == sweepGateOver || !s.pause() {
			return
		}
	}
}

// seen is the engine's InstallSeen: what the sweep of installID did, as
// lines for Changes, once it finished; until then nothing, after it starts
// the sweep. A finished sweep whose record still owes an entry runs again
// too.
func (s *hostCopySweeper) seen(installID string) []string {
	rec, ok, err := s.store.GetSecureVMSweep(installID)
	if err != nil || !ok || !rec.Done || len(rec.Owed) > 0 || len(rec.Late) > 0 {
		s.trigger(installID)
	}
	if err == nil && ok && rec.Done {
		return sweepLines(rec)
	}
	return nil
}

// sweep runs once per install, and again while an entry is owed. It reports
// whether it ran. A run that fails records what it removed and still owes,
// not done, so a later run takes it on, and that run adds to the record. A
// run stopped because the install is no longer closed records the same, and
// never as done. A record write that fails leaves what it carried to this
// process's next run.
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
	carried := append(slices.Clone(prev.Owed), p.owed...)
	// late are the services an earlier run left a copy of: a run that ended
	// done still runs again for them.
	late := slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(prev.Late), p.late...))))
	if ok && prev.Done && len(carried) == 0 && len(p.removed) == 0 && len(late) == 0 {
		return false, nil
	}
	var keep func() bool
	if s.gate != nil {
		keep = func() bool { return s.gate(installID) == sweepGateClosed }
	}
	ahead := func(owed []store.SweepOwed) error { return s.store.OweSecureVMSweep(installID, owed) }
	run, err := s.removeOurs(ctx, keep, ahead, carried, late)
	removed := slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(p.removed), run.removed...))))
	// The services this process still has to write as late: the ones it
	// carried that the run did not clear, and the ones the run left.
	stillLate := slices.Compact(slices.Sorted(slices.Values(append(slices.DeleteFunc(slices.Clone(p.late), func(slug string) bool {
		return slices.Contains(run.cleared, slug)
	}), run.late...))))
	rec := store.SecureVMSweep{InstallID: installID, Removed: removed, Owed: run.owed, Settled: run.settled, Late: stillLate, Cleared: run.cleared}
	if err == nil {
		rec.Others, rec.Skipped, rec.Done = linuxvm.OtherCopyCommands(run.left), run.left.Skipped, true
	}
	if rec.Done || len(removed) > 0 || len(run.owed) > 0 || len(run.settled) > 0 || len(stillLate) > 0 || len(run.cleared) > 0 {
		if werr := s.store.RecordSecureVMSweep(rec); werr != nil {
			s.mu.Lock()
			s.pending[installID] = sweepPending{removed: removed, owed: run.owed, late: stillLate}
			s.mu.Unlock()
			return true, errors.Join(err, werr)
		}
	}
	s.mu.Lock()
	delete(s.pending, installID)
	s.mu.Unlock()
	return true, err
}

// engine is addr as canon names it. Only the address Desktop resolves now
// goes through it: an engine the list read keeps the ref it read.
func (s *hostCopySweeper) engine(addr string) string {
	if s.canon == nil {
		return addr
	}
	return s.canon(addr)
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

// sweepRun is what removeOurs did: the names it removed, the entries it
// settled, the entries it still owes, the second list without Desktop's
// copies, the services it left a copy of Desktop's of (late), and the late
// services it was given that it held and left none of (cleared).
type sweepRun struct {
	removed []string
	settled []store.SweepOwed
	owed    []store.SweepOwed
	left    allow.Scan
	late    []string
	cleared []string
}

// removeOurs removes every host copy Desktop made, on every engine, and
// keeps their settings. Services on the engine Desktop resolves go the way
// the Remove button does, so the dashboard drops them too.
//
// Its entries are the ones carried, which a record or this process still
// owes, and one for each slug whose copies the first list reads on the
// resolved engine, with the engine as that list read it and the generation
// of the slug's deployment row as the store holds it then, when the row's
// container is one of those copies. A slug with no row, or whose row names
// a container the list did not read there, has no entry: its copies go by
// ID below and its row stays, so one the second list does not read, as on
// an engine no list reads once the resolved engine moved, stays. The sweep covers the engines Desktop lists: an entry owed on an
// engine no list reads stays owed until one does. Each entry goes to the
// manager (removeSlug), pinned to its engine, and only while the engine
// Desktop resolves is at that address: the manager opens one session there
// (runtime.OpenEngine), which refuses another engine, and a "no such
// container" on that session clears the row. An entry without an address
// goes unpinned. An entry settles when the manager removes its row. One the
// manager answers is gone or replaced (services.ErrDeploymentSuperseded)
// settles only once the second list read its engine and found no copy of
// Desktop's of its slug there: its copy may still run until then. The
// manager is not asked again in that run. One the sweep cannot send to its
// engine stays owed on it when the store holds no row of its generation, and
// that is no failure: only a list that reads its engine shows its copies
// gone. One that fails stays owed on its engine. When the manager removes
// an entry's row, the row's container counts as removed if the first list
// read it on that engine, and the slug's other copies the first list read
// there count once the second list reads that engine without them.
//
// A second list then finds what is left, and each copy of Desktop's there
// goes by ID. A copy on the resolved engine gets an entry from its row as it
// is then, before it goes, when the row's container is one of the slug's
// copies that list read there, unless that entry, with the row's
// generation, is already owed there. An entry still owed is tried again after that, so its
// deployment row goes too, unless a copy of its slug on the resolved engine
// stayed, or a copy of Desktop's of its slug stayed on the engine the retry
// would go to. When the second list read the entry's engine and no copy of
// Desktop's of the slug is left there, that retry goes to the engine Desktop
// resolves now, pinned to it as the second list read it: the first engine
// holds nothing to come back. When the second list did not read the engine
// Desktop resolves now, the retry stays on the entry's engine. An entry
// whose retry fails stays owed on the engine it had. A name counts as
// removed only once its removal succeeded. The second list's other copies
// are never touched. Engines compare as the lists read them
// (allow.EngineRef.Same): the address of the socket after symlinks at the
// time of the list, and the ID the engine gave there, or, when neither read
// has an ID, the socket file read there. A missing ID is never proof: an ID
// on one read only is another engine, and an entry whose engine the list
// named by nothing, as a tcp engine that gave no ID, never goes to the
// manager and stays owed. So an engine that starts again, with a new socket
// file at its path, is the engine an entry was owed on, and another engine
// at that path is not: an entry goes to the manager only while the last
// list read its engine at its address, or no engine there.
// No address is resolved again to stand for an engine, so a link or another
// socket made at a path after the list never passes for the engine read
// there. keep, when set, runs after
// the first list and before each removal: once it says no, removeOurs stops
// at once with errSweepInstallGone. ahead, when set, writes entries into the
// record as owed: the ones read with the first list before any removal, and
// a copy's entry from the second list before that copy goes. So a process
// that stops after a container went, and before its row did, leaves the
// entry to the next process. A first write that fails stops removeOurs
// before any removal; a second one keeps that copy.
//
// A copy of Desktop's goes by the service it belongs to, whose lock guards
// it and whose deployment row it is, not by the earner its image is of:
// every list here is keyed by service (byService), so each Slug below, of a
// copy, an entry or a lock, is a service. late
// are services an earlier run left a copy of: the run takes their locks too,
// and once its second list ran, the ones it held and left no copy of are
// cleared. The services it leaves a copy of are late again.
func (s *hostCopySweeper) removeOurs(ctx context.Context, keep func() bool, ahead func([]store.SweepOwed) error, carried []store.SweepOwed, late []string) (sweepRun, error) {
	var run sweepRun
	// todo are the entries still owed, each once.
	var todo []store.SweepOwed
	add := func(o store.SweepOwed) {
		if !slices.Contains(todo, o) {
			todo = append(todo, o)
		}
	}
	for _, o := range carried {
		add(o)
	}
	// first are the copies of Desktop's the first list read on the resolved
	// engine, after is the second list once it ran, and took are slug and
	// engine of each removal the manager made.
	type place struct {
		slug string
		ref  allow.EngineRef
	}
	var first []allow.HostCopy
	var after *allow.Scan
	var took []place
	finish := func(err error) (sweepRun, error) {
		if after != nil {
			// A copy the first list read counts as removed through the
			// manager once the second list read its engine without it.
			for _, c := range first {
				if slices.ContainsFunc(took, func(p place) bool { return p.slug == c.Slug && p.ref.Same(c.Ref()) }) &&
					slices.ContainsFunc(after.Read, c.Ref().Same) && !slices.ContainsFunc(after.Copies, func(x allow.HostCopy) bool {
					return x.ID == c.ID && x.Ref().Same(c.Ref())
				}) {
					run.removed = append(run.removed, c.Name)
				}
			}
		}
		run.owed = slices.SortedFunc(slices.Values(todo), store.CompareOwed)
		slices.Sort(run.removed)
		run.removed = slices.Compact(run.removed)
		return run, err
	}
	gone := func() bool { return keep != nil && !keep() }
	// entry is slug's entry on the engine ref, with the generation of its
	// row now. There is none unless the row's container is one of the
	// copies of Desktop's of slug that list read on that engine: the manager
	// removes by the row's container ID, and its "no such container" on an
	// engine that never held it would clear the row of a copy that runs on
	// another one. A refresh that writes another ID gives the row another
	// generation, so an entry carried from an earlier run keeps this check.
	// Without an entry, the copies go by ID and the row stays.
	entry := func(slug string, ref allow.EngineRef, list allow.Scan) (store.SweepOwed, bool, error) {
		dep, ok, err := s.store.GetDeployment(slug)
		if err != nil || !ok || dep.ContainerID == "" {
			return store.SweepOwed{}, false, err
		}
		if !slices.ContainsFunc(list.Copies, func(c allow.HostCopy) bool {
			return c.Ours && c.Engine == "" && c.Slug == slug && c.ID == dep.ContainerID && (c.Ref() == ref || c.Ref().Same(ref))
		}) {
			return store.SweepOwed{}, false, nil
		}
		return store.SweepOwed{Slug: slug, Addr: ref.Addr, Socket: ref.Socket, Daemon: ref.Daemon, Gen: dep.Generation}, true, nil
	}
	// latest are the engines the last list read, by address.
	latest := map[string]allow.EngineRef{}
	saw := func(scan allow.Scan) {
		clear(latest)
		for _, ref := range scan.Read {
			latest[ref.Addr] = ref
		}
	}
	// held reports a slug whose lock the run holds. With hold set, the run
	// takes the lock of each slug a list before the first one names, and of
	// each entry it carries, and keeps them to its end: a deploy, a removal or
	// a refresh of one of them, in this process or another, waits for the
	// run, so the lists and removals below never act on what such a change
	// makes. A copy of a slug that list did not name is left to the next run.
	// A lock that cannot be taken fails the run before any removal.
	held := func(string) bool { return true }
	if s.hold != nil {
		names, err := s.listByService(ctx)
		if err != nil {
			return finish(err)
		}
		var slugs []string
		for _, c := range names.Copies {
			if c.Ours && c.Slug != "" {
				slugs = append(slugs, c.Slug)
			}
		}
		for _, o := range todo {
			slugs = append(slugs, o.Slug)
		}
		slugs = append(slugs, late...)
		var release func()
		ctx, release, err = s.hold(ctx, slugs)
		if err != nil {
			return finish(err)
		}
		defer release()
		held = func(slug string) bool { return slices.Contains(slugs, slug) }
	}
	scan, err := s.listByService(ctx)
	if err != nil {
		return finish(err)
	}
	if gone() {
		return finish(errSweepInstallGone)
	}
	saw(scan)
	at := map[string]allow.EngineRef{}
	for _, c := range scan.Copies {
		if c.Ours && c.Engine == "" && held(c.Slug) {
			at[c.Slug] = c.Ref()
			first = append(first, c)
		}
	}
	// read are the entries read with the first list's copies.
	read := map[store.SweepOwed]bool{}
	for _, slug := range slices.Sorted(maps.Keys(at)) {
		o, ok, err := entry(slug, at[slug], scan)
		if err != nil {
			return finish(err)
		}
		if ok {
			add(o)
			read[o] = true
		}
	}
	if ahead != nil && len(read) > 0 {
		if err := ahead(slices.SortedFunc(maps.Keys(read), store.CompareOwed)); err != nil {
			return finish(err)
		}
	}
	// pinned fails when ref names nothing to check its engine by, when the
	// engine Desktop resolves is not at ref's address, or when the last list
	// read another engine there. The manager's session then checks the
	// engine on the one connection the removal rides (runtime.OpenEngine).
	pinned := func(ref allow.EngineRef) error {
		if ref.Addr == "" {
			return nil
		}
		if !ref.Verifiable() {
			return fmt.Errorf("%s: the list named nothing to check this engine by: %w", ref.Addr, errSweepEngineMoved)
		}
		if r, ok := latest[ref.Addr]; ok && !r.Same(ref) {
			return fmt.Errorf("%s: %w", ref.Addr, errSweepEngineMoved)
		}
		if s.resolved == nil {
			return nil
		}
		now, err := s.resolved()
		if err != nil {
			return err
		}
		if s.engine(now) != ref.Addr {
			return fmt.Errorf("%s: %w", ref.Addr, errSweepEngineMoved)
		}
		return nil
	}
	// superseded reports an entry whose row is gone or of another
	// generation, which the manager would answer before any Docker request.
	// An entry the sweep cannot send to its engine stays owed on it, but is
	// no failure: its copy may still run on an engine no list read, and the
	// first run that reads that engine takes the copy by ID and settles it.
	superseded := func(o store.SweepOwed) bool {
		if o.Gen == "" {
			return false
		}
		dep, ok, err := s.store.GetDeployment(o.Slug)
		return err == nil && (!ok || dep.Generation != o.Gen)
	}
	var errs []error
	failed := map[store.SweepOwed]error{}
	// clean reports o's engine read by the second list with no copy of
	// Desktop's of o's slug left there; nil until that list ran.
	var clean func(o store.SweepOwed) bool
	// replaced are the entries the manager answered superseded before clean
	// could say: a generation never comes back, so the answer holds.
	replaced := map[store.SweepOwed]bool{}
	settle := func(o store.SweepOwed) {
		delete(failed, o)
		todo = slices.DeleteFunc(todo, func(e store.SweepOwed) bool { return e == o })
		run.settled = append(run.settled, o)
	}
	// try sends o to the manager pinned to ref. A removal that ends the row
	// it names settles o, and so does an answer that the row is gone or
	// replaced once clean holds for o; one that fails leaves it owed.
	try := func(o store.SweepOwed, ref allow.EngineRef) error {
		if gone() {
			return errSweepInstallGone
		}
		err := pinned(ref)
		if err != nil && superseded(o) {
			delete(failed, o)
			return nil
		}
		// row is the container the manager removes by its ID.
		row := ""
		if err == nil && o.Gen != "" {
			if dep, ok, derr := s.store.GetDeployment(o.Slug); derr == nil && ok && dep.Generation == o.Gen {
				row = dep.ContainerID
			}
		}
		if err == nil {
			err = s.removeSlug(ctx, o.Slug, ref, o.Gen)
		}
		switch {
		case err == nil:
			// The manager removed the row and its container on ref's
			// engine, so that container, if the first list read it there,
			// is gone. The slug's other copies the first list read there
			// count once the second list reads that engine without them.
			took = append(took, place{o.Slug, ref})
			for _, c := range first {
				if row != "" && c.ID == row && c.Slug == o.Slug && c.Ref().Same(ref) {
					run.removed = append(run.removed, c.Name)
				}
			}
		case errors.Is(err, services.ErrDeploymentSuperseded):
			// The row is gone or replaced, but its copy may still run on o's
			// engine until a list reads that engine without it.
			if clean == nil || !clean(o) {
				delete(failed, o)
				replaced[o] = true
				return nil
			}
		default:
			failed[o] = fmt.Errorf("%s: %w", o.Slug, err)
			return nil
		}
		settle(o)
		return nil
	}
	for _, o := range slices.SortedFunc(slices.Values(todo), store.CompareOwed) {
		if err := try(o, o.Ref()); err != nil {
			return finish(err)
		}
	}
	second, err := s.listByService(ctx)
	if err != nil {
		return finish(errors.Join(append(orderedErrs(failed), err)...))
	}
	after = &second
	run.left = allow.Scan{Skipped: second.Skipped, Read: second.Read}
	saw(second)
	stays := map[string]bool{}
	// left are the services a copy of Desktop's stayed of.
	left := map[string]bool{}
	// kept are slug and engine of each copy of Desktop's still there, as the
	// second list read it.
	var kept []place
	for _, c := range second.Copies {
		if !c.Ours {
			run.left.Copies = append(run.left.Copies, c)
			continue
		}
		if gone() {
			return finish(errSweepInstallGone)
		}
		if !held(c.Slug) {
			// Made after the run took its locks: the next run takes it.
			errs = append(errs, fmt.Errorf("%s: %w", c.Name, errSweepCopyLate))
			stays[c.Slug] = true
			left[c.Slug] = true
			continue
		}
		ref := c.Ref()
		var late store.SweepOwed
		var owe bool
		if c.Engine == "" {
			// The row as it is now: an entry of an older generation owed
			// here does not stand for it.
			late, owe, err = entry(c.Slug, ref, second)
			if err == nil && owe && slices.ContainsFunc(todo, func(o store.SweepOwed) bool {
				return o.Slug == late.Slug && o.Gen == late.Gen && o.Ref().Same(ref)
			}) {
				owe = false
			}
			if err == nil && owe && ahead != nil {
				err = ahead([]store.SweepOwed{late})
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", c.Name, err))
				stays[c.Slug] = true
				left[c.Slug] = true
				continue
			}
			if owe {
				add(late)
			}
		}
		if err := s.removeID(ctx, c); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.Name, err))
			left[c.Slug] = true
			kept = append(kept, place{c.Slug, ref})
			if c.Engine == "" {
				stays[c.Slug] = true
			}
			continue
		}
		run.removed = append(run.removed, c.Name)
	}
	run.late = slices.Sorted(maps.Keys(left))
	for _, slug := range late {
		if held(slug) && !left[slug] {
			run.cleared = append(run.cleared, slug)
		}
	}
	// An entry owed on an engine the second list read, with no copy of
	// Desktop's left there, goes to the engine Desktop resolves now: its
	// copies on the first engine are gone, so a "no such container" on the
	// resolved one is the answer. An engine no list read keeps the entry.
	// Only that one attempt goes there: when it fails, the entry stays owed
	// on the engine its copies were last read on. An entry the manager
	// answered superseded above settles here when its engine reads clean,
	// and stays owed otherwise. The engine Desktop resolves now is taken as
	// the second list read it; when that list did not read it, nothing goes
	// there.
	// keptOn reports a copy of Desktop's of slug the second list read on the
	// engine ref that stayed there.
	keptOn := func(slug string, ref allow.EngineRef) bool {
		return slices.ContainsFunc(kept, func(p place) bool { return p.slug == slug && p.ref.Same(ref) })
	}
	clean = func(o store.SweepOwed) bool {
		// Same is never true of a ref that names nothing to check, so such
		// an entry is never clean.
		return slices.ContainsFunc(second.Read, o.Ref().Same) && !keptOn(o.Slug, o.Ref())
	}
	var now allow.EngineRef
	if s.resolved != nil {
		if addr, err := s.resolved(); err == nil {
			addr = s.engine(addr)
			for _, ref := range second.Read {
				if ref.Addr == addr {
					now = ref
					break
				}
			}
		}
	}
	for _, o := range slices.SortedFunc(slices.Values(todo), store.CompareOwed) {
		if stays[o.Slug] {
			continue
		}
		if replaced[o] {
			if clean(o) {
				settle(o)
			}
			continue
		}
		ref := o.Ref()
		if now.Addr != "" && o.Addr != "" && ref != now && clean(o) {
			ref = now
		}
		if keptOn(o.Slug, ref) {
			// A copy of Desktop's of the slug stayed on the engine the
			// retry would go to, so its "no such container" there would
			// clear the row of a copy that still runs. The entry stays
			// owed, and the remove's error fails the run.
			continue
		}
		if err := try(o, ref); err != nil {
			return finish(err)
		}
	}
	return finish(errors.Join(append(orderedErrs(failed), errs...)...))
}

// listByService is s.list with each copy's Slug made the service it belongs
// to (byService).
func (s *hostCopySweeper) listByService(ctx context.Context) (allow.Scan, error) {
	scan, err := s.list(ctx)
	return byService(scan), err
}

// byService keys scan by service: a copy of Desktop's gets the service its
// cashpilot.service label names as its Slug (allow.HostCopy.Service), in
// place of the earner the allowlist classed it as. A custom service that
// runs an earner's image is then the custom service: its lock, its row and
// its removal through the services. Other copies keep their earner.
func byService(scan allow.Scan) allow.Scan {
	copies := make([]allow.HostCopy, len(scan.Copies))
	for i, c := range scan.Copies {
		c.Slug, c.Owner = c.Service(), ""
		copies[i] = c
	}
	scan.Copies = copies
	return scan
}

// orderedErrs are the manager's errors, in the order of their entries.
func orderedErrs(m map[store.SweepOwed]error) []error {
	var out []error
	for _, o := range slices.SortedFunc(maps.Keys(m), store.CompareOwed) {
		out = append(out, m[o])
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
	run, err := a.secureVMSweeper.removeOurs(a.bg(), nil, nil, nil, nil)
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
