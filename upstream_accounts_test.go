package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/filelock"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
	"github.com/GeiserX/CashPilot-Desktop/internal/upstream"
)

// saveAccountReading stores a successful reading under the local account that
// handle resolves to.
func saveAccountReading(t *testing.T, app *App, platform, handle string, balance float64) store.EarningsRecord {
	t.Helper()
	row, _, err := app.store.SaveEarningsIfCredentialsMatch(store.EarningsRecord{Platform: platform, Balance: balance, Currency: "USD"}, handle, nil)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func pendingAccountReadings(t *testing.T, app *App, target string) int {
	t.Helper()
	rows, _, err := app.store.PendingAccountBalances(target, "desktop", upstreamHistoryDays)
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

func TestAccountHistoryIsImportedThenConfirmed(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	first := saveAccountReading(t, app, "honeygain", "a@example.com", 10)
	saveAccountReading(t, app, "honeygain", "b@example.com", 20)
	stub := newImportStub(t)

	app.pushAccountHistory(context.Background(), testImportClient(stub), stub.URL+"/", "desktop", "own-key", "")

	got := stub.readings()
	if len(got) != 2 {
		t.Fatalf("imported %d readings, want both accounts: %+v", len(got), got)
	}
	ids := map[string]bool{}
	for _, r := range got {
		ids[r.AccountID] = true
	}
	if !ids[first.AccountID] || len(ids) != 2 {
		t.Fatalf("the readings lost their account IDs: %+v", got)
	}
	if n := pendingAccountReadings(t, app, stub.URL); n != 0 {
		t.Fatalf("%d readings still pending after a complete import", n)
	}

	// Nothing new: the next heartbeat posts nothing.
	app.pushAccountHistory(context.Background(), testImportClient(stub), stub.URL, "desktop", "own-key", "")
	if n := len(stub.received()); n != 1 {
		t.Fatalf("%d imports, want 1", n)
	}
}

func TestAccountHistorySkippedProvidersStillConfirm(t *testing.T) {
	// The server imports what it knows and names the provider it skipped. The
	// skipped readings are not retried forever.
	app := newPayloadTestApp(t, nil)
	saveAccountReading(t, app, "honeygain", "a@example.com", 10)
	saveAccountReading(t, app, "a-provider-the-server-lacks", "a@example.com", 5)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(upstream.ImportResponse{Status: "ok", Imported: 1, Skipped: []string{"a-provider-the-server-lacks"}})
	}))
	t.Cleanup(srv.Close)

	app.pushAccountHistory(context.Background(), &upstream.Client{HTTP: srv.Client()}, srv.URL, "desktop", "own-key", "")
	if n := pendingAccountReadings(t, app, srv.URL); n != 0 {
		t.Fatalf("a skipped provider was retried: %d pending", n)
	}
}

func TestAccountHistoryIsKeptWhenTheImportFails(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	saveAccountReading(t, app, "honeygain", "a@example.com", 10)
	stub := newImportStub(t)
	stub.mu.Lock()
	stub.status = http.StatusInternalServerError
	stub.mu.Unlock()

	app.pushAccountHistory(context.Background(), testImportClient(stub), stub.URL, "desktop", "own-key", "")
	if len(stub.received()) != 1 {
		t.Fatal("the import was not attempted")
	}
	if n := pendingAccountReadings(t, app, stub.URL); n != 1 {
		t.Fatalf("a failed import was recorded as done: %d pending", n)
	}
}

func TestAccountHistoryIsKeptWhenTheServerTakesLess(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	saveAccountReading(t, app, "honeygain", "a@example.com", 10)
	saveAccountReading(t, app, "repocket", "a@example.com", 5)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(upstream.ImportResponse{Status: "ok", Imported: 1})
	}))
	t.Cleanup(srv.Close)

	app.pushAccountHistory(context.Background(), &upstream.Client{HTTP: srv.Client()}, srv.URL, "desktop", "own-key", "")
	if n := pendingAccountReadings(t, app, srv.URL); n != 2 {
		t.Fatalf("a partial import was recorded as done: %d pending", n)
	}
}

func TestAccountHistoryStopsWhenThePairingChanged(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	saveAccountReading(t, app, "honeygain", "a@example.com", 10)
	stub := newImportStub(t)

	app.pushAccountHistory(context.Background(), testImportClient(stub), stub.URL, "desktop", "own-key", "an older revision")
	if n := len(stub.received()); n != 0 {
		t.Fatalf("posted %d imports for a pairing that is no longer current", n)
	}
	if n := pendingAccountReadings(t, app, stub.URL); n != 1 {
		t.Fatalf("%d pending, want the reading kept", n)
	}
}

func TestAccountHistoryWaitsForTheOtherImporter(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	saveAccountReading(t, app, "honeygain", "a@example.com", 10)
	release, ok := filelock.Acquire(context.Background(), filepath.Join(app.cfg.DataDir(), "account-import.lock"), 0)
	if !ok {
		t.Fatal("could not take the import lock")
	}
	defer release()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	t.Cleanup(srv.Close)

	app.pushAccountHistory(context.Background(), &upstream.Client{HTTP: srv.Client()}, srv.URL, "desktop", "own-key", "")
	if calls.Load() != 0 {
		t.Fatal("imported while another importer held the lock")
	}
}

func TestAccountHistoryWithNothingToSendPostsNothing(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	stub := newImportStub(t)
	app.pushAccountHistory(context.Background(), testImportClient(stub), stub.URL, "desktop", "own-key", "")
	if n := len(stub.received()); n != 0 {
		t.Fatalf("posted %d imports with no readings", n)
	}
}
