package main

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/config"
	"github.com/GeiserX/CashPilot-Desktop/internal/exchange"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// The dashboard redraws only when a read differs from what it drew, so the same
// balances must give the same summary, to the last bit, on every read. Go's map
// order changes from call to call, and float sums depend on order.
func TestTheSameBalancesGiveTheSameSummaryOnEveryRead(t *testing.T) {
	fixedNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	fixedTS := func(daysAgo, hour int) string {
		d := fixedNow.AddDate(0, 0, -daysAgo)
		return time.Date(d.Year(), d.Month(), d.Day(), hour, 0, 0, 0, time.UTC).Format(time.RFC3339)
	}
	var seed []store.EarningsRecord
	for i, slug := range []string{"honeygain", "earnapp", "packetstream", "traffmonetizer", "repocket"} {
		step := []float64{0.05, 0.10, 0.15}[i%3]
		for day := 4; day >= 2; day-- {
			seed = append(seed, store.EarningsRecord{Platform: slug, Balance: 0, Currency: "USD", CreatedAt: fixedTS(day, 10)})
		}
		seed = append(seed,
			store.EarningsRecord{Platform: slug, Balance: step, Currency: "USD", CreatedAt: fixedTS(1, 10)},
			store.EarningsRecord{Platform: slug, Balance: 2 * step, Currency: "USD", CreatedAt: fixedTS(0, 10)},
		)
	}
	for _, id := range []string{"acct-b", "acct-a"} {
		bal := map[string]float64{"acct-a": 1, "acct-b": 2}[id]
		seed = append(seed, store.EarningsRecord{AccountID: id, Platform: "grass", Balance: bal, Currency: "GRASS", CreatedAt: fixedTS(0, 10)})
	}

	t.Setenv("CASHPILOT_DESKTOP_DATA_DIR", t.TempDir())
	cfg, err := config.NewManager()
	if err != nil {
		t.Fatalf("config.NewManager error: %v", err)
	}
	if err := cfg.Update(func(c *config.AppConfig) { c.DisplayCurrency = "USD" }); err != nil {
		t.Fatalf("cfg.Update error: %v", err)
	}
	st, err := store.Open(cfg.DataDir())
	if err != nil {
		t.Fatalf("store.Open error: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cat, err := catalog.LoadEmbedded(serviceFiles)
	if err != nil {
		t.Fatalf("catalog.LoadEmbedded error: %v", err)
	}
	cg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"mysterium":{"usd":0.25}}`)
	}))
	t.Cleanup(cg.Close)
	fr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"amount":1,"base":"USD","rates":{"EUR":0.9}}`)
	}))
	t.Cleanup(fr.Close)
	svc := exchange.NewService(
		exchange.WithBaseURLs(cg.URL, fr.URL),
		exchange.WithHTTPClient(&http.Client{Timeout: 5 * time.Second}),
		exchange.WithCryptoIDs(map[string]string{"MYST": "mysterium"}),
	)
	if err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("exchange refresh error: %v", err)
	}
	for _, r := range seed {
		if _, err := st.SaveEarnings(r); err != nil {
			t.Fatalf("SaveEarnings(%+v) error: %v", r, err)
		}
	}
	app := &App{cfg: cfg, store: st, catalog: cat, exchange: svc, ctx: context.Background()}

	first := app.computeEarningsSummaryAt(app.store.ListLatestEarnings(), fixedNow)
	if len(first.Points) < 2 {
		t.Fatalf("precondition: want both Grass accounts in Points, got %+v", first.Points)
	}
	same := func(a, b float64) bool { return math.Float64bits(a) == math.Float64bits(b) }
	for i := 0; i < 40; i++ {
		got := app.computeEarningsSummaryAt(app.store.ListLatestEarnings(), fixedNow)
		if !same(got.Total, first.Total) || !same(got.Today, first.Today) || !same(got.TodayChange, first.TodayChange) || !same(got.Month, first.Month) {
			t.Fatalf("read %d: total %v today %v change %v month %v; first read gave %v %v %v %v",
				i, got.Total, got.Today, got.TodayChange, got.Month, first.Total, first.Today, first.TodayChange, first.Month)
		}
		if len(got.Points) != len(first.Points) {
			t.Fatalf("read %d: %d points rows, first read %d", i, len(got.Points), len(first.Points))
		}
		for j := range got.Points {
			if got.Points[j] != first.Points[j] {
				t.Fatalf("read %d: points in another order: %+v, first read %+v", i, got.Points, first.Points)
			}
		}
	}
}
