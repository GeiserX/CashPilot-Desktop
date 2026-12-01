package main

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/exchange"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

func incomeExportApp(t *testing.T, frankfurterURL string, dialog func(wailsruntime.SaveDialogOptions) (string, error)) *App {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	cat, err := catalog.LoadEmbedded(serviceFiles)
	if err != nil {
		t.Fatalf("catalog.LoadEmbedded: %v", err)
	}
	return &App{
		ctx:        context.Background(),
		store:      st,
		catalog:    cat,
		exchange:   exchange.NewService(exchange.WithBaseURLs("", frankfurterURL)),
		saveDialog: dialog,
	}
}

func TestExportIncomeCSVWritesDatedFileAndMatchesWebFormat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"base":"USD","rates":{"2026-03-01":{"EUR":0.92},"2026-03-02":{"EUR":0.93}}}`))
	}))
	defer srv.Close()

	outFile := filepath.Join(t.TempDir(), "income.csv")
	var gotOpts wailsruntime.SaveDialogOptions
	app := incomeExportApp(t, srv.URL, func(opts wailsruntime.SaveDialogOptions) (string, error) {
		gotOpts = opts
		return outFile, nil
	})

	usdOne := 1.0
	btcRate := 90000.0
	mystRate := 0.25
	if _, err := app.store.SaveEarnings(store.EarningsRecord{
		Platform: "honeygain", Balance: 10, Currency: "USD", FxRateUSD: &usdOne, CreatedAt: "2026-03-01T12:00:00Z",
	}); err != nil {
		t.Fatalf("SaveEarnings 1: %v", err)
	}
	if _, err := app.store.SaveEarnings(store.EarningsRecord{
		Platform: "honeygain", Balance: 15, Currency: "USD", FxRateUSD: &usdOne, CreatedAt: "2026-03-02T12:00:00Z",
	}); err != nil {
		t.Fatalf("SaveEarnings 2: %v", err)
	}
	if _, err := app.store.SaveEarnings(store.EarningsRecord{
		Platform: "ocean", Balance: 0.001, Currency: "BTC", PoolAddressHash: "h1", CreatedAt: "2026-03-01T12:00:00Z",
	}); err != nil {
		t.Fatalf("SaveEarnings 3: %v", err)
	}
	if _, err := app.store.SaveEarnings(store.EarningsRecord{
		Platform: "ocean", Balance: 0.002, Currency: "BTC", FxRateUSD: &btcRate, PoolAddressHash: "h1", CreatedAt: "2026-03-02T12:00:00Z",
	}); err != nil {
		t.Fatalf("SaveEarnings 4: %v", err)
	}
	if _, err := app.store.AddPayout(store.Payout{
		Platform: "mysterium", Amount: 8, Currency: "MYST", FxRateUSD: &mystRate, Method: "crypto", PaidOn: "2026-03-02",
	}); err != nil {
		t.Fatalf("AddPayout: %v", err)
	}

	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	path, err := app.exportIncomeCSV("2026-03-01", "2026-03-02", "EUR", now)
	if err != nil {
		t.Fatalf("exportIncomeCSV: %v", err)
	}
	if path != outFile {
		t.Fatalf("path = %q, want %q", path, outFile)
	}
	if gotOpts.DefaultFilename != "cashpilot-income-2026-03-01_2026-03-02-EUR.csv" {
		t.Fatalf("DefaultFilename = %q", gotOpts.DefaultFilename)
	}

	raw, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	recs, err := csv.NewReader(strings.NewReader(string(raw))).ReadAll()
	if err != nil {
		t.Fatalf("csv.ReadAll: %v", err)
	}
	if len(recs) != 4 {
		t.Fatalf("got %d CSV records (want header + 3 rows):\n%s", len(recs), string(raw))
	}
	wantHeader := "date,period_start,kind,service,coin,amount,usd_rate,usd_value,local_currency,local_rate,local_value,method"
	if strings.Join(recs[0], ",") != wantHeader {
		t.Fatalf("header = %q, want %q", strings.Join(recs[0], ","), wantHeader)
	}
}

func TestExportIncomeCSVValidatesInputsBeforeDialog(t *testing.T) {
	dialogCalled := false
	app := incomeExportApp(t, "http://127.0.0.1:1", func(wailsruntime.SaveDialogOptions) (string, error) {
		dialogCalled = true
		return "", nil
	})
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name               string
		start, end, cur    string
	}{
		{"bad start", "2026-13-01", "2026-03-10", "USD"},
		{"bad end", "2026-03-01", "not-a-date", "USD"},
		{"future end", "2026-03-01", "2026-03-11", "USD"},
		{"start after end", "2026-03-05", "2026-03-04", "USD"},
		{"bad currency", "2026-03-01", "2026-03-10", "US"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := app.exportIncomeCSV(tc.start, tc.end, tc.cur, now); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
	if dialogCalled {
		t.Fatal("save dialog must not open when inputs are invalid")
	}
}

func TestExportIncomeCSVCancelWritesNothing(t *testing.T) {
	app := incomeExportApp(t, "http://127.0.0.1:1", func(wailsruntime.SaveDialogOptions) (string, error) {
		return "", nil
	})
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	path, err := app.exportIncomeCSV("", "", "USD", now)
	if err != nil {
		t.Fatalf("exportIncomeCSV(cancel): %v", err)
	}
	if path != "" {
		t.Fatalf("path = %q, want empty on cancel", path)
	}
}
