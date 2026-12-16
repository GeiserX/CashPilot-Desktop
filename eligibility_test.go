package main

import (
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// withTestReferralCatalog overlays referral.account_group
// onto a copy of the embedded main catalog for tests that exercise that optional
// catalog mechanism before CashPilot main declares it on individual services.
func withTestReferralCatalog(t *testing.T, app *App) {
	t.Helper()
	mfs := fstest.MapFS{}
	err := fs.WalkDir(serviceFiles, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(serviceFiles, path)
		if err != nil {
			return err
		}
		text := string(data)
		switch path {
		case "services/mining/kryptex-xmr.yml",
			"services/mining/kryptex-etc.yml",
			"services/mining/kryptex-ravencoin.yml",
			"services/mining/kryptex-xelis.yml":
			text = strings.Replace(text, "\nreferral:\n", "\nreferral:\n  account_group: kryptex\n", 1)
		}
		mfs[path] = &fstest.MapFile{Data: []byte(text)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.LoadEmbedded(mfs)
	if err != nil {
		t.Fatal(err)
	}
	app.catalog = cat
}

// The in-use decision of one read (App.eligibility): what every link surface,
// the reminders and the bell of one GetAppState read.

func stateOf(t *testing.T, e eligibility, slug string) string {
	t.Helper()
	switch got := e.state(slug); {
	case got == nil:
		return "unknown"
	case *got:
		return "in use"
	default:
		return "not in use"
	}
}

func saveBalance(t *testing.T, app *App, slug string, balance float64) {
	t.Helper()
	if _, err := app.store.SaveEarnings(store.EarningsRecord{Platform: slug, Balance: balance, Currency: "USD"}); err != nil {
		t.Fatal(err)
	}
}

// A removal beats a balance for the links; the balance still keeps the reminders.
func TestARemovalBeatsABalance(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	saveBalance(t, app, "honeygain", 2.5)
	if got := stateOf(t, app.eligibility(), "honeygain"); got != "in use" {
		t.Fatalf("control: a balance above 0 puts it in use, got %s", got)
	}
	if err := app.store.MarkRemoved("honeygain"); err != nil {
		t.Fatal(err)
	}
	snap := app.eligibility()
	if got := stateOf(t, snap, "honeygain"); got != "not in use" {
		t.Fatalf("removed with a balance: want not in use, got %s", got)
	}
	if !snap.money["honeygain"] {
		t.Fatal("removed with a balance: the reminders still read it")
	}
}

// A read that fails never means "not in use".
func TestAFailedReadIsUnknown(t *testing.T) {
	app := newAppUnderTest(t).App
	if err := app.store.SaveCredentials("honeygain", map[string]string{"HONEYGAIN_EMAIL": "a@example.test", "HONEYGAIN_PASSWORD": "pw"}); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, app.eligibility(), "honeygain"); got != "in use" {
		t.Fatalf("control: saved credentials put it in use, got %s", got)
	}
	if _, err := rawDB(t, app.cfg.DataDir()).Exec(`DROP TABLE removed_services`); err != nil {
		t.Fatal(err)
	}
	snap := app.eligibility()
	if got := stateOf(t, snap, "honeygain"); got != "unknown" {
		t.Fatalf("the removals could not be read: want unknown, got %s", got)
	}
	if got := stateOf(t, snap, "earnapp"); got != "not in use" {
		t.Fatalf("a slug the failed read does not decide stays not in use, got %s", got)
	}
	if snap.err == nil {
		t.Fatal("the failure is kept for the panels that say could not check")
	}
	state, err := app.GetAppState()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(state.InUseUnknown, ","), "honeygain") || strings.Contains(strings.Join(state.InUse, ","), "honeygain") {
		t.Fatalf("AppState carries the unknown: inUse %v, unknown %v", state.InUse, state.InUseUnknown)
	}
	if !state.Reminders.Unknown {
		t.Fatal("the reminders read the same snapshot: could not check")
	}

	// Every slug depends on the deployments: all unknown.
	if _, err := rawDB(t, app.cfg.DataDir()).Exec(`DROP TABLE deployments`); err != nil {
		t.Fatal(err)
	}
	if snap := app.eligibility(); !snap.allUnknown || stateOf(t, snap, "earnapp") != "unknown" {
		t.Fatalf("the deployments could not be read: want every slug unknown, got %+v", snap)
	}
}

// One Kryptex account mines every Kryptex coin (referral.account_group).
func TestAnAccountGroupIsInUseTogether(t *testing.T) {
	app := newPayloadTestApp(t, []store.Deployment{{Slug: "kryptex-xmr", ContainerID: "c1", Name: "cashpilot-kryptex-xmr", Image: "img", Status: "running", Runtime: "existing-docker"}})
	withTestReferralCatalog(t, app)
	snap := app.eligibility()
	for _, slug := range []string{"kryptex-xmr", "kryptex-etc", "kryptex-ravencoin"} {
		if got := stateOf(t, snap, slug); got != "in use" {
			t.Fatalf("%s: want in use with kryptex-xmr, got %s", slug, got)
		}
	}
	// Quai has no evidence of the shared account, so it stays out of the group.
	if svc, ok := app.catalog.Get("kryptex-quai"); !ok || svc.Referral.AccountGroup != "" {
		t.Fatalf("kryptex-quai: want in the catalog with no account group, got %v %q", ok, svc.Referral.AccountGroup)
	}
	if got := stateOf(t, snap, "kryptex-quai"); got != "not in use" {
		t.Fatalf("kryptex-quai is not in the group: got %s", got)
	}
	if got := stateOf(t, snap, "honeygain"); got != "not in use" {
		t.Fatalf("another provider stays not in use, got %s", got)
	}
}

// Distinct account_groups must stay isolated from each other and from ungrouped
// services: using a member of group A suppresses signup for group A's siblings
// only, never for group B or an ungrouped provider.
func TestAccountGroupsDoNotLeakAcrossGroups(t *testing.T) {
	withTwoGroups := func(t *testing.T, app *App) {
		t.Helper()
		mfs := fstest.MapFS{}
		err := fs.WalkDir(serviceFiles, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := fs.ReadFile(serviceFiles, path)
			if err != nil {
				return err
			}
			text := string(data)
			switch path {
			case "services/mining/kryptex-xmr.yml", "services/mining/kryptex-etc.yml":
				text = strings.Replace(text, "\nreferral:\n", "\nreferral:\n  account_group: kryptex\n", 1)
			case "services/bandwidth/earnapp.yml", "services/bandwidth/repocket.yml":
				text = strings.Replace(text, "\nreferral:\n", "\nreferral:\n  account_group: group-b\n", 1)
			}
			mfs[path] = &fstest.MapFile{Data: []byte(text)}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		cat, err := catalog.LoadEmbedded(mfs)
		if err != nil {
			t.Fatal(err)
		}
		app.catalog = cat
	}

	t.Run("group A active does not leak to group B or ungrouped", func(t *testing.T) {
		app := newPayloadTestApp(t, []store.Deployment{{Slug: "kryptex-xmr", ContainerID: "c1", Name: "cashpilot-kryptex-xmr", Image: "img", Status: "running", Runtime: "existing-docker"}})
		withTwoGroups(t, app)
		snap := app.eligibility()
		for _, slug := range []string{"kryptex-xmr", "kryptex-etc"} {
			if got := stateOf(t, snap, slug); got != "in use" {
				t.Fatalf("%s: want in use, got %s", slug, got)
			}
		}
		for _, slug := range []string{"earnapp", "repocket", "honeygain"} {
			if got := stateOf(t, snap, slug); got != "not in use" {
				t.Fatalf("%s: want not in use (must not leak from kryptex group), got %s", slug, got)
			}
		}
	})

	t.Run("group B active via credentials does not leak to group A or ungrouped", func(t *testing.T) {
		app := newPayloadTestApp(t, nil)
		withTwoGroups(t, app)
		if err := app.store.SaveCredentials("earnapp", map[string]string{
			"EARNAPP_OAUTH_TOKEN": "tok-1",
			"EARNAPP_UUID":        "sdk-node-0123456789abcdef0123456789abcdef",
		}); err != nil {
			t.Fatal(err)
		}
		snap := app.eligibility()
		for _, slug := range []string{"earnapp", "repocket"} {
			if got := stateOf(t, snap, slug); got != "in use" {
				t.Fatalf("%s: want in use via group-b credentials, got %s", slug, got)
			}
		}
		for _, slug := range []string{"kryptex-xmr", "kryptex-etc", "honeygain"} {
			if got := stateOf(t, snap, slug); got != "not in use" {
				t.Fatalf("%s: want not in use (must not leak from group-b), got %s", slug, got)
			}
		}
	})
}

// A node that runs before it is on an account (MystNodes) is in use only once
// every account field is saved: an email alone is not enough.
func TestANodeNeedsEveryAccountField(t *testing.T) {
	app := newPayloadTestApp(t, []store.Deployment{{Slug: "mysterium", ContainerID: "c1", Name: "cashpilot-mysterium", Image: "img", Status: "running", Runtime: "existing-docker"}})
	withTestReferralCatalog(t, app)
	if got := stateOf(t, app.eligibility(), "mysterium"); got != "not in use" {
		t.Fatalf("deployed, no account: want not in use, got %s", got)
	}
	if err := app.store.SaveCredentials("mysterium", map[string]string{"MYSTNODES_EMAIL": "a@example.test"}); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, app.eligibility(), "mysterium"); got != "not in use" {
		t.Fatalf("an email alone: want not in use, got %s", got)
	}
	if err := app.store.SaveCredentials("mysterium", map[string]string{"MYSTNODES_EMAIL": "a@example.test", "MYSTNODES_PASSWORD": "pw"}); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, app.eligibility(), "mysterium"); got != "in use" {
		t.Fatalf("the account saved: want in use, got %s", got)
	}
}

// A worker-only service is in use while its worker reports it; removing the last
// copy from the worker records the removal, so its saved credentials stop counting.
func TestARemoteRemovalIsRecorded(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	device, err := app.store.UpsertFleetDevice(store.FleetDevice{Name: "garage", Kind: "worker", Status: "online", Services: []string{"honeygain"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.saveWorkerCredentials("honeygain", map[string]string{"HONEYGAIN_EMAIL": "a@example.test", "HONEYGAIN_PASSWORD": "pw"}); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, app.eligibility(), "honeygain"); got != "in use" {
		t.Fatalf("worker-only deploy: want in use, got %s", got)
	}
	app.afterRemoteRemove(device.ID, "honeygain")
	if removed, err := app.store.RemovedSlugs(); err != nil || !removed["honeygain"] {
		t.Fatalf("the last copy removed from the worker: want marked removed, got %v, %v", removed, err)
	}
	if got := stateOf(t, app.eligibility(), "honeygain"); got != "not in use" {
		t.Fatalf("after the remote removal: want not in use, got %s", got)
	}
}

// A copy left elsewhere keeps the service: no removal is recorded.
func TestARemoteRemovalWithACopyLeftIsNotARemoval(t *testing.T) {
	app := newPayloadTestApp(t, []store.Deployment{{Slug: "honeygain", ContainerID: "c1", Name: "cashpilot-honeygain", Image: "img", Status: "running", Runtime: "existing-docker"}})
	device, err := app.store.UpsertFleetDevice(store.FleetDevice{Name: "garage", Kind: "worker", Status: "online", Services: []string{"honeygain"}})
	if err != nil {
		t.Fatal(err)
	}
	app.afterRemoteRemove(device.ID, "honeygain")
	if removed, _ := app.store.RemovedSlugs(); removed["honeygain"] {
		t.Fatal("a local copy is left: not removed")
	}
	if got := stateOf(t, app.eligibility(), "honeygain"); got != "in use" {
		t.Fatalf("a local copy is left: want in use, got %s", got)
	}
}

// The reminders read the snapshot's money set, and a reminder of a referral
// provider not surely in use keeps its text and loses its link.
func TestAReminderOfARemovedProviderHasNoLink(t *testing.T) {
	app := newPayloadTestApp(t, []store.Deployment{grassDeployment()})
	pinReminderDay(t, grassWarnDay)
	view := app.reminders(app.eligibility())
	if len(view.Items) != 1 || view.Items[0].URL == "" {
		t.Fatalf("control: in use, the reminder has its link, got %+v", view.Items)
	}
	under := rawDB(t, app.cfg.DataDir())
	if _, err := under.Exec(`DELETE FROM deployments`); err != nil {
		t.Fatal(err)
	}
	if err := app.store.MarkRemoved("grass"); err != nil {
		t.Fatal(err)
	}
	saveBalance(t, app, "grass", 4)
	snap := app.eligibility()
	if stateOf(t, snap, "grass") != "not in use" || !snap.money["grass"] {
		t.Fatalf("removed with a balance: links off, reminders on, got %s, money %v", stateOf(t, snap, "grass"), snap.money["grass"])
	}
	view = app.reminders(snap)
	if len(view.Items) != 1 || view.Items[0].URL != "" {
		t.Fatalf("removed with a balance: the reminder stays without its link, got %+v", view.Items)
	}
}

// Finding 1: an unreadable credentials blob for a service that is already removed
// (and needs no account fields) must not disable reminders or reminder actions,
// while an active service's unreadable credentials blob stays visible.
func TestRemovedCorruptCredentialsDoNotBreakReminders(t *testing.T) {
	app := newPayloadTestApp(t, []store.Deployment{grassDeployment()})
	pinReminderDay(t, grassWarnDay)
	if err := app.store.SaveCredentials("honeygain", map[string]string{"HONEYGAIN_EMAIL": "a@example.test", "HONEYGAIN_PASSWORD": "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := app.store.MarkRemoved("honeygain"); err != nil {
		t.Fatal(err)
	}
	under := rawDB(t, app.cfg.DataDir())
	if _, err := under.Exec(`UPDATE credentials SET value = 'corrupt-ciphertext' WHERE slug = 'honeygain'`); err != nil {
		t.Fatal(err)
	}

	snap := app.eligibility()
	if snap.err != nil {
		t.Fatalf("removed service with corrupt credentials broke eligibility: %v", snap.err)
	}
	view, err := app.GetReminders()
	if err != nil {
		t.Fatal(err)
	}
	if view.Unknown || len(view.Items) != 1 || view.Items[0].Slug != "grass" {
		t.Fatalf("removed corrupt credentials disabled reminders: %+v", view)
	}
	if _, err := app.ReminderAction("grass", "claim-stage2-usdc", "done", "", 0); err != nil {
		t.Fatalf("removed corrupt credentials broke ReminderAction: %v", err)
	}

	// Mysterium needs account fields, so the account check reads its credentials
	// too. Removed, unreadable and still holding a balance, it must not break
	// reminders either, and its balance still counts as money.
	if err := app.store.SaveCredentials("mysterium", map[string]string{"MYSTNODES_EMAIL": "m@example.test", "MYSTNODES_PASSWORD": "pw"}); err != nil {
		t.Fatal(err)
	}
	if err := app.store.MarkRemoved("mysterium"); err != nil {
		t.Fatal(err)
	}
	if _, err := under.Exec(`UPDATE credentials SET value = 'corrupt-ciphertext' WHERE slug = 'mysterium'`); err != nil {
		t.Fatal(err)
	}
	saveBalance(t, app, "mysterium", 3)
	snap = app.eligibility()
	if snap.err != nil {
		t.Fatalf("removed Mysterium with corrupt credentials broke eligibility: %v", snap.err)
	}
	if !snap.money["mysterium"] {
		t.Fatalf("removed Mysterium holding a balance must keep money: %+v", snap.money)
	}
	if view, err := app.GetReminders(); err != nil || view.Unknown || len(view.Items) == 0 {
		t.Fatalf("removed Mysterium with corrupt credentials disabled reminders: view=%+v err=%v", view, err)
	}

	// Active (non-removed) service with corrupt credentials must remain a visible failure.
	if err := app.store.SaveCredentials("earnapp", map[string]string{"EARNAPP_UUID": "sdk-node-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := under.Exec(`UPDATE credentials SET value = 'corrupt-ciphertext' WHERE slug = 'earnapp'`); err != nil {
		t.Fatal(err)
	}
	snap = app.eligibility()
	if snap.err == nil || stateOf(t, snap, "earnapp") != "unknown" {
		t.Fatalf("active service with corrupt credentials must fail visibly: err=%v state=%s", snap.err, stateOf(t, snap, "earnapp"))
	}
}

// Finding 2: a full-read failure (e.g. FleetDevices failing while a local service
// is deployed) must export no positive eligibility at all; every link is unknown.
func TestFullReadFailureExportsNoPositiveEligibility(t *testing.T) {
	app := newAppUnderTest(t).App
	if err := app.store.UpsertDeployment(store.Deployment{
		Slug: "kryptex-xmr", ContainerID: "c1", Name: "cashpilot-kryptex-xmr",
		Image: "img", Status: "running", Runtime: "existing-docker",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB(t, app.cfg.DataDir()).Exec(`DROP TABLE fleet_devices`); err != nil {
		t.Fatal(err)
	}
	snap := app.eligibility()
	if !snap.allUnknown {
		t.Fatalf("want allUnknown=true when FleetDevices fails, got %+v", snap)
	}
	if len(snap.inUse) != 0 {
		t.Fatalf("full-read failure must export no positive eligibility, got inUse=%v", snap.inUse)
	}
	for _, slug := range []string{"kryptex-xmr", "kryptex-etc", "kryptex-ravencoin", "honeygain"} {
		if got := stateOf(t, snap, slug); got != "unknown" {
			t.Fatalf("%s: want unknown on full-read failure, got %s", slug, got)
		}
	}
	st, err := app.GetAppState()
	if err != nil {
		t.Fatal(err)
	}
	if !st.InUseAllUnknown || len(st.InUse) != 0 {
		t.Fatalf("GetAppState on full-read failure: want InUseAllUnknown=true and empty InUse, got allUnknown=%v inUse=%v", st.InUseAllUnknown, st.InUse)
	}
}

// Finding 3: clearing Mysterium's email after a balance reading hides its account
// links (not on account), while keeping its balance in money so the monthly claim
// reminder still shows without a link.
func TestClearedAccountFieldsKeepBalanceReminder(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	withTestReferralCatalog(t, app)
	pinReminderDay(t, grassWarnDay)
	saveBalance(t, app, "mysterium", 5.0)
	if err := app.store.SaveCredentials("mysterium", map[string]string{"MYSTNODES_EMAIL": "", "MYSTNODES_PASSWORD": "pw"}); err != nil {
		t.Fatal(err)
	}
	snap := app.eligibility()
	if got := stateOf(t, snap, "mysterium"); got != "not in use" {
		t.Fatalf("cleared account email: want not in use for links, got %s", got)
	}
	if !snap.money["mysterium"] {
		t.Fatal("cleared account email with a balance: want money[mysterium]=true")
	}
	view := app.reminders(snap)
	if len(view.Items) == 0 {
		t.Fatalf("cleared account email with a balance: want mysterium monthly claim reminder, got none")
	}
	for _, item := range view.Items {
		if item.Slug != "mysterium" || item.Rule != "claim-monthly-rewards-pool" || item.URL != "" {
			t.Fatalf("cleared account email with a balance: want mysterium reminder with empty URL, got %+v", item)
		}
	}
}

// Finding 4: a removed member of an account_group (kryptex-xelis) with a balance
// must stay not in use for links even when a sibling (kryptex-etc) has a positive
// balance, while keeping its own balance reminders.
func TestRemovedGroupMemberStaysNotInUseWithSiblingBalance(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	withTestReferralCatalog(t, app)
	saveBalance(t, app, "kryptex-xelis", 0.001)
	saveBalance(t, app, "kryptex-etc", 0.002)
	if err := app.store.MarkRemoved("kryptex-xelis"); err != nil {
		t.Fatal(err)
	}
	snap := app.eligibility()
	if got := stateOf(t, snap, "kryptex-xelis"); got != "not in use" {
		t.Fatalf("removed kryptex-xelis with sibling balance: want not in use, got %s", got)
	}
	if !snap.money["kryptex-xelis"] {
		t.Fatal("removed kryptex-xelis with balance: want money[kryptex-xelis]=true")
	}
	if got := stateOf(t, snap, "kryptex-etc"); got != "in use" {
		t.Fatalf("active sibling kryptex-etc: want in use, got %s", got)
	}
	if got := stateOf(t, snap, "kryptex-ravencoin"); got != "in use" {
		t.Fatalf("non-removed sibling kryptex-ravencoin: want in use, got %s", got)
	}
}

// Review 6335081975 (4916574714): if RemovedSlugs fails while one group member
// (kryptex-xmr) is running, non-running siblings (kryptex-xelis) must be unknown,
// not in use; normal group expansion still works when RemovedSlugs succeeds.
func TestRemovedCheckFailureHidesGroupDerivedMember(t *testing.T) {
	run := func(dropRemoved bool) eligibility {
		app := newAppUnderTest(t).App
		withTestReferralCatalog(t, app)
		if err := app.store.UpsertDeployment(store.Deployment{
			Slug: "kryptex-xmr", ContainerID: "c1", Name: "cashpilot-kryptex-xmr",
			Image: "img", Status: "running", Runtime: "existing-docker",
		}); err != nil {
			t.Fatal(err)
		}
		if dropRemoved {
			if _, err := rawDB(t, app.cfg.DataDir()).Exec(`DROP TABLE removed_services`); err != nil {
				t.Fatal(err)
			}
		}
		return app.eligibility()
	}

	okSnap := run(false)
	if got := stateOf(t, okSnap, "kryptex-xmr"); got != "in use" {
		t.Fatalf("healthy removal read, running kryptex-xmr: want in use, got %s", got)
	}
	if got := stateOf(t, okSnap, "kryptex-xelis"); got != "in use" {
		t.Fatalf("healthy removal read, sibling kryptex-xelis: want in use, got %s", got)
	}

	failSnap := run(true)
	if got := stateOf(t, failSnap, "kryptex-xmr"); got != "in use" {
		t.Fatalf("failed removal read, running kryptex-xmr: want in use, got %s", got)
	}
	if got := stateOf(t, failSnap, "kryptex-xelis"); got != "unknown" {
		t.Fatalf("failed removal read, non-running sibling kryptex-xelis: want unknown, got %s", got)
	}
}

// Review 6335081975 (4916574729): reminderFacts must build facts from the same
// balance rows that eligibility read, not from a second DailyBalances query.
func TestReminderFactsUseSnapshotBalances(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	pinReminderDay(t, grassWarnDay)
	saveBalance(t, app, "mysterium", 5.0)
	if err := app.store.MarkRemoved("mysterium"); err != nil {
		t.Fatal(err)
	}
	snap := app.eligibility()
	if !snap.money["mysterium"] {
		t.Fatalf("want money[mysterium]=true from snapshot, got %+v", snap.money)
	}
	// A newer zero-balance reading arrives after eligibility() took the snapshot.
	saveBalance(t, app, "mysterium", 0)
	facts, _, err := app.reminderFacts(snap)
	if err != nil {
		t.Fatalf("reminderFacts: %v", err)
	}
	got, ok := facts["mysterium"]
	if !ok || got.Balance == nil || *got.Balance != 5.0 {
		t.Fatalf("reminderFacts must use the snapshot's 5.0 balance, got %+v (present=%v)", got.Balance, ok)
	}
}

// Review 6335081975 (4916574696): a manually entered offline Fleet listing must
// not prevent MarkRemoved when the last real copy is removed, while a previously
// confirmed offline copy still counts and blocks the mark.
func TestManualFleetListingDoesNotBlockRemovalMark(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	if _, err := app.AddFleetDevice(map[string]string{
		"name":     "phone-manual",
		"kind":     "mobile",
		"services": "honeygain",
	}); err != nil {
		t.Fatal(err)
	}
	worker, err := app.store.UpsertFleetHeartbeat(store.FleetDevice{
		Name:     "garage",
		Kind:     "worker",
		Status:   "online",
		Services: []string{"honeygain"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.SaveCredentials("honeygain", map[string]string{"HONEYGAIN_EMAIL": "a@example.test", "HONEYGAIN_PASSWORD": "pw"}); err != nil {
		t.Fatal(err)
	}
	app.afterRemoteRemove(worker.ID, "honeygain")
	if removed, err := app.store.RemovedSlugs(); err != nil || !removed["honeygain"] {
		t.Fatalf("manual offline phone must not block MarkRemoved: removed=%v err=%v", removed, err)
	}
	if got := stateOf(t, app.eligibility(), "honeygain"); got != "not in use" {
		t.Fatalf("after removing last real copy: want not in use, got %s", got)
	}

	// Control: a previously confirmed offline worker (valid RFC3339 LastSeen) still blocks MarkRemoved.
	app2 := newPayloadTestApp(t, nil)
	if _, err := app2.store.UpsertFleetDevice(store.FleetDevice{
		Name:     "offline-confirmed",
		Kind:     "worker",
		Status:   "offline",
		LastSeen: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
		Services: []string{"honeygain"},
	}); err != nil {
		t.Fatal(err)
	}
	worker2, err := app2.store.UpsertFleetHeartbeat(store.FleetDevice{
		Name:     "garage",
		Kind:     "worker",
		Status:   "online",
		Services: []string{"honeygain"},
	})
	if err != nil {
		t.Fatal(err)
	}
	app2.afterRemoteRemove(worker2.ID, "honeygain")
	if removed, err := app2.store.RemovedSlugs(); err != nil || removed["honeygain"] {
		t.Fatalf("previously confirmed offline worker must block MarkRemoved: removed=%v err=%v", removed, err)
	}
}
