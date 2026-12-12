package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/collectors"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// recordingChecker wraps the real registry and keeps what each test was given.
type recordingChecker struct {
	collectorRegistry
	real  credentialChecker
	calls []map[string]string
}

func (r *recordingChecker) CheckCredentials(ctx context.Context, slug string, creds map[string]string) collectors.CheckResult {
	r.calls = append(r.calls, maps.Clone(creds))
	return r.real.CheckCredentials(ctx, slug, creds)
}

func credentialCheckApp(t *testing.T) (*appUnderTest, *recordingChecker, *time.Time) {
	t.Helper()
	app := newAppUnderTest(t)
	rec := &recordingChecker{collectorRegistry: app.collectors, real: app.collectors.(credentialChecker)}
	app.collectors = rec
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	old := credentialCheckNow
	t.Cleanup(func() { credentialCheckNow = old })
	credentialCheckNow = func() time.Time { return now }
	return app, rec, &now
}

func TestCredentialCheckAcceptsAWorkingLogin(t *testing.T) {
	app, _, _ := credentialCheckApp(t)
	before := app.Providers.Hits("honeygain")
	got, err := app.TestServiceCredentials("honeygain", map[string]string{"HONEYGAIN_EMAIL": "a@example.com", "HONEYGAIN_PASSWORD": "pw"})
	if err != nil || got.Outcome != collectors.CheckOK {
		t.Fatalf("outcome %+v, err %v; want ok", got, err)
	}
	if app.Providers.Hits("honeygain") == before {
		t.Fatal("the check never asked the provider")
	}
}

func TestCredentialCheckSavesNothing(t *testing.T) {
	app, _, _ := credentialCheckApp(t)
	creds := func() map[string]string {
		c, err := app.store.GetCredentials("honeygain")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	earnings := func() []store.EarningsRecord { return app.store.ListLatestEarnings() }
	credsBefore, earningsBefore := creds(), len(earnings())
	if _, err := app.TestServiceCredentials("honeygain", map[string]string{"HONEYGAIN_EMAIL": "a@example.com", "HONEYGAIN_PASSWORD": "pw"}); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(creds(), credsBefore) {
		t.Fatalf("the check saved credentials: %v", creds())
	}
	if n := len(earnings()); n != earningsBefore {
		t.Fatalf("the check wrote %d earnings rows", n-earningsBefore)
	}
}

func TestCredentialCheckUsesTheSavedSecretForABlankField(t *testing.T) {
	app, rec, _ := credentialCheckApp(t)
	if err := app.store.SaveCredentials("honeygain", map[string]string{"HONEYGAIN_EMAIL": "old@example.com", "HONEYGAIN_PASSWORD": "saved-pw"}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.TestServiceCredentials("honeygain", map[string]string{"HONEYGAIN_EMAIL": "new@example.com", "HONEYGAIN_PASSWORD": ""}); err != nil {
		t.Fatal(err)
	}
	if len(rec.calls) != 1 {
		t.Fatalf("%d checks, want 1", len(rec.calls))
	}
	if got := rec.calls[0]; got["HONEYGAIN_EMAIL"] != "new@example.com" || got["HONEYGAIN_PASSWORD"] != "saved-pw" {
		t.Fatalf("checked %v; want the typed email with the saved password", got)
	}
}

func TestCredentialCheckCooldown(t *testing.T) {
	app, rec, now := credentialCheckApp(t)
	form := map[string]string{"HONEYGAIN_EMAIL": "a@example.com", "HONEYGAIN_PASSWORD": "pw"}
	if _, err := app.TestServiceCredentials("honeygain", form); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(5 * time.Second)
	hits := app.Providers.Hits("honeygain")
	got, err := app.TestServiceCredentials("honeygain", form)
	if err != nil || got.Outcome != collectors.CheckCooldown || got.RetryAfter != 15 {
		t.Fatalf("second test 5 s later: %+v, %v; want cooldown with 15 s left", got, err)
	}
	if len(rec.calls) != 1 || app.Providers.Hits("honeygain") != hits {
		t.Fatal("a test inside the cooldown reached the provider")
	}
	// Another service has its own cooldown.
	if got, _ := app.TestServiceCredentials("vast-ai", map[string]string{"VAST_API_KEY": "k"}); got.Outcome == collectors.CheckCooldown {
		t.Fatal("one service's cooldown held another")
	}
	*now = now.Add(15 * time.Second)
	if got, _ := app.TestServiceCredentials("honeygain", form); got.Outcome == collectors.CheckCooldown {
		t.Fatal("still cooling down after 20 s")
	}
}

func TestCredentialCheckRefusesAServiceWithoutASafeCheck(t *testing.T) {
	app, rec, _ := credentialCheckApp(t)
	for _, slug := range []string{"iproyal", "earnapp", "repocket", "storj", "no-such-service"} {
		got, err := app.TestServiceCredentials(slug, map[string]string{"IPROYALPAWNS_EMAIL": "a@example.com", "IPROYALPAWNS_PASSWORD": "pw"})
		if err != nil || got.Outcome != collectors.CheckUnsupported {
			t.Errorf("%s: %+v, %v; want unsupported", slug, got, err)
		}
	}
	if len(rec.calls) != 0 {
		t.Fatalf("%d checks ran for unsupported services", len(rec.calls))
	}
}

func TestCredentialCheckNeverEchoesTheSecret(t *testing.T) {
	app, _, _ := credentialCheckApp(t)
	app.Providers.SetFailing("honeygain", true)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(io.Discard) })
	// An invented value, built at run time so no secret scanner reads it as one.
	typed := strings.Join([]string{"invented", "test", "value"}, "-")
	got, err := app.TestServiceCredentials("honeygain", map[string]string{"HONEYGAIN_EMAIL": "who@example.com", "HONEYGAIN_PASSWORD": typed})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(got)
	for _, secret := range []string{typed, "who@example.com"} {
		if strings.Contains(string(out), secret) || strings.Contains(logs.String(), secret) {
			t.Fatalf("%q leaked: result %s, log %q", secret, out, logs.String())
		}
	}
}

func TestAppStateListsTheCheckableServices(t *testing.T) {
	app, _, _ := credentialCheckApp(t)
	state, err := app.GetAppState()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(state.CredentialChecks, ",") != strings.Join(collectors.CheckSlugs(), ",") || len(state.CredentialChecks) == 0 {
		t.Fatalf("credentialChecks %v", state.CredentialChecks)
	}
}

func TestCredentialCheckSamplesClockUnderLock(t *testing.T) {
	app, _, now := credentialCheckApp(t)
	sampled := false
	credentialCheckNow = func() time.Time {
		sampled = true
		if app.credentialChecks.mu.TryLock() {
			app.credentialChecks.mu.Unlock()
			t.Error("clock sampled before locking the cooldown")
		}
		return *now
	}
	if _, err := app.TestServiceCredentials("honeygain", nil); err != nil || !sampled {
		t.Fatalf("sampled=%t, err=%v", sampled, err)
	}
}
