package linuxvm

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
	"github.com/GeiserX/CashPilot-Desktop/internal/workerapi"
)

// Placing an earner (docs/design/secure-linux-vm.md, "Placing an earner").
// The records in securevm_placements are Desktop's own bookkeeping for the
// page. The gate keys on root's install.json, so no record can let an
// earner run in both places.

// PlacementStore is the store's securevm_placements table.
type PlacementStore interface {
	UpsertSecureVMPlacement(store.SecureVMPlacement) error
	GetSecureVMPlacement(slug string) (store.SecureVMPlacement, bool, error)
	ListSecureVMPlacements() ([]store.SecureVMPlacement, error)
	DeleteSecureVMPlacement(slug string) error
	ClearSecureVMPlacements(keepInstallID string) (int64, error)
}

// AppSpec is one earner the Security page lists on Linux: an allowlisted
// catalog entry, and whether Desktop runs it on this computer.
type AppSpec struct {
	Slug, Name string
	OnHost     bool
}

// guestArch is the guest's machine. The VM runs only on x86_64.
const guestArch = "amd64"

// refusalDeletes are the worker's structured refusals that come before it
// creates anything (client.go:378-382 in workerapi, app/worker_api.py).
// deploy_target_changed is not one: it means a container for the slug
// exists now, so the record stays deploying and Try again adopts it.
var refusalDeletes = map[string]bool{
	"critical_volume_mount": true,
	"step_up_rejected":      true,
}

// Place puts an allowlisted earner in the VM (VM) or takes it out (Host).
// It never touches the earner on this computer: a host copy refuses VM, and
// Host only removes the guest's copy. Every Place holds placeMu, which
// reconcile only tries, so the two never interleave.
func (e *Engine) Place(ctx context.Context, slug string, where securevm.Placement, progress securevm.Progress) error {
	if !allow.Allowed(slug) {
		return errors.New(i18n.T("go.linuxvm.notAllowed"))
	}
	if where != securevm.VM && where != securevm.Host {
		return fmt.Errorf("where must be %q or %q", securevm.VM, securevm.Host)
	}
	if e.d.Placements == nil {
		return errors.New(i18n.T("go.securevm.unavailable"))
	}
	placing := ""
	if where == securevm.VM {
		placing = slug
	}
	p, end, err := e.beginPlacing("place", placing, progress)
	if err != nil {
		return err
	}
	e.placeMu.Lock()
	defer e.placeMu.Unlock()
	if where == securevm.VM {
		return end(e.placeVM(ctx, slug, p))
	}
	return end(e.placeHost(ctx, slug, p))
}

func (e *Engine) placeVM(ctx context.Context, slug string, p securevm.Progress) error {
	r := e.read(ctx)
	st := Map(r)
	in := r.Install
	if !st.Installed || in == nil {
		return errors.New(strings.TrimSpace(i18n.T("go.linuxvm.placeNeedsHeld") + " " + st.Reason))
	}
	rec, has, err := e.ownRecord(r, slug)
	if err != nil {
		return err
	}
	if has {
		switch rec.State {
		case store.PlacementPlaced:
			return nil
		case store.PlacementRemoving:
			return errors.New(i18n.T("go.linuxvm.beingRemoved"))
		}
	}
	// A deploying record is Try again: an earlier deploy may still finish.
	retry := has
	if !retry {
		if err := needsHeld(st); err != nil {
			return err
		}
	}
	t, err := TargetOf(*in)
	if err != nil {
		return err
	}
	w := e.d.Worker(t, e.path(KeyFile), r.UID)
	if retry {
		// Try again first reads the guest. A container there settles the
		// record as placed, and nothing is sent. That read needs no held
		// fence, no host-copy list and no saved settings.
		state, err := w.DeployState(ctx, slug)
		if err != nil {
			return err
		}
		if !state.Checked || state.Container == "" {
			return errors.New(i18n.T("go.linuxvm.workerTooOld"))
		}
		if state.Exists {
			return e.d.Placements.UpsertSecureVMPlacement(store.SecureVMPlacement{
				Slug: slug, State: store.PlacementPlaced, InstallID: in.InstallID, SentAt: rec.SentAt, ContainerID: state.Container})
		}
		// The resend needs the fence as a first deploy does. The guest has
		// no container of this record, nor of any other deploying record it
		// says absent, so the proof need not have seen them.
		r.Records -= recordCounted(r, rec)
		r.Records -= e.settleOthers(ctx, w, slug, in.InstallID, r.Placements)
		if err := needsHeld(Map(r)); err != nil {
			return err
		}
	}
	p(i18n.T("go.linuxvm.checkingHost"), -1)
	scan, err := e.d.HostCopies(ctx)
	if err != nil {
		return errors.New(i18n.T("go.linuxvm.runsHereUnread", "error", err.Error()))
	}
	for _, c := range scan.Copies {
		if c.Slug == slug {
			return errors.New(i18n.T("go.linuxvm.runsHere"))
		}
	}
	stored, configured, err := e.d.Settings(slug)
	if err != nil {
		return err
	}
	if !configured {
		return errors.New(i18n.T("go.linuxvm.saveSettings"))
	}
	svc, ok := e.d.Service(slug)
	if !ok {
		return errors.New(i18n.T("go.linuxvm.notAllowed"))
	}
	ws, err := w.Status(ctx)
	if err != nil {
		return err
	}
	if !retry {
		state, err := w.DeployState(ctx, slug)
		if err != nil {
			return err
		}
		if !state.Checked || state.Container == "" {
			return errors.New(i18n.T("go.linuxvm.workerTooOld"))
		}
		if state.Exists {
			return errors.New(i18n.T("go.linuxvm.otherInVM", "id", shortID(state.Container)))
		}
	}
	spec, err := workerapi.BuildDeploySpec(svc, workerapi.SpecInput{
		Stored:        stored,
		LocalHostname: e.d.LocalHostname(),
		DeviceName:    workerapi.DeviceName(e.d.HostnamePrefix(), ws.ClientID, 0),
		WorkerArch:    guestArch,
	})
	if err != nil {
		return err
	}
	spec.ExpectedContainer, spec.ReplaceExisting = workerapi.NoContainer, false
	sent := e.d.Now()
	if err := e.d.Placements.UpsertSecureVMPlacement(store.SecureVMPlacement{
		Slug: slug, State: store.PlacementDeploying, InstallID: in.InstallID, SentAt: sent}); err != nil {
		return err
	}
	p(i18n.T("go.linuxvm.app.placing"), -1)
	res, derr := w.DeployChecked(ctx, slug, spec, workerapi.DeployTimeout(svc.Docker.StopTimeout))
	if derr == nil {
		e.forgetGone(slug)
		return e.d.Placements.UpsertSecureVMPlacement(store.SecureVMPlacement{
			Slug: slug, State: store.PlacementPlaced, InstallID: in.InstallID, SentAt: sent, ContainerID: res.ContainerID})
	}
	var werr *workerapi.Error
	if !retry && errors.As(derr, &werr) && !werr.Unknown && (refusalDeletes[werr.Code] || werr.Status == 422) {
		// The deploy that made the record was refused before the worker
		// created anything, and no earlier deploy of the slug is unsettled.
		return errors.Join(derr, e.d.Placements.DeleteSecureVMPlacement(slug))
	}
	// A 500, a bare 403, an unknown outcome, a transport failure or
	// deploy_target_changed: the container may exist. A retry's refusal
	// answers the retry, not the earlier deploy, which can still create the
	// container. The record stays deploying until a later deploy succeeds, a
	// checked state read shows the container, or the VM is gone.
	return securevm.MayStillRun{Err: derr}
}

// settleOthers reads the guest for each other deploying record of this
// install, under placeMu, which every Place holds. A record whose container
// the guest shows becomes placed and still counts. It returns how many say
// absent: those leave the proof's earner count for this check only, and
// their records stay. A read that fails or is not checked keeps the record
// counted.
func (e *Engine) settleOthers(ctx context.Context, w Worker, slug, installID string, recs []store.SecureVMPlacement) int {
	n := 0
	for _, o := range recs {
		if o.Slug == slug || o.State != store.PlacementDeploying || o.InstallID != installID {
			continue
		}
		state, err := w.DeployState(ctx, o.Slug)
		if err != nil || !state.Checked || state.Container == "" {
			continue
		}
		if !state.Exists {
			n++
			continue
		}
		if workerapi.ContainerRef(state.Container) {
			o.State, o.ContainerID = store.PlacementPlaced, state.Container
			_ = e.d.Placements.UpsertSecureVMPlacement(o)
		}
	}
	return n
}

// placeHost removes the earner from the VM. It does not start it here: it
// runs nowhere until Undo. The record goes only once a checked state read
// after the DELETE says the container is absent.
func (e *Engine) placeHost(ctx context.Context, slug string, p securevm.Progress) error {
	r := e.read(ctx)
	in := r.Install
	if in == nil || in.Phase != PhaseReady || !Map(r).Installed {
		return errors.New(i18n.T("go.linuxvm.notInstalled"))
	}
	rec, has, err := e.ownRecord(r, slug)
	if err != nil {
		return err
	}
	if has && rec.State == store.PlacementDeploying {
		return errors.New(i18n.T("go.linuxvm.tryAgainFirst"))
	}
	t, err := TargetOf(*in)
	if err != nil {
		return err
	}
	w := e.d.Worker(t, e.path(KeyFile), r.UID)
	if _, err := w.Status(ctx); err != nil {
		return err
	}
	container := rec.ContainerID
	if !has {
		state, err := w.DeployState(ctx, slug)
		if err != nil {
			return err
		}
		if !state.Checked {
			return errors.New(i18n.T("go.linuxvm.workerTooOld"))
		}
		if !state.Exists {
			return nil
		}
		container = state.Container
	}
	if err := e.d.Placements.UpsertSecureVMPlacement(store.SecureVMPlacement{
		Slug: slug, State: store.PlacementRemoving, InstallID: in.InstallID, SentAt: rec.SentAt, ContainerID: container}); err != nil {
		return err
	}
	p(i18n.T("go.linuxvm.app.removing"), -1)
	rr, rerr := w.Remove(ctx, slug)
	switch {
	case rerr == nil && !rr.Removed:
		return errors.New(i18n.T("go.linuxvm.removeIncomplete", "detail", rr.ProxiedError))
	case rerr != nil && rr.Status != 404:
		return rerr
	}
	// Done, or a 404, which the worker also answers for any ValueError: only
	// a checked state read that says absent lets the record go.
	state, err := w.DeployState(ctx, slug)
	if err != nil {
		return errors.Join(rerr, err)
	}
	if !state.Checked || state.Exists {
		return errors.Join(rerr, errors.New(i18n.T("go.linuxvm.stillInVM")))
	}
	if err := e.d.Placements.DeleteSecureVMPlacement(slug); err != nil {
		return err
	}
	// The listing may show this container for up to 600 s more.
	e.noteGone(in.InstallID, slug, container)
	return nil
}

// ownRecord is slug's record of this install. Records that could not be
// read or cleared refuse, as the fence counts them; a row of another
// install is no record, so it never passes as this install's placement.
func (e *Engine) ownRecord(r Readings, slug string) (store.SecureVMPlacement, bool, error) {
	if r.RecordsErr != nil {
		return store.SecureVMPlacement{}, false, r.RecordsErr
	}
	rec, has, err := e.d.Placements.GetSecureVMPlacement(slug)
	if err != nil || !has || r.Install == nil || rec.InstallID != r.Install.InstallID {
		return store.SecureVMPlacement{}, false, err
	}
	return rec, true, nil
}

// needsHeld refuses a deploy unless the VM is installed, its fence is held
// and its network is connected.
func needsHeld(st securevm.Status) error {
	if !st.Installed || st.Fence != securevm.FenceHeld || st.Network != securevm.NetConnected {
		return errors.New(strings.TrimSpace(i18n.T("go.linuxvm.placeNeedsHeld") + " " + st.Reason))
	}
	return nil
}

// countsAsEarner is whether a record in state means the guest may run its
// earner: deploying, placed, and removing, which stays until a checked read
// says absent and deletes it.
func countsAsEarner(state string) bool {
	return state == store.PlacementDeploying || state == store.PlacementPlaced || state == store.PlacementRemoving
}

// recordCounted is 1 when readRecords counted rec in r.Records.
func recordCounted(r Readings, rec store.SecureVMPlacement) int {
	for _, p := range r.Placements {
		if p.Slug == rec.Slug && countsAsEarner(p.State) {
			return 1
		}
	}
	return 0
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// reconcile updates the records from a listing the worker just gave. The
// listing can be up to 600 s old, so a record is only ever added or
// confirmed from it, never dropped, and the listing alone changes nothing.
// A deploying record the guest shows becomes placed, and an allowlisted
// earner the guest shows with no record gets a placed record, only once a
// live, checked state read shows its container: at most one such read per
// listing. A Place that runs holds placeMu, and then the listing waits for
// the next refresh.
func (e *Engine) reconcile(ctx context.Context, w Worker, installID string, list []Container) {
	if e.d.Placements == nil || installID == "" || !e.placeMu.TryLock() {
		return
	}
	defer e.placeMu.Unlock()
	recs, err := e.d.Placements.ListSecureVMPlacements()
	if err != nil {
		return
	}
	bySlug := map[string]store.SecureVMPlacement{}
	for _, rec := range recs {
		bySlug[rec.Slug] = rec
	}
	asked := false
	for _, c := range list {
		if !allow.Allowed(c.Slug) || asked {
			continue
		}
		rec, has := bySlug[c.Slug]
		deploying := has && rec.State == store.PlacementDeploying && rec.InstallID == installID
		if has && !deploying {
			continue
		}
		asked = true
		state, err := w.DeployState(ctx, c.Slug)
		if err != nil || !state.Checked || !state.Exists || !workerapi.ContainerRef(state.Container) {
			continue
		}
		// Write only when the record is still what this listing saw: still
		// deploying for this install, or still missing.
		now, hasNow, err := e.d.Placements.GetSecureVMPlacement(c.Slug)
		switch {
		case err != nil:
			continue
		case deploying && (!hasNow || now.State != store.PlacementDeploying || now.InstallID != installID):
			continue
		case !deploying && hasNow:
			continue
		}
		next := store.SecureVMPlacement{Slug: c.Slug, State: store.PlacementPlaced, InstallID: installID, ContainerID: state.Container}
		if deploying {
			next.SentAt = now.SentAt
		}
		_ = e.d.Placements.UpsertSecureVMPlacement(next)
	}
}

// readRecords reads the records for r and clears the ones that no longer
// apply: all of them when install.json is gone or reads removed or another
// user's, and those of another install otherwise. An install.json that
// cannot be read keeps them. It fills Records, Placements and RecordsErr.
// A removing record counts in Records until a checked absent read deletes
// it: a removal that failed may leave the earner running.
func (e *Engine) readRecords(r *Readings) {
	r.Placements, r.Records, r.RecordsErr = nil, 0, nil
	if e.d.Placements == nil {
		return
	}
	keep, clear := "", false
	switch in := r.Install; {
	case in == nil && r.InstallErr == nil:
		clear = true
	case in == nil:
	case in.Phase == PhaseRemoved || in.OwnerUID == nil || *in.OwnerUID != r.UID:
		clear = true
	default:
		keep, clear = in.InstallID, true
	}
	recs, err := e.d.Placements.ListSecureVMPlacements()
	if err != nil {
		r.RecordsErr = err
		return
	}
	stale := false
	for _, rec := range recs {
		if rec.InstallID != keep {
			stale = true
		}
	}
	if clear && stale {
		if _, err := e.d.Placements.ClearSecureVMPlacements(keep); err != nil {
			r.RecordsErr = err
			return
		}
	}
	for _, rec := range recs {
		if clear && rec.InstallID != keep {
			continue
		}
		if r.Install == nil || rec.InstallID != r.Install.InstallID {
			continue
		}
		r.Placements = append(r.Placements, rec)
		if countsAsEarner(rec.State) {
			r.Records++
		}
	}
}

// clearRecords drops every record: the VM is gone with all its earners.
// Its callers may hold e.mu; the notes of hidden ids go with the install id.
func (e *Engine) clearRecords() {
	if e.d.Placements != nil {
		_, _ = e.d.Placements.ClearSecureVMPlacements("")
	}
}

// pkgNameRe is a package name dpkg, rpm and pacman all accept. A name that
// does not match is skipped, so it can never pass as an option.
var pkgNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9+._-]*$`)

// dpkgPresent are the dpkg states whose files are on the disk, as the
// script's pkg_present reads them.
var dpkgPresent = map[string]bool{"installed": true, "unpacked": true, "half-configured": true,
	"half-installed": true, "triggers-awaited": true, "triggers-pending": true}

// UndoPlan is what Undo will delete and keep, read before it runs: the
// earners in the VM, from the records and the last listing, and a preview
// of what remove keeps, with the script's desktop_kept rules (:4089-4118).
// The last listing counts only while it is the current install's and that
// install is not removed: the engine keeps it across Undo and a new install.
// A worker read that fails keeps the last listing that succeeded. Records
// that cannot be read are an error, so the page keeps Yes off. The checks
// need no root. The kept list in remove.json after Undo is the one that
// counts.
func (e *Engine) UndoPlan(ctx context.Context) (securevm.UndoPlan, error) {
	stop := e.watchPlacing()
	r := e.read(ctx)
	placing := stop()
	if r.RecordsErr != nil {
		return securevm.UndoPlan{}, r.RecordsErr
	}
	plan := securevm.UndoPlan{Earners: []string{}, Kept: []string{}}
	names := map[string]string{}
	if e.d.Apps != nil {
		for _, a := range e.d.Apps() {
			names[a.Slug] = a.Name
		}
	}
	seen := map[string]bool{}
	add := func(slug string) {
		if seen[slug] {
			return
		}
		seen[slug] = true
		name := names[slug]
		if name == "" {
			name = slug
		}
		plan.Earners = append(plan.Earners, name)
	}
	for _, rec := range r.Placements {
		add(rec.Slug)
	}
	// A Place into the VM that runs at any time during this read may write
	// its record after the read listed the records: its earner goes with the
	// VM too. One that ended before the read began wrote its record before.
	for _, slug := range placing {
		add(slug)
	}
	in := r.Install
	if in == nil {
		return plan, nil
	}
	// lastList is filtered with the notes under the same lock: a read that
	// stores a newer listing and ends a note comes before both or after
	// both.
	var listed []Container
	e.mu.Lock()
	if in.Phase != PhaseRemoved && e.lastListInstall == in.InstallID {
		listed = e.hideGoneLocked(in.InstallID, e.lastList)
	}
	hook := e.afterUndoList
	e.mu.Unlock()
	if hook != nil {
		hook()
	}
	for _, c := range listed {
		add(c.Slug)
	}
	l := in.Ledger
	switch {
	case l.ForwardPolicySet || e.exists(ForwardPolicyMarker):
		plan.Kept = append(plan.Kept, i18n.T("go.linuxvm.kept.forwardPolicy")+": sudo sysctl -w net.ipv4.ip_forward=0 && sudo iptables -P FORWARD ACCEPT")
	case l.IPForwardWas != nil && *l.IPForwardWas == 0:
		plan.Kept = append(plan.Kept, i18n.T("go.linuxvm.kept.forward")+": sudo sysctl -w net.ipv4.ip_forward=0")
	}
	var here []string
	for _, p := range l.Pkgs {
		if pkgNameRe.MatchString(p) && e.pkgPresent(ctx, l.PkgManager, p) {
			here = append(here, p)
		}
	}
	if len(here) > 0 {
		pkgs := strings.Join(here, " ")
		undo := ""
		switch l.PkgManager {
		case "apt":
			undo = "sudo apt-get remove " + pkgs
		case "dnf":
			undo = "sudo dnf remove " + pkgs
		case "pacman":
			undo = "sudo pacman -R " + pkgs
		}
		plan.Kept = append(plan.Kept, i18n.T("go.linuxvm.kept.pkgs", "pkgs", pkgs)+": "+undo)
	}
	if k := l.KernelModulesExtra; k != "" && pkgNameRe.MatchString(k) && e.pkgPresent(ctx, "dnf", k) {
		plan.Kept = append(plan.Kept, i18n.T("go.linuxvm.kept.kmod", "name", k)+": sudo dnf remove "+k)
	}
	return plan, nil
}

// pkgPresent asks the package manager, as the user, whether p is on the
// disk. No shell runs: p goes as one argument after the options.
func (e *Engine) pkgPresent(ctx context.Context, manager, p string) bool {
	var argv []string
	switch manager {
	case "apt":
		argv = []string{"dpkg-query", "-W", "--showformat=${Status}", "--", p}
	case "dnf":
		argv = []string{"rpm", "-q", "--quiet", "--", p}
	case "pacman":
		argv = []string{"pacman", "-Q", "--", p}
	default:
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	out, exit, err := e.d.Query(ctx, argv)
	if err != nil || exit != 0 {
		return false
	}
	if manager == "apt" {
		f := strings.Fields(string(out))
		return len(f) > 0 && dpkgPresent[f[len(f)-1]]
	}
	return true
}

// appRows are the Security page's rows on Linux: each allowlisted earner,
// where it runs and what the guest shows of it. A record or the listing
// puts it in the VM; else a deployment here puts it on this computer. While
// install.json says an install or a removal did not finish, the gate keeps
// every allowlisted earner off this computer, so each row says so.
func appRows(r Readings) []securevm.App {
	recs := map[string]store.SecureVMPlacement{}
	for _, rec := range r.Placements {
		recs[rec.Slug] = rec
	}
	listed := map[string]Container{}
	for _, c := range r.Listing {
		listed[c.Slug] = c
	}
	gateClosed := r.InstallErr != nil ||
		(r.Install != nil && r.Install.OwnerUID != nil && *r.Install.OwnerUID == r.UID &&
			(r.Install.Phase == PhaseInstalling || r.Install.Phase == PhaseRemoving))
	out := []securevm.App{}
	for _, a := range r.Apps {
		row := securevm.App{Slug: a.Slug, Name: a.Name, CanVM: true, Layers: []string{},
			Installed: securevm.Unknown, Running: securevm.Unknown, SignedIn: securevm.Unknown}
		rec, has := recs[a.Slug]
		c, isListed := listed[a.Slug]
		if r.ListingOK {
			row.Installed, row.Running = securevm.No, securevm.No
			if isListed {
				row.Installed = securevm.Yes
				if c.Status == "running" {
					row.Running = securevm.Yes
				}
			}
		}
		switch {
		case has || (r.ListingOK && isListed):
			row.Placement, row.Layers = securevm.VM, securevm.GuestLayers()
			row.Record = rec.State
			switch rec.State {
			case store.PlacementDeploying:
				// The deploy a Place is sending now is in flight; only a
				// deploying record no Place works on is stuck.
				if r.Busy == "place" && r.Placing == a.Slug {
					row.Detail = i18n.T("go.linuxvm.app.placing")
				} else {
					row.Detail = i18n.T("go.linuxvm.app.placingStuck")
				}
			case store.PlacementRemoving:
				row.Detail = i18n.T("go.linuxvm.app.removing")
			}
		case a.OnHost:
			row.Placement = securevm.Host
		}
		if gateClosed {
			row.CanVM, row.Locked = false, i18n.T("go.linuxvm.gateClosed")
		}
		out = append(out, row)
	}
	return out
}
