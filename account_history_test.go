package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/upstream"
)

func readAccount(t *testing.T, app *appUnderTest, login string, amount float64, offset int) {
	t.Helper()
	creds := map[string]string{"HONEYGAIN_EMAIL": login, "HONEYGAIN_PASSWORD": "dummy-password"}
	if err := app.store.SaveCredentials("honeygain", creds); err != nil {
		t.Fatal(err)
	}
	app.Providers.SetBalance("honeygain", amount)
	row, err := app.collectors.CollectSaved(app.ctx, "honeygain", creds)
	if err != nil || row.Error != "" || row.Balance != amount {
		t.Fatalf("collect %+v %v", row, err)
	}
	// Date the fake provider's response without waiting for three UTC midnights.
	db, err := sql.Open("sqlite", filepath.Join(app.cfg.DataDir(), "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("UPDATE earnings SET created_at=? WHERE id=(SELECT max(id) FROM earnings)", atUTC(time.Now().UTC().AddDate(0, 0, offset), 10)); err != nil {
		t.Fatal(err)
	}
}

type accountBatch struct {
	Client   string `json:"client_id"`
	Readings []struct {
		ID      string  `json:"account_id"`
		Slug    string  `json:"slug"`
		Day     string  `json:"date"`
		Balance float64 `json:"balance"`
	} `json:"readings"`
}

func TestAccountHistoryTwoSources(t *testing.T) {
	for _, tc := range []struct {
		name, second    string
		balance, earned float64
	}{
		{"owner linked", "one@example.test", 12, 2},
		{"distinct", "two@example.test", 24, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var batches []accountBatch
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/workers/heartbeat" {
					fmt.Fprint(w, `{"status":"ok","worker_id":1,"earnings_account_ids":true}`)
					return
				}
				body, _ := io.ReadAll(r.Body)
				var b accountBatch
				if err := json.Unmarshal(body, &b); err != nil {
					t.Error(err)
				}
				for _, bad := range []string{"@", "dummy-password", "source", "pool_address_hash"} {
					if strings.Contains(string(body), bad) {
						t.Errorf("private or server-owned field %s", bad)
					}
				}
				mu.Lock()
				batches = append(batches, b)
				mu.Unlock()
				fmt.Fprintf(w, `{"status":"ok","imported":%d}`, len(b.Readings))
			}))
			defer server.Close()
			for _, login := range []string{"one@example.test", tc.second} {
				app := newAppUnderTest(t)
				for day := 0; day < 3; day++ {
					readAccount(t, app, login, float64(10+day), day-2)
				}
				publishTestPairing(t, app.App, server.URL, "own-key")
				app.sendUpstream(context.Background(), &upstream.Client{HTTP: server.Client()}, server.URL, "shared")
			}
			mu.Lock()
			defer mu.Unlock()
			if len(batches) != 2 {
				t.Fatalf("got %d imports, want two", len(batches))
			}
			valid := regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$")
			for _, b := range batches {
				if len(b.Readings) != 3 {
					t.Fatalf("lost daily closes: %+v", b)
				}
				for i, row := range b.Readings {
					if !valid.MatchString(row.ID) || row.ID != b.Readings[0].ID || row.Balance != float64(10+i) || row.Slug != "honeygain" {
						t.Fatalf("missing stable per-reading account identity or wrong close: %+v", row)
					}
				}
			}
			if batches[0].Readings[0].ID == batches[1].Readings[0].ID {
				t.Fatal("two installations shared a local identity")
			}
			// Only the server knows the owner's decision. Check what the actual
			// payloads represent under each explicit grouping, never infer a link.
			groups := map[int]accountBatch{}
			for i, b := range batches {
				if tc.name == "owner linked" {
					i = 0
				}
				groups[i] = b
			}
			var balance, earned float64
			for _, b := range groups {
				balance += b.Readings[2].Balance
				earned += b.Readings[2].Balance - b.Readings[0].Balance
			}
			if balance != tc.balance || earned != tc.earned {
				t.Fatalf("got %g balance, %g earned", balance, earned)
			}
		})
	}
}

func TestAccountSwitchPreservesBothDailyCloses(t *testing.T) {
	app := newAppUnderTest(t)
	for _, day := range []int{-1, 0} {
		readAccount(t, app, "one@example.test", float64(11+day), day)
		readAccount(t, app, "two@example.test", float64(101+day), day)
	}
	if got := len(app.store.ListDailyBalances(10)); got != 4 {
		t.Fatalf("%d closes, want 4", got)
	}
	if got := app.computeEarningsSummary(app.store.ListLatestEarnings()).Today; got != 2 {
		t.Fatalf("earned %g, want 2", got)
	}
}
