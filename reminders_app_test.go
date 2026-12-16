package main

import (
	"slices"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/collectors"
	"github.com/GeiserX/CashPilot-Desktop/internal/config"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/obligations"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// pinReminderDay makes "today" a fixed day for the reminders.
func pinReminderDay(t *testing.T, day time.Time) {
	t.Helper()
	prev := reminderNow
	reminderNow = func() time.Time { return day }
	t.Cleanup(func() { reminderNow = prev })
}

func grassDeployment() store.Deployment {
	return store.Deployment{Slug: "grass", ContainerID: "c1", Name: "cashpilot-grass", Image: "img", Status: "running", Runtime: "existing-docker"}
}

// Grass's Stage 2 claim closes on 22 Jan 2027 and warns 60 days ahead.
var grassWarnDay = time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)

func TestRemindersShowForADeployedService(t *testing.T) {
	app := newPayloadTestApp(t, []store.Deployment{grassDeployment()})
	pinReminderDay(t, grassWarnDay)

	view, err := app.GetReminders()
	if err != nil {
		t.Fatal(err)
	}
	if view.Joined || view.Unknown || len(view.Items) != 1 {
		t.Fatalf("got %+v", view)
	}
	it := view.Items[0]
	if it.Slug != "grass" || it.Rule != "claim-stage2-usdc" || it.Due != "2027-01-21" || it.Closes != "2027-01-22" || it.Stage != "d60" || it.URL != "https://app.grass.io/dashboard" {
		t.Fatalf("got %+v", it)
	}
}

func TestRemindersOnlyForServicesSetUp(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	pinReminderDay(t, grassWarnDay)
	view, err := app.GetReminders()
	if err != nil || len(view.Items) != 0 {
		t.Fatalf("nothing is set up, got %+v, %v", view, err)
	}
}

// While joined, the server owns the reminders: none are evaluated, shown or
// acted on here. Joined is Mode follower, and a join or a switch that the other
// process (the window or the background helper) saved holds at the next read.
func TestRemindersSkippedWhileJoined(t *testing.T) {
	app := newPayloadTestApp(t, []store.Deployment{grassDeployment()})
	pinReminderDay(t, grassWarnDay)
	if view, _ := app.GetReminders(); view.Joined || len(view.Items) != 1 {
		t.Fatalf("a lead shows its reminders, got %+v", view)
	}

	// The other process joins, on its own Manager of the same config file.
	other, err := config.NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Update(func(c *config.AppConfig) { c.Mode = config.ModeFollower; c.UpstreamURL = "https://hub.example/" }); err != nil {
		t.Fatal(err)
	}

	view, err := app.GetReminders()
	if err != nil {
		t.Fatal(err)
	}
	if !view.Joined || view.ServerURL != "https://hub.example" || len(view.Items) != 0 {
		t.Fatalf("got %+v", view)
	}
	if _, err := app.ReminderAction("grass", "claim-stage2-usdc", "done", "", 0); err == nil {
		t.Fatal("an action while joined must be refused")
	}
	if rows, _ := app.store.ListObligationState(); len(rows) != 0 {
		t.Fatalf("nothing may be stored while joined, got %+v", rows)
	}

	// Switching back to lead brings the local reminders back.
	if err := other.Update(func(c *config.AppConfig) { c.Mode = config.ModeLead; c.UpstreamURL = "" }); err != nil {
		t.Fatal(err)
	}
	if view, _ := app.GetReminders(); view.Joined || len(view.Items) != 1 {
		t.Fatalf("got %+v", view)
	}
}

// Joined is the mode, not a saved server address: a lead keeps its reminders.
func TestRemindersFollowTheModeNotTheServerAddress(t *testing.T) {
	app := newPayloadTestApp(t, []store.Deployment{grassDeployment()})
	pinReminderDay(t, grassWarnDay)
	if err := app.cfg.Update(func(c *config.AppConfig) { c.Mode = config.ModeLead; c.UpstreamURL = "https://hub.example" }); err != nil {
		t.Fatal(err)
	}
	if view, _ := app.GetReminders(); view.Joined || len(view.Items) != 1 {
		t.Fatalf("a lead shows its reminders, got %+v", view)
	}
}

// A service that an online worker reporting here runs is in use. One that only
// an offline worker runs is not.
func TestRemindersForServicesAnOnlineWorkerRuns(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	pinReminderDay(t, grassWarnDay)
	seen := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := app.store.UpsertFleetDevice(store.FleetDevice{Name: "pc-online", Kind: "worker", Status: "online", LastSeen: seen, Services: []string{"grass"}}); err != nil {
		t.Fatal(err)
	}
	offline, err := app.store.UpsertFleetDevice(store.FleetDevice{Name: "pc-offline", Kind: "worker", Status: "offline", LastSeen: seen, Services: []string{"mysterium"}})
	if err != nil {
		t.Fatal(err)
	}

	view, err := app.GetReminders()
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Items) != 1 || view.Items[0].Slug != "grass" {
		t.Fatalf("want only the online worker's grass, got %+v", view.Items)
	}

	// The same worker online again: its service gets its reminder.
	withTestReferralCatalog(t, app)
	offline.Status = "online"
	if _, err := app.store.UpsertFleetDevice(offline); err != nil {
		t.Fatal(err)
	}
	view, err = app.GetReminders()
	if err != nil {
		t.Fatal(err)
	}
	slugs := map[string]bool{}
	for _, it := range view.Items {
		slugs[it.Slug] = true
	}
	// A running MystNodes node is not on an account until its sign-in is saved
	// (referral.account_fields), and its only reminder is an account claim.
	if !slugs["grass"] || slugs["mysterium"] {
		t.Fatalf("want grass alone while the node has no MystNodes account, got %+v", view.Items)
	}
	if err := app.store.SaveCredentials("mysterium", map[string]string{"MYSTNODES_EMAIL": "someone@example.test", "MYSTNODES_PASSWORD": "not-a-real-password"}); err != nil {
		t.Fatal(err)
	}
	if view, err = app.GetReminders(); err != nil {
		t.Fatal(err)
	}
	slugs = map[string]bool{}
	for _, it := range view.Items {
		slugs[it.Slug] = true
	}
	if !slugs["grass"] || !slugs["mysterium"] {
		t.Fatalf("want grass and mysterium once the node's account is saved, got %+v", view.Items)
	}
}

// A service collected with saved credentials is in use, deployed here or not.
func TestRemindersForAServiceWithSavedCredentials(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	pinReminderDay(t, grassWarnDay)
	if err := app.store.SaveCredentials("grass", map[string]string{"GRASS_ACCESS_TOKEN": "x"}); err != nil {
		t.Fatal(err)
	}
	view, err := app.GetReminders()
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Items) != 1 || view.Items[0].Slug != "grass" {
		t.Fatalf("want grass from its saved credentials, got %+v", view.Items)
	}
}

// A saved row is not enough: only a complete credential set makes a service
// in use, as on the web. A blank save does not; a complete one does.
func TestRemindersNeedACompleteCredentialSet(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	pinReminderDay(t, grassWarnDay)
	if err := app.store.SaveCredentials("grass", map[string]string{"GRASS_ACCESS_TOKEN": "   "}); err != nil {
		t.Fatal(err)
	}
	if inUse(t, app, "grass") {
		t.Fatal("a blank saved credential must not make grass in use")
	}
	if err := app.store.SaveCredentials("grass", map[string]string{"GRASS_ACCESS_TOKEN": "x"}); err != nil {
		t.Fatal(err)
	}
	if !inUse(t, app, "grass") {
		t.Fatal("a complete saved credential set must make grass in use")
	}
}

func inUse(t *testing.T, app *App, slug string) bool {
	t.Helper()
	facts, _, err := app.reminderFacts(app.eligibility())
	if err != nil {
		t.Fatal(err)
	}
	_, ok := facts[slug]
	return ok
}

// A removal keeps the saved credentials, so they alone must not keep a removed
// service in use for ever. A balance above 0 still would (the inactivity clock);
// a deploy or a save from the form adds it again.
func TestARemovedServiceIsNotInUseThroughItsCredentials(t *testing.T) {
	under := newAppUnderTest(t)
	under.Providers.SetBalance("honeygain", 0)
	app := under.App
	creds := map[string]string{"HONEYGAIN_EMAIL": "someone@example.test", "HONEYGAIN_PASSWORD": "not-a-real-password"}
	if _, err := app.DeployService("honeygain", creds, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !inUse(t, app, "honeygain") {
		t.Fatal("deployed with its settings: in use")
	}
	waitFor(t, "the 0 balance from the post-deploy collection", func() bool {
		for _, row := range app.store.ListLatestEarnings() {
			if row.Platform == "honeygain" {
				return true
			}
		}
		return false
	})
	if err := app.RemoveService("honeygain", false, false, ""); err != nil {
		t.Fatal(err)
	}
	if slugs, _ := app.store.CredentialSlugs(); len(slugs) != 1 || slugs[0] != "honeygain" {
		t.Fatalf("the removal keeps the credentials, got %v", slugs)
	}
	if inUse(t, app, "honeygain") {
		t.Fatal("removed with a 0 balance: not in use")
	}
	if _, err := app.DeployService("honeygain", creds, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !inUse(t, app, "honeygain") {
		t.Fatal("deployed again: in use again")
	}
	// Saving its settings from the form adds it back too, as on the web app.
	if err := app.RemoveService("honeygain", false, false, ""); err != nil {
		t.Fatal(err)
	}
	if inUse(t, app, "honeygain") {
		t.Fatal("removed again: not in use")
	}
	if err := app.SaveCredentials("honeygain", creds); err != nil {
		t.Fatal(err)
	}
	if !inUse(t, app, "honeygain") {
		t.Fatal("saved from the form: in use again")
	}
}

// A worker deploy clears a stale removal mark, so it re-adds the service.
func TestAWorkerDeployClearsTheRemovalMark(t *testing.T) {
	app := newLeadApp(t)
	worker := newFakeDockerWorker(t)
	enrolWorker(t, app, "garage", worker.srv.URL, nil)
	if err := app.store.MarkRemoved("plain"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DeployToWorker("plain", WorkerDeployRequest{
		WorkerID: workerID(t, app, "garage"),
		Values:   map[string]string{"TOKEN": "tok-1"},
	}); err != nil {
		t.Fatal(err)
	}
	if removed, err := app.store.RemovedSlugs(); err != nil || removed["plain"] {
		t.Fatalf("deployed on a worker, still marked removed: %v, %v", removed, err)
	}
}

// The credentials are saved before the mark is cleared. A mark that cannot be
// cleared is an event, never a failed save.
func TestASaveWhoseMarkCannotBeClearedStillSaves(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	db := rawDB(t, app.cfg.DataDir())
	if _, err := db.Exec(`DROP TABLE removed_services`); err != nil {
		t.Fatal(err)
	}
	if err := app.SaveCredentials("grass", map[string]string{"GRASS_ACCESS_TOKEN": "x"}); err != nil {
		t.Fatalf("the credentials were saved, and the save failed: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM runtime_events WHERE slug = 'grass' AND event = 'remove_mark_error'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("remove_mark_error events: %d, %v", n, err)
	}
}

// The credentials read returns its error: a store that cannot list them is
// "could not check", never "nothing set up".
func TestRemindersAreUnknownWhenTheCredentialsCannotBeRead(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	pinReminderDay(t, grassWarnDay)
	if err := app.store.SaveCredentials("grass", map[string]string{"GRASS_ACCESS_TOKEN": "x"}); err != nil {
		t.Fatal(err)
	}
	if view, err := app.GetReminders(); err != nil || view.Unknown || len(view.Items) != 1 {
		t.Fatalf("control: readable credentials give grass, got %+v, %v", view, err)
	}
	if _, err := rawDB(t, app.cfg.DataDir()).Exec(`DROP TABLE credentials`); err != nil {
		t.Fatal(err)
	}
	if view := app.reminders(app.eligibility()); !view.Unknown || len(view.Items) != 0 {
		t.Fatalf("want Unknown, got %+v", view)
	}
}

// The fixed-date reminder shows in the bell too, until Done in Money waiting.
func TestDeadlineInTheBellUntilDone(t *testing.T) {
	app := newPayloadTestApp(t, []store.Deployment{grassDeployment()})
	pinReminderDay(t, grassWarnDay)
	i18n.SetLocale("en")
	got := deadlineNotifications(app.reminders(app.eligibility()))
	if len(got) != 1 || got[0].Reminder == nil || got[0].Reminder.Rule != "claim-stage2-usdc" || got[0].Level != "info" {
		t.Fatalf("got %+v", got)
	}
	if got[0].Title != "Grass deadline: Claim your Grass Stage 2 USDC" {
		t.Fatalf("title %q", got[0].Title)
	}
	if got[0].Message != "Due by 2027-01-21. It closes on 2027-01-22, at an hour the provider does not state, so act a day early." {
		t.Fatalf("message %q", got[0].Message)
	}
	// The bell takes the panel's level: warn within 7 days, the last safe day
	// included, and fail on the date itself, which says only that it may be closed.
	pinReminderDay(t, time.Date(2027, 1, 21, 10, 0, 0, 0, time.Local))
	if got := deadlineNotifications(app.reminders(app.eligibility())); len(got) != 1 || got[0].Level != "warning" || got[0].Reminder.Stage != "d0" {
		t.Fatalf("the last safe day: got %+v", got)
	}
	pinReminderDay(t, time.Date(2027, 1, 22, 10, 0, 0, 0, time.Local))
	got = deadlineNotifications(app.reminders(app.eligibility()))
	if len(got) != 1 || got[0].Level != "error" {
		t.Fatalf("the date itself: got %+v", got)
	}
	if got[0].Message != "It closes today, 2027-01-22, at an hour the provider does not state. It may already be closed." {
		t.Fatalf("the date itself: message %q", got[0].Message)
	}
	pinReminderDay(t, grassWarnDay)
	if _, err := app.ReminderAction("grass", "claim-stage2-usdc", "done", "2027-01-22", 0); err != nil {
		t.Fatal(err)
	}
	if got := deadlineNotifications(app.reminders(app.eligibility())); len(got) != 0 {
		t.Fatalf("Done did not clear the bell: %+v", got)
	}
}

// Monthly windows, activity clocks and cash-out stay in Money waiting only.
func TestOnlyFixedDatesReachTheBell(t *testing.T) {
	view := RemindersView{Items: []obligations.Item{
		{Slug: "a", Rule: "pool", Due: "2026-12-31"},
		{Slug: "b", Rule: "cash-out", Kind: obligations.KindCashOut},
		{Slug: "c", Rule: "claim", Due: "2027-01-21", Closes: "2027-01-22"},
	}}
	if got := deadlineNotifications(view); len(got) != 1 || got[0].Reminder.Slug != "c" {
		t.Fatalf("got %+v", got)
	}
}

func TestReminderDoneHidesItAndSticks(t *testing.T) {
	app := newPayloadTestApp(t, []store.Deployment{grassDeployment()})
	pinReminderDay(t, grassWarnDay)

	view, err := app.ReminderAction("grass", "claim-stage2-usdc", "done", "2027-01-22", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Items) != 0 {
		t.Fatalf("Done did not hide it: %+v", view.Items)
	}
	pinReminderDay(t, time.Date(2027, 1, 21, 10, 0, 0, 0, time.Local))
	if view, _ := app.GetReminders(); len(view.Items) != 0 {
		t.Fatalf("a done claim came back: %+v", view.Items)
	}
	if _, err := app.ReminderAction("grass", "claim-stage2-usdc", "explode", "", 0); err == nil {
		t.Fatal("an unknown action must be refused")
	}
}

// The clock reads the store's own earnings history and stores its start.
func TestRemindersReadTheEarningsHistory(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	now := time.Now()
	day := func(n int) string { return now.UTC().AddDate(0, 0, -n).Format(time.RFC3339) }
	for _, r := range []store.EarningsRecord{
		{Platform: "honeygain", Balance: 1, Currency: "USD", CreatedAt: day(150)},
		{Platform: "honeygain", Balance: 2, Currency: "USD", CreatedAt: day(120)},
		{Platform: "honeygain", Balance: 2, Currency: "USD", CreatedAt: day(1)},
	} {
		if _, err := app.store.SaveEarnings(r); err != nil {
			t.Fatal(err)
		}
	}
	pinReminderDay(t, now)

	// Removed, but a balance above 0 keeps the inactivity clock running.
	view, err := app.GetReminders()
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Items) != 1 || view.Items[0].Rule != "keep-active-6-months" || view.Items[0].Stage != "d90" {
		t.Fatalf("got %+v", view.Items)
	}
	start := now.UTC().AddDate(0, 0, -120).Format("2006-01-02")
	if view.Items[0].Occurrence != start {
		t.Fatalf("the clock starts at the last increase %s, got %s", start, view.Items[0].Occurrence)
	}
	rows, err := app.store.ListObligationAnchors()
	if err != nil || len(rows) != 1 || rows[0].Rule != "keep-active-6-months" || rows[0].AnchorAt != start {
		t.Fatalf("the clock start was not stored: %+v, %v", rows, err)
	}
}

// An account switched to starts its own clock, and the account switched away
// from keeps its own when it comes back.
func TestReminderAnchorsBelongToTheAccount(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	now := time.Now()
	day := func(n int) string { return now.UTC().AddDate(0, 0, -n).Format(time.RFC3339) }
	save := func(account string, balance float64, n int) {
		t.Helper()
		if _, err := app.store.SaveEarnings(store.EarningsRecord{Platform: "honeygain", AccountID: account, Balance: balance, Currency: "USD", CreatedAt: day(n)}); err != nil {
			t.Fatal(err)
		}
	}
	anchorOf := func(account string) string {
		t.Helper()
		rows, err := app.store.ListObligationAnchors()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Slug == "honeygain" && r.Rule == "keep-active-6-months" && r.AccountID == account {
				return r.AnchorAt
			}
		}
		return ""
	}
	pinReminderDay(t, now)
	startA := now.UTC().AddDate(0, 0, -120).Format("2006-01-02")

	save("A", 1, 150)
	save("A", 11, 120)
	save("A", 11, 1)
	if _, err := app.GetReminders(); err != nil {
		t.Fatal(err)
	}
	if got := anchorOf("A"); got != startA {
		t.Fatalf("account A's clock start = %q, want %s", got, startA)
	}

	save("B", 100, 0)
	view, err := app.GetReminders()
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range view.Items {
		if item.Rule == "keep-active-6-months" {
			t.Fatalf("account B inherited account A's clock: %+v", item)
		}
	}
	if got := anchorOf("B"); got == startA {
		t.Fatalf("account B's clock start is account A's %s", got)
	}
	if got := anchorOf("A"); got != startA {
		t.Fatalf("switching to B changed account A's clock start to %q", got)
	}

	if _, err := app.store.SaveEarnings(store.EarningsRecord{Platform: "honeygain", AccountID: "A", Balance: 11, Currency: "USD", CreatedAt: now.UTC().Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
	view, err = app.GetReminders()
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Items) != 1 || view.Items[0].Occurrence != startA {
		t.Fatalf("account A did not get its own clock back: %+v", view.Items)
	}
}

// A reminder's title, loss and how-to come from the catalog's translations.
func TestRemindersShowTheCatalogTextInTheUsersLanguage(t *testing.T) {
	app := newPayloadTestApp(t, []store.Deployment{grassDeployment()})
	pinReminderDay(t, grassWarnDay)
	prev := i18n.Current()
	i18n.SetLocale("es")
	t.Cleanup(func() { i18n.SetLocale(prev) })

	svc, _ := app.catalog.Get("grass")
	want := app.catalog.LocalizedOne(svc, "es").Obligations[0]
	if want.Title == svc.Obligations[0].Title {
		t.Fatal("the catalog has no Spanish title for grass's reminder")
	}
	view, err := app.GetReminders()
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Items) != 1 {
		t.Fatalf("got %+v", view)
	}
	if it := view.Items[0]; it.Title != want.Title || it.Loss != want.Loss || it.How != want.How {
		t.Fatalf("got %q / %q / %q, want %q / %q / %q", it.Title, it.Loss, it.How, want.Title, want.Loss, want.How)
	}
}

// The renderers read the same decision as the reminders (AppState.InUse), so a
// referral provider's card shows its signup again once the service is removed.
func TestAppStateInUseFollowsDeployAndRemoval(t *testing.T) {
	under := newAppUnderTest(t)
	under.Providers.SetBalance("honeygain", 0)
	app := under.App
	shown := func() bool {
		t.Helper()
		state, err := app.GetAppState()
		if err != nil {
			t.Fatal(err)
		}
		for _, slug := range state.InUse {
			if slug == "honeygain" {
				return true
			}
		}
		return false
	}
	if shown() || inUse(t, app, "honeygain") {
		t.Fatal("before the deploy: not in use")
	}
	creds := map[string]string{"HONEYGAIN_EMAIL": "someone@example.test", "HONEYGAIN_PASSWORD": "not-a-real-password"}
	if _, err := app.DeployService("honeygain", creds, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !shown() || !inUse(t, app, "honeygain") {
		t.Fatal("deployed: in use for the cards and the reminders")
	}
	if err := app.RemoveService("honeygain", false, false, ""); err != nil {
		t.Fatal(err)
	}
	if shown() || inUse(t, app, "honeygain") {
		t.Fatal("removed with no balance: not in use for the cards and the reminders")
	}
}

// A MystNodes node runs before anyone claims it on mystnodes.com, so a deploy
// alone does not put it on an account: until the account sign-in its catalog
// names (referral.account_fields) is saved, it is not in use and its card keeps
// the referral signup. The web does the same (_off_account).
func TestANodeIsInUseOnlyOnceItsAccountIsSaved(t *testing.T) {
	under := newAppUnderTest(t)
	app := under.App
	withTestReferralCatalog(t, app)
	if _, err := app.DeployService("mysterium", map[string]string{"UI_ADDRESS": "127.0.0.1"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	state, err := app.GetAppState()
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(state.InUse, "mysterium") || inUse(t, app, "mysterium") {
		t.Fatal("deployed with the MystNodes account empty: in use, so the signup is gone")
	}
	account := map[string]string{"MYSTNODES_EMAIL": "someone@example.test", "MYSTNODES_PASSWORD": "not-a-real-password"}
	if err := app.SaveCredentials("mysterium", account); err != nil {
		t.Fatal(err)
	}
	if state, err = app.GetAppState(); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(state.InUse, "mysterium") || !inUse(t, app, "mysterium") {
		t.Fatal("deployed with the MystNodes account saved: not in use")
	}
}

// A misspelt account_fields name could never be saved, and its card would keep
// the signup for ever: every name must resolve to a required collector field.
func TestEveryAccountFieldIsARequiredCollectorField(t *testing.T) {
	cat, err := catalog.LoadEmbedded(serviceFiles)
	if err != nil {
		t.Fatal(err)
	}
	marked := 0
	for _, svc := range cat.List() {
		for _, name := range svc.Referral.AccountFields {
			marked++
			if collectors.AccountFieldKey(svc.Slug, name) == "" {
				t.Errorf("%s: account_fields %q matches no required collector field", svc.Slug, name)
			}
		}
	}
	if marked == 0 {
		t.Fatal("no service names account_fields")
	}
}
