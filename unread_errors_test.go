package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/config"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

func unreadApp(t *testing.T) *App {
	t.Helper()
	t.Setenv("CASHPILOT_DESKTOP_DATA_DIR", t.TempDir())
	cfg, err := config.NewManager()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cat, err := catalog.LoadEmbedded(serviceFiles)
	if err != nil {
		t.Fatal(err)
	}
	provider := stubProvider{}
	return &App{ctx: context.Background(), cfg: cfg, catalog: cat, store: st, runtime: provider, services: services.NewManager(provider, cat, st)}
}

// A database from before the fix holds the error a Collect on a service with no
// balance reader saved: "Collector for proxybase-xyz is not ported yet". No retry and
// no login clears it, yet the dashboard showed it as "No reading" with a "Fix
// credentials" button, and the bell and the Alerts list counted it, for as long as the
// row was the latest. Those rows are not shown any more. A balance read before stays,
// and an error of a service that has a reader is a real one and stays too.
func TestAnOldNoReaderErrorIsNotShownAndRealReadingsStay(t *testing.T) {
	app := unreadApp(t)
	save := func(r store.EarningsRecord) {
		t.Helper()
		if _, err := app.store.SaveEarnings(r); err != nil {
			t.Fatal(err)
		}
	}
	// golem has no reader today; a balance it had stays, the error after it goes.
	save(store.EarningsRecord{Platform: "golem", Balance: 4.2, Currency: "USD"})
	save(store.EarningsRecord{Platform: "golem", Currency: "USD", Error: "Collector for golem is not ported yet"})
	save(store.EarningsRecord{Platform: "proxybase-xyz", Currency: "USD", Error: "Collector for proxybase-xyz is not ported yet"})
	save(store.EarningsRecord{Platform: "honeygain", Currency: "USD", Error: "Honeygain login failed"})

	state, err := app.GetAppState()
	if err != nil {
		t.Fatal(err)
	}
	byPlatform := map[string]store.EarningsRecord{}
	for _, r := range state.Earnings {
		byPlatform[r.Platform] = r
	}
	if _, ok := byPlatform["proxybase-xyz"]; ok {
		t.Errorf("the old no-reader error is still on the dashboard: %+v", byPlatform["proxybase-xyz"])
	}
	if got, ok := byPlatform["golem"]; !ok || got.Error != "" || got.Balance != 4.2 {
		t.Errorf("golem: want its last balance 4.2 kept, got %+v (shown %v)", got, ok)
	}
	if got := byPlatform["honeygain"]; got.Error == "" {
		t.Errorf("a service with a reader keeps its real error, got %+v", got)
	}
	for _, n := range state.Notifications {
		if strings.Contains(n.Message, "not ported") {
			t.Errorf("the bell still counts an old no-reader error: %+v", n)
		}
	}
}

// Pressing Collect on a service with no reader says so, and where to look instead
// fits the service: ProxyBase Markets sellers have no web account (its catalog entry
// says so), so they are not sent to a website or app that does not exist.
func TestCollectOnAServiceWithNoReaderSaysWhereToLookForThatProvider(t *testing.T) {
	app := unreadApp(t)
	app.collectors = fakeCollectorsNoReader{}
	_, err := app.CollectService("proxybase-xyz")
	if err == nil || err.Error() != i18n.T("go.collectors.noReaderNoAccount", "name", "ProxyBase Markets") {
		t.Errorf("ProxyBase Markets: got %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "website or app") {
		t.Errorf("ProxyBase Markets has no seller web account; got %q", err)
	}
	_, err = app.CollectService("packetshare")
	if err == nil || err.Error() != i18n.T("go.collectors.noReaderAccount", "name", "PacketShare") {
		t.Errorf("PacketShare: got %v", err)
	}
	if got := app.store.ListLatestEarnings(); len(got) != 0 {
		t.Errorf("nothing is saved for a service with no reader, got %+v", got)
	}
}

// fakeCollectorsNoReader reads nothing.
type fakeCollectorsNoReader struct{}

func (fakeCollectorsNoReader) CollectSaved(context.Context, string, map[string]string) (store.EarningsRecord, error) {
	panic("a service with no reader must not reach a collector")
}
func (fakeCollectorsNoReader) Supports(string) bool { return false }

var _ = runtime.Status{}

// Older versions saved, for Earn.fm and Repocket, the message that a build setting was
// missing: "CASHPILOT_EARNFM_SUPABASE_ANON_KEY must be configured to collect Earn.fm
// earnings", in the language the app ran in. Those services do have a reader, so the
// rows passed the no-reader filter and kept naming a variable the user cannot set, on
// the dashboard and in the bell. They now read as today's explanation. A real error
// from the provider stays as it was saved.
func TestOldMissingKeyErrorsReadAsTodaysExplanation(t *testing.T) {
	app := unreadApp(t)
	save := func(r store.EarningsRecord) {
		t.Helper()
		if _, err := app.store.SaveEarnings(r); err != nil {
			t.Fatal(err)
		}
	}
	save(store.EarningsRecord{Platform: "earnfm", Currency: "USD", Error: "CASHPILOT_EARNFM_SUPABASE_ANON_KEY must be configured to collect Earn.fm earnings"})
	// Saved while the app ran in Spanish.
	save(store.EarningsRecord{Platform: "repocket", Currency: "USD", Error: "Hay que configurar CASHPILOT_REPOCKET_FIREBASE_KEY para recoger las ganancias de Repocket"})
	save(store.EarningsRecord{Platform: "honeygain", Currency: "USD", Error: "Honeygain login failed"})

	state, err := app.GetAppState()
	if err != nil {
		t.Fatal(err)
	}
	byPlatform := map[string]store.EarningsRecord{}
	for _, r := range state.Earnings {
		byPlatform[r.Platform] = r
	}
	want := map[string]string{
		"earnfm":   i18n.T("go.collectors.readerUnavailable", "provider", "Earn.fm"),
		"repocket": i18n.T("go.collectors.readerUnavailable", "provider", "Repocket"),
	}
	for platform, msg := range want {
		if got := byPlatform[platform].Error; got != msg {
			t.Errorf("%s: want today's explanation %q, got %q", platform, msg, got)
		}
	}
	if got := byPlatform["honeygain"].Error; got != "Honeygain login failed" {
		t.Errorf("a real provider error must stay as saved, got %q", got)
	}
	for _, n := range state.Notifications {
		if strings.Contains(n.Message, "CASHPILOT_") {
			t.Errorf("the bell still names a build setting: %+v", n)
		}
	}
}

// Only each service's own old missing-key message is translated. A real Earn.fm
// error stays as saved, and so does a Repocket key named on an Earn.fm row.
func TestARealProviderErrorIsNotTranslated(t *testing.T) {
	for _, saved := range []string{
		"Earn.fm login failed: invalid email or password",
		"CASHPILOT_REPOCKET_FIREBASE_KEY must be configured to collect Repocket earnings",
	} {
		app := unreadApp(t)
		if _, err := app.store.SaveEarnings(store.EarningsRecord{Platform: "earnfm", Currency: "USD", Error: saved}); err != nil {
			t.Fatal(err)
		}
		got := app.latestEarnings()
		if len(got) != 1 || got[0].Error != saved {
			t.Errorf("an Earn.fm row saved as %q changed: %+v", saved, got)
		}
	}
}

// While joined, this Desktop collects nothing by hand (CollectService refuses), so
// it can read no balance itself: it says so with an empty list. Nil stays the answer
// of an older backend that does not say, and the frontend keeps every Collect then.
func TestAJoinedDesktopSendsAnEmptyReaderList(t *testing.T) {
	app := unreadApp(t)
	state, err := app.GetAppState()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.BalanceReaders) == 0 {
		t.Fatalf("not joined: want the readers listed, got %v", state.BalanceReaders)
	}
	if err := app.cfg.Update(func(c *config.AppConfig) { c.Mode = config.ModeFollower; c.UpstreamURL = "http://192.168.1.10:8080" }); err != nil {
		t.Fatal(err)
	}
	state, err = app.GetAppState()
	if err != nil {
		t.Fatal(err)
	}
	if state.BalanceReaders == nil || len(state.BalanceReaders) != 0 {
		t.Errorf("joined: want an empty, non-nil list, got %#v", state.BalanceReaders)
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"balanceReaders":[]`) {
		t.Errorf("joined: the frontend must receive [], not null")
	}
}

// Only the exact old texts are rewritten: the English one older builds hardcoded,
// and its translation in every language the app ran in. Another error that happens
// to name the same setting stays as saved.
func TestOnlyTheExactOldMissingKeyTextsAreRewritten(t *testing.T) {
	old := map[string]string{
		"earnfm":   "CASHPILOT_EARNFM_SUPABASE_ANON_KEY must be configured to collect Earn.fm earnings",
		"repocket": "Чтобы собирать заработок Repocket, нужно настроить CASHPILOT_REPOCKET_FIREBASE_KEY",
	}
	for platform, saved := range old {
		app := unreadApp(t)
		if _, err := app.store.SaveEarnings(store.EarningsRecord{Platform: platform, Currency: "USD", Error: saved}); err != nil {
			t.Fatal(err)
		}
		if got := app.latestEarnings(); len(got) != 1 || strings.Contains(got[0].Error, "CASHPILOT_") {
			t.Errorf("%s: the old text %q was not rewritten: %+v", platform, saved, got)
		}
	}
	for _, saved := range []string{
		"CASHPILOT_EARNFM_SUPABASE_ANON_KEY was rejected by Supabase (401)",
		"Earn.fm said: CASHPILOT_EARNFM_SUPABASE_ANON_KEY must be configured to collect Earn.fm earnings (retry later)",
	} {
		app := unreadApp(t)
		if _, err := app.store.SaveEarnings(store.EarningsRecord{Platform: "earnfm", Currency: "USD", Error: saved}); err != nil {
			t.Fatal(err)
		}
		if got := app.latestEarnings(); len(got) != 1 || got[0].Error != saved {
			t.Errorf("another error naming the setting changed: %q -> %+v", saved, got)
		}
	}
}
