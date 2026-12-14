package main

import (
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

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

// A node that runs before it is on an account (MystNodes) is in use only once
// every account field is saved: an email alone is not enough.
func TestANodeNeedsEveryAccountField(t *testing.T) {
	app := newPayloadTestApp(t, []store.Deployment{{Slug: "mysterium", ContainerID: "c1", Name: "cashpilot-mysterium", Image: "img", Status: "running", Runtime: "existing-docker"}})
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
