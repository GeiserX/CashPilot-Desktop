package main

import (
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
)

// "Collect balance now" on a service CashPilotClub has no balance reader for (ProxyBase
// Markets) used to save an error row: the dashboard then counted it under Needs
// attention, offered "Fix credentials" for a service with no credentials, and kept an
// alert, all for something no retry and no login can change. The button now answers
// with what to do instead, and nothing is saved.
func TestCollectServiceWithoutAReaderSavesNoErrorRow(t *testing.T) {
	app := newAppUnderTest(t)
	const slug = "proxybase-xyz"
	if _, ok := app.catalog.Get(slug); !ok {
		t.Fatalf("%s is missing from the shipped catalog, so this test proves nothing", slug)
	}
	if app.collectors.Supports(slug) {
		t.Fatalf("%s has a balance reader now; pick a service without one", slug)
	}
	_, err := app.CollectService(slug)
	if err == nil || err.Error() != i18n.T("go.collectors.noReader") {
		t.Fatalf("CollectService(%s) error = %v, want %q", slug, err, i18n.T("go.collectors.noReader"))
	}
	for _, record := range app.store.ListLatestEarnings() {
		if record.Platform == slug {
			t.Errorf("a reading was saved for a service with no reader: %+v", record)
		}
	}
	state, err := app.GetAppState()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range state.Notifications {
		if strings.Contains(n.Title, slug) || strings.Contains(n.Message, i18n.T("go.collectors.noReader")) {
			t.Errorf("an alert was left for it: %+v", n)
		}
	}
}
