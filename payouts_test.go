package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/config"
	"github.com/GeiserX/CashPilot-Desktop/internal/exchange"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// Cashing out must not make CashPilot forget what a service earned. The balance
// total fell by $37.54 the morning EarnApp paid out; recorded cash-outs are the
// rest of the answer. Port of GeiserX/CashPilot#487 (tests/test_lifetime_earned.py).

// payoutApp is an App on a real store with MYST priced at 0.25 USD and EUR at 0.9.
func payoutApp(t *testing.T) *App {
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
	cg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"mysterium":{"usd":0.25}}`)
	}))
	t.Cleanup(cg.Close)
	fr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"amount":1,"base":"USD","rates":{"EUR":0.9}}`)
	}))
	t.Cleanup(fr.Close)
	fx := exchange.NewService(
		exchange.WithBaseURLs(cg.URL, fr.URL),
		exchange.WithHTTPClient(&http.Client{Timeout: 5 * time.Second}),
		exchange.WithCryptoIDs(map[string]string{"MYST": "mysterium"}),
	)
	if err := fx.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	return &App{cfg: cfg, store: st, catalog: cat, exchange: fx, ctx: context.Background()}
}

var payoutNow = time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)

func TestARecordedCashOutCountsTowardEarnedAllTime(t *testing.T) {
	app := payoutApp(t)
	if _, err := app.store.SaveEarnings(store.EarningsRecord{Platform: "earnapp", Balance: 120, Currency: "USD"}); err != nil {
		t.Fatal(err)
	}
	p, err := app.recordPayout("earnapp", 37.54, "", " PayPal ", "2026-01-15", payoutNow)
	if err != nil {
		t.Fatal(err)
	}
	if p.Currency != "USD" || p.Method != "PayPal" || p.PaidOn != "2026-01-15" || p.FxRateUSD == nil || *p.FxRateUSD != 1 {
		t.Fatalf("recorded %+v, want a priced USD cash-out dated 2026-01-15 by PayPal", p)
	}
	s := app.computeEarningsSummary(app.store.ListLatestEarnings())
	if s.PaidOut == nil || !approxEq(*s.PaidOut, 37.54) {
		t.Fatalf("PaidOut = %v, want 37.54", s.PaidOut)
	}
	if s.EarnedAllTime == nil || !approxEq(*s.EarnedAllTime, 157.54) {
		t.Fatalf("EarnedAllTime = %v, want 157.54 (120 balance + 37.54 cashed out)", s.EarnedAllTime)
	}
}

func TestNoCashOutsIsAKnownZero(t *testing.T) {
	app := payoutApp(t)
	s := app.computeEarningsSummary(nil)
	if s.PaidOut == nil || *s.PaidOut != 0 || s.EarnedAllTime == nil || *s.EarnedAllTime != 0 {
		t.Fatalf("PaidOut=%v EarnedAllTime=%v, want 0 and 0 on an empty ledger", s.PaidOut, s.EarnedAllTime)
	}
}

func TestPayoutSumOverflowKeepsTheSummaryEncodable(t *testing.T) {
	app := payoutApp(t)
	for range 2 {
		if _, err := app.recordPayout("earnapp", 1e308, "USD", "", "", payoutNow); err != nil {
			t.Fatal(err)
		}
	}
	summary := app.computeEarningsSummary(nil)
	if _, err := json.Marshal(summary); err != nil {
		t.Fatalf("the payout total made the summary unreadable: %v", err)
	}
	if summary.PaidOut != nil || summary.EarnedAllTime != nil {
		t.Fatalf("overflowing cash-outs should leave both totals unknown: %+v", summary)
	}
}

func TestLifetimeSumOverflowKeepsThePricedCashOut(t *testing.T) {
	app := payoutApp(t)
	if _, err := app.recordPayout("earnapp", 1e308, "USD", "", "", payoutNow); err != nil {
		t.Fatal(err)
	}
	summary := EarningsSummary{DisplayCurrency: "USD", Total: 1e308, TotalKnown: true}
	app.addLifetime(&summary)
	if summary.PaidOut == nil || *summary.PaidOut != 1e308 || summary.EarnedAllTime != nil {
		t.Fatalf("want a known cash-out and unknown lifetime total: %+v", summary)
	}
}

func TestPayoutMethodLimitCountsCharacters(t *testing.T) {
	app := payoutApp(t)
	method := strings.Repeat("é", 40)
	got, err := app.recordPayout("earnapp", 5, "USD", method, "", payoutNow)
	if err != nil || got.Method != method {
		t.Fatalf("the 40-character method was not saved: %q, %v", got.Method, err)
	}
	if _, err := app.recordPayout("earnapp", 5, "USD", method+"é", "", payoutNow); err == nil {
		t.Fatal("accepted a 41-character method")
	}
}

func TestPayoutsThatCannotBeReadAreUnknownNotZero(t *testing.T) {
	app := payoutApp(t)
	if _, err := app.store.SaveEarnings(store.EarningsRecord{Platform: "honeygain", Balance: 25, Currency: "USD"}); err != nil {
		t.Fatal(err)
	}
	_ = app.store.Close() // every read now fails
	s := app.computeEarningsSummary(nil)
	if s.PaidOut != nil || s.EarnedAllTime != nil {
		t.Fatalf("PaidOut=%v EarnedAllTime=%v, want both unknown (nil)", s.PaidOut, s.EarnedAllTime)
	}
}

func TestABackdatedTokenCashOutIsNotPricedAtTodaysRate(t *testing.T) {
	app := payoutApp(t)
	old, err := app.recordPayout("mysterium", 500, "myst", "", "2026-01-15", payoutNow)
	if err != nil {
		t.Fatal(err)
	}
	today, err := app.recordPayout("mysterium", 100, "MYST", "", "", payoutNow)
	if err != nil {
		t.Fatal(err)
	}
	if old.FxRateUSD != nil {
		t.Fatalf("a backdated MYST cash-out was priced at %v, want unpriced", *old.FxRateUSD)
	}
	if today.FxRateUSD == nil || !approxEq(*today.FxRateUSD, 0.25) {
		t.Fatalf("today's MYST cash-out rate = %v, want 0.25", today.FxRateUSD)
	}
	s := app.computeEarningsSummary(nil)
	if s.PaidOut == nil || !approxEq(*s.PaidOut, 25) || s.UnpricedPayouts != 1 {
		t.Fatalf("PaidOut=%v Unpriced=%d, want 25 (100 MYST @0.25) and 1", s.PaidOut, s.UnpricedPayouts)
	}
}

func TestCashOutsAreShownInTheDisplayCurrency(t *testing.T) {
	app := payoutApp(t)
	if _, err := app.recordPayout("earnapp", 10, "USD", "", "", payoutNow); err != nil {
		t.Fatal(err)
	}
	if err := app.cfg.Update(func(c *config.AppConfig) { c.DisplayCurrency = "EUR" }); err != nil {
		t.Fatal(err)
	}
	s := app.computeEarningsSummary(nil)
	if s.PaidOut == nil || !approxEq(*s.PaidOut, 9) {
		t.Fatalf("PaidOut = %v, want 9 EUR (10 USD @0.9)", s.PaidOut)
	}
}

func TestARecordedCashOutIsValidated(t *testing.T) {
	app := payoutApp(t)
	cases := map[string]func() error{
		"unknown service": func() error { _, err := app.recordPayout("no-such-service", 5, "", "", "", payoutNow); return err },
		"zero amount":     func() error { _, err := app.recordPayout("earnapp", 0, "", "", "", payoutNow); return err },
		"negative amount": func() error { _, err := app.recordPayout("earnapp", -1, "", "", "", payoutNow); return err },
		"future date":     func() error { _, err := app.recordPayout("earnapp", 5, "", "", "2026-11-03", payoutNow); return err },
		"not a date":      func() error { _, err := app.recordPayout("earnapp", 5, "", "", "2026-02-30", payoutNow); return err },
	}
	for name, run := range cases {
		if run() == nil {
			t.Errorf("%s: accepted, want refused", name)
		}
	}
	if got, _ := app.store.ListPayouts(""); len(got) != 0 {
		t.Fatalf("refused cash-outs were stored: %+v", got)
	}
}

func TestAMistakenCashOutCanBeRemoved(t *testing.T) {
	app := payoutApp(t)
	p, err := app.recordPayout("earnapp", 5, "", "", "", payoutNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.removePayout(p.ID); err != nil {
		t.Fatal(err)
	}
	if err := app.removePayout(p.ID); err == nil {
		t.Fatal("removing it twice succeeded, want an error")
	}
	if got, _ := app.store.ListPayouts("earnapp"); len(got) != 0 {
		t.Fatalf("still listed after removal: %+v", got)
	}
}

// The bound methods the frontend calls refuse while the app is still starting,
// and once it is ready they record, list and remove through the same ledger.
func TestPayoutBindingsWaitForStartupThenWork(t *testing.T) {
	app := payoutApp(t)
	if _, err := app.ListPayouts("earnapp"); err == nil {
		t.Fatal("ListPayouts before startup must refuse")
	}
	if _, err := app.RecordPayout("earnapp", 5, "", "", ""); err == nil {
		t.Fatal("RecordPayout before startup must refuse")
	}
	if err := app.RemovePayout(1); err == nil {
		t.Fatal("RemovePayout before startup must refuse")
	}

	provider := runtime.NewDockerProvider()
	app.runtime = provider
	app.services = services.NewManager(provider, app.catalog, app.store)

	p, err := app.RecordPayout("earnapp", 5, "USD", "PayPal", "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := app.ListPayouts("earnapp")
	if err != nil || len(got) != 1 || got[0].ID != p.ID {
		t.Fatalf("ListPayouts after one record = %+v, %v", got, err)
	}
	if err := app.RemovePayout(p.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := app.ListPayouts("earnapp"); len(got) != 0 {
		t.Fatalf("the removed cash-out is still listed: %+v", got)
	}
}

func TestCashoutReadinessUsesCatalogRules(t *testing.T) {
	for _, tc := range []struct {
		name       string
		platform   string
		balance    float64
		priorPaid  bool
		minimum    float64
		comparable bool
		eligible   bool
	}{
		{"Bitping at cutoff", "bitping", 0.05, false, 0.05, true, false},
		{"Bitping above cutoff", "bitping", 0.0501, false, 0.05, true, true},
		{"Repocket below both tiers", "repocket", 1.99, false, 4, true, false},
		{"Repocket tier unknown", "repocket", 3, false, 4, false, false},
		{"Repocket first minimum reached", "repocket", 4, false, 4, true, true},
		{"Repocket repeat minimum reached", "repocket", 2, true, 2, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := payoutApp(t)
			if tc.priorPaid {
				if err := app.store.SaveCredentials(tc.platform, map[string]string{"REPOCKET_EMAIL": "test@example.test"}); err != nil {
					t.Fatal(err)
				}
				if _, err := app.store.AddPayout(store.Payout{Platform: tc.platform, Amount: 5, Currency: "USD"}); err != nil {
					t.Fatal(err)
				}
			}
			summary := app.computeEarningsSummary([]store.EarningsRecord{
				{Platform: tc.platform, Balance: tc.balance, Currency: "USD"},
			})
			got := summary.Breakdown[0].Cashout
			if got.MinAmount != tc.minimum || got.Comparable != tc.comparable || got.Eligible != tc.eligible {
				t.Fatalf("got %+v, want minimum %g, comparable %t, eligible %t", got, tc.minimum, tc.comparable, tc.eligible)
			}
		})
	}
}

func TestRecordPayoutUsesCatalogCurrencyRules(t *testing.T) {
	app := payoutApp(t)
	for _, tc := range []struct{ slug, balanceUnit, override, want string }{
		{"grass", "GRASS", "", "USDC"},
		{"grass", "GRASS", "GRASS", "GRASS"},
		{"sentinel-dvpn", "DVPN", "", "P2P"},
		{"sentinel-dvpn", "DVPN", "DVPN", "P2P"},
	} {
		t.Run(tc.slug+"/"+tc.override, func(t *testing.T) {
			_, err := app.store.SaveEarnings(store.EarningsRecord{Platform: tc.slug, Balance: 200, Currency: tc.balanceUnit})
			if err != nil {
				t.Fatal(err)
			}
			paid, err := app.recordPayout(tc.slug, 5, tc.override, "", "", payoutNow)
			if err != nil || paid.Currency != tc.want {
				t.Fatalf("got %+v, %v, want payout in %s", paid, err, tc.want)
			}
		})
	}

	if _, err := app.store.AddPayout(store.Payout{Platform: "sentinel-dvpn", Amount: 5, Currency: "DVPN"}); err != nil {
		t.Fatal(err)
	}
	provider := runtime.NewDockerProvider()
	app.runtime = provider
	app.services = services.NewManager(provider, app.catalog, app.store)
	paid, err := app.ListPayouts("sentinel-dvpn")
	if err != nil || len(paid) != 3 || paid[0].Currency != "P2P" || paid[0].FxRateUSD != nil {
		t.Fatalf("got %+v, %v, want legacy amount shown in P2P with original FX", paid, err)
	}
}

func TestRepocketAccountChangeKeepsTheRepeatTierUnknown(t *testing.T) {
	app := payoutApp(t)
	reading := []store.EarningsRecord{{Platform: "repocket", Balance: 3, Currency: "USD"}}
	saveAccount := func(email string) {
		t.Helper()
		if err := app.store.SaveCredentials("repocket", map[string]string{"REPOCKET_EMAIL": email}); err != nil {
			t.Fatal(err)
		}
	}
	saveAccount("first@example.test")
	if _, err := app.store.AddPayout(store.Payout{Platform: "repocket", Amount: 5, Currency: "USD"}); err != nil {
		t.Fatal(err)
	}
	if got := app.computeEarningsSummary(reading).Breakdown[0].Cashout; !got.Eligible {
		t.Fatalf("expected the repeat tier on the current account, got %+v", got)
	}
	saveAccount("other@example.test")
	if got := app.computeEarningsSummary(reading).Breakdown[0].Cashout; got.Comparable || got.Eligible {
		t.Fatalf("expected the new account’s tier to be unknown, got %+v", got)
	}
	if _, err := app.store.AddPayout(store.Payout{
		Platform: "repocket", Amount: 5, Currency: "USD", PaidOn: "2026-01-01",
	}); err != nil {
		t.Fatal(err)
	}
	if got := app.computeEarningsSummary(reading).Breakdown[0].Cashout; got.Comparable || got.Eligible {
		t.Fatalf("a backdated payout must leave the new account’s tier unknown, got %+v", got)
	}
}
