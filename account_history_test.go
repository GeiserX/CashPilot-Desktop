package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/collectors"
	"github.com/GeiserX/CashPilot-Desktop/internal/incomeexport"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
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
				if r.Header.Get("Authorization") != fmt.Sprintf("Bearer worker-%d", len(batches)) {
					t.Error("wrong confirmed source")
				}
				batches = append(batches, b)
				mu.Unlock()
				fmt.Fprintf(w, `{"status":"ok","imported":%d}`, len(b.Readings))
			}))
			defer server.Close()
			for source, login := range []string{"one@example.test", tc.second} {
				app := newAppUnderTest(t)
				for day := 0; day < 3; day++ {
					readAccount(t, app, login, float64(10+day), day-2)
				}
				summary := app.computeEarningsSummary(app.store.ListLatestEarnings())
				if summary.Total != 12 || summary.Daily[len(summary.Daily)-1].Amount+summary.Daily[len(summary.Daily)-2].Amount != 2 {
					t.Fatalf("incorrect local summary %+v", summary)
				}
				publishTestPairing(t, app.App, server.URL, fmt.Sprintf("worker-%d", source))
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
			combined := newAppUnderTest(t)
			for _, batch := range batches {
				for _, row := range batch.Readings {
					id := row.ID
					if tc.name == "owner linked" {
						id = batches[0].Readings[0].ID
					}
					seedEarnings(t, combined.store, store.EarningsRecord{
						AccountID: id, Platform: row.Slug, Currency: "USD", Balance: row.Balance, CreatedAt: row.Day + "T10:00:00Z",
					})
				}
			}
			result := combined.computeEarningsSummary(combined.store.ListLatestEarnings())
			balance := result.Total
			earned := result.Daily[len(result.Daily)-1].Amount + result.Daily[len(result.Daily)-2].Amount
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

func TestAccountImportUpgradeRetryRestart(t *testing.T) {
	app := newAppUnderTest(t)
	seedEarnings(t, app.store, store.EarningsRecord{Platform: "honeygain", Balance: 99, Currency: "USD"})
	readAccount(t, app, "a@example.test", 10, 0)
	var capable atomic.Bool
	var attempts atomic.Int32
	uploads := make(chan []upstream.ImportReading, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/workers/heartbeat" {
			fmt.Fprintf(w, `{"status":"ok","worker_id":1,"earnings_account_ids":%t}`, capable.Load())
			return
		}
		var body upstream.ImportPayload
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		uploads <- body.Readings
		if capable.Load() && attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(w, `{"status":"ok","imported":%d}`, len(body.Readings))
	}))
	defer srv.Close()
	publishTestPairing(t, app.App, srv.URL, "own-key")
	send := func() { app.sendUpstream(app.ctx, &upstream.Client{HTTP: srv.Client()}, srv.URL, "shared") }
	next := func() upstream.ImportReading {
		t.Helper()
		send()
		select {
		case rows := <-uploads:
			if len(rows) != 1 {
				t.Fatalf("expected one upload, got %+v", rows)
			}
			return rows[0]
		default:
			t.Fatal("missing import")
		}
		return upstream.ImportReading{}
	}
	if row := next(); row.AccountID != "" || row.Balance != 99 {
		t.Fatalf("legacy row changed: %+v", row)
	}
	send()
	if len(uploads) != 0 {
		t.Fatal("identified row reached old server")
	}
	capable.Store(true)
	failed := next()
	if failed.AccountID == "" || failed.Balance != 10 {
		t.Fatalf("unexpected new row: %+v", failed)
	}
	if retry := next(); !reflect.DeepEqual(retry, failed) {
		t.Fatalf("retry changed: %+v", retry)
	}
	st, err := store.Open(app.cfg.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	app.store = st
	app.collectors = collectors.NewRegistry(st, collectors.WithHTTPClient(app.Providers.Client()))
	send()
	if len(uploads) != 0 {
		t.Fatal("repeated acknowledged import after reopen")
	}
	readAccount(t, app, "b@example.test", 100, 0)
	if row := next(); row.AccountID == failed.AccountID || row.AccountID == "" || row.Balance != 100 {
		t.Fatalf("second account: %+v", row)
	}
	readAccount(t, app, "a@example.test", 11, 0)
	if row := next(); row.AccountID != failed.AccountID || row.Balance != 11 {
		t.Fatalf("same-day update lost identity: %+v", row)
	}
	if got := app.computeEarningsSummary(st.ListLatestEarnings()).Total; got != 111 {
		t.Fatalf("current balance %g, want 111 excluding legacy", got)
	}
}

func TestAccountExportKeepsSettlementSeparate(t *testing.T) {
	app := newAppUnderTest(t)
	for i, values := range [][2]float64{{10, 100}, {11, 101}, {1, 102}, {2, 103}} {
		readAccount(t, app, "a@example.test", values[0], i-3)
		readAccount(t, app, "b@example.test", values[1], i-3)
	}
	rate := 1.
	payout, err := app.store.AddPayout(store.Payout{Platform: "honeygain", Amount: 10, Currency: "USD", FxRateUSD: &rate})
	if err != nil {
		t.Fatal(err)
	}
	closes, err := app.store.ListIncomeDailyReadings("")
	if err != nil || len(closes) != 8 {
		t.Fatalf("got %d closes, %v", len(closes), err)
	}
	out, err := incomeexport.BuildCSV(app.ctx, incomeexport.Input{Readings: closes, Payouts: []store.Payout{payout}, Currency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(bytes.NewReader(out.Data)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	totals := map[string]float64{}
	for _, row := range rows[1:] {
		amount, err := strconv.ParseFloat(row[5], 64)
		if err != nil {
			t.Fatal(err)
		}
		totals[row[2]] += amount
	}
	if len(rows) != 7 || totals["earned"] != 5 || totals["payout"] != 10 {
		t.Fatalf("settlement double counted or cross-account delta: %s", out.Data)
	}
}

func TestPoolAccountReturnKeepsSeparateBaselines(t *testing.T) {
	app := newAppUnderTest(t)
	// The configured pool balance stays address-specific. Each account can
	// earn while a different address is being read.
	const slug = "supportxmr"
	for day := 0; day < 2; day++ {
		for i, addr := range []string{"first", "second"} {
			rec := store.EarningsRecord{Platform: slug, Currency: "USD", Balance: float64(10 + day + 90*i), CreatedAt: atUTC(time.Now().UTC().AddDate(0, 0, day-1), 10), PoolAddressHash: testPoolAddressHash(addr)}
			if _, _, err := app.store.SaveEarningsIfCredentialsMatch(rec, rec.PoolAddressHash, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := app.store.SaveCredentials(slug, map[string]string{"SUPPORTXMR_ADDRESS": "first"}); err != nil {
		t.Fatal(err)
	}
	summary := app.computeEarningsSummary(app.store.ListLatestEarnings())
	if summary.Total != 11 || summary.Today != 2 || len(summary.Accounts) != 2 {
		t.Fatalf("pool total %g, earned %g, accounts %+v", summary.Total, summary.Today, summary.Accounts)
	}
	for _, r := range historyReadings(app.store.ListDailyBalances(3)) {
		if r.AccountID == "" || r.AccountID == testPoolAddressHash("first") || r.AccountID == testPoolAddressHash("second") {
			t.Fatal("pool identity missing or derived from address")
		}
	}
}
