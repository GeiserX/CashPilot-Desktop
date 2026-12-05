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
		_, _ = io.WriteString(w, `{"mysterium":{"usd":0.25},"sentinel":{"usd":0.10}}`)
	}))
	t.Cleanup(cg.Close)
	fr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"amount":1,"base":"USD","rates":{"EUR":0.9}}`)
	}))
	t.Cleanup(fr.Close)
	fx := exchange.NewService(
		exchange.WithBaseURLs(cg.URL, fr.URL),
		exchange.WithHTTPClient(&http.Client{Timeout: 5 * time.Second}),
		exchange.WithCryptoIDs(map[string]string{"MYST": "mysterium", "DVPN": "sentinel"}),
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
		{"Repocket manual payout leaves the tier unknown", "repocket", 2, true, 4, false, false},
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
			if tc.slug == "sentinel-dvpn" && (paid.FxRateUSD == nil || *paid.FxRateUSD != 0.10) {
				t.Fatalf("payout in P2P should keep the available Sentinel quote: %+v", paid)
			}
		})
	}

	oldRate := 0.08
	if _, err := app.store.AddPayout(store.Payout{
		Platform: "sentinel-dvpn", Amount: 5, Currency: "DVPN", FxRateUSD: &oldRate,
	}); err != nil {
		t.Fatal(err)
	}
	provider := runtime.NewDockerProvider()
	app.runtime = provider
	app.services = services.NewManager(provider, app.catalog, app.store)
	paid, err := app.ListPayouts("sentinel-dvpn")
	if err != nil || len(paid) != 3 || paid[0].Currency != "P2P" || paid[0].FxRateUSD == nil || *paid[0].FxRateUSD != oldRate {
		t.Fatalf("got %+v, %v, want legacy amount shown in P2P with original FX", paid, err)
	}
	stored, err := app.store.ListPayouts("sentinel-dvpn")
	if err != nil || len(stored) != 3 || stored[0].Currency != "DVPN" || stored[0].FxRateUSD == nil || *stored[0].FxRateUSD != oldRate {
		t.Fatalf("got %+v, %v, want the original legacy ticker and rate in the ledger", stored, err)
	}
}

// unMineable pays in the coin the miner picked, so its catalog entry names no
// cash-out currency. A blank currency is the unit of the balance the current
// address and coin hold, even when the latest check failed; with no such balance
// the user is asked to type it, never handed USD.

func unMineablePayoutApp(t *testing.T, coin string) (*App, string) {
	t.Helper()
	app := payoutApp(t)
	address := "D" + strings.Repeat("A", 33) // synthetic
	if err := app.store.SaveCredentials("unmineable", map[string]string{"WALLET": address, "PAYOUT_COIN": coin}); err != nil {
		t.Fatal(err)
	}
	return app, address
}

func saveFailedCheck(t *testing.T, app *App, slug string) {
	t.Helper()
	// What collectRecord writes for a failed read: USD, no hash.
	if _, err := app.store.SaveEarnings(store.EarningsRecord{Platform: slug, Currency: "USD", Error: "synthetic read failure", ErrorKind: "transient"}); err != nil {
		t.Fatal(err)
	}
}

func TestBlankPayoutCurrencyUsesTheBalanceBeforeAFailedCheck(t *testing.T) {
	app, address := unMineablePayoutApp(t, "DOGE")
	if _, err := app.store.SaveEarnings(store.EarningsRecord{Platform: "unmineable", Balance: 12.5, Currency: "DOGE", PoolAddressHash: testPoolAddressHash("DOGE:" + address)}); err != nil {
		t.Fatal(err)
	}
	saveFailedCheck(t, app, "unmineable")
	p, err := app.recordPayout("unmineable", 10, "", "", "", payoutNow)
	if err != nil {
		t.Fatal(err)
	}
	if p.Currency != "DOGE" {
		t.Fatalf("currency = %q, want DOGE (the balance's coin), not a guess", p.Currency)
	}
}

func TestBlankPayoutCurrencyIsRefusedWhenTheCoinIsUnknown(t *testing.T) {
	app, address := unMineablePayoutApp(t, "DOGE")
	// A balance of the coin used before the switch is not the current balance.
	if _, err := app.store.SaveEarnings(store.EarningsRecord{Platform: "unmineable", Balance: 0.02, Currency: "XMR", PoolAddressHash: testPoolAddressHash("XMR:" + address)}); err != nil {
		t.Fatal(err)
	}
	saveFailedCheck(t, app, "unmineable")
	if p, err := app.recordPayout("unmineable", 10, "", "", "", payoutNow); err == nil {
		t.Fatalf("recorded %+v, want the currency asked for", p)
	}
	if got, _ := app.store.ListPayouts(""); len(got) != 0 {
		t.Fatalf("a refused cash-out was stored: %+v", got)
	}
	p, err := app.recordPayout("unmineable", 10, "doge", "", "", payoutNow)
	if err != nil || p.Currency != "DOGE" {
		t.Fatalf("an explicit currency: %+v, %v; want DOGE", p, err)
	}
}

func TestBlankPayoutCurrencyIsRefusedWithNoBalanceAtAll(t *testing.T) {
	app := payoutApp(t) // no credentials, no balance
	p, err := app.recordPayout("unmineable", 10, "", "", "", payoutNow)
	if err == nil {
		t.Fatalf("recorded %+v, want the currency asked for", p)
	}
	if !strings.Contains(err.Error(), "type the currency") {
		t.Fatalf("error %q does not ask for the currency", err)
	}
}

func TestBlankPayoutCurrencyKeepsTheCatalogDefault(t *testing.T) {
	app := payoutApp(t)
	saveFailedCheck(t, app, "earnapp")
	p, err := app.recordPayout("earnapp", 5, "", "", "", payoutNow)
	if err != nil || p.Currency != "USD" {
		t.Fatalf("earnapp: %+v, %v; want the catalog's USD", p, err)
	}
	saveFailedCheck(t, app, "mysterium")
	p, err = app.recordPayout("mysterium", 5, "", "", "", payoutNow)
	if err != nil || p.Currency != "MYST" {
		t.Fatalf("mysterium: %+v, %v; want the catalog's MYST", p, err)
	}
}

func TestBlankPayoutCurrencyUsesTheCurrentAccount(t *testing.T) {
	app := payoutApp(t)
	const slug = "earnapp"
	oldAccount := map[string]string{"EARNAPP_OAUTH_TOKEN": "first-fixture-token"}
	newAccount := map[string]string{"EARNAPP_OAUTH_TOKEN": "second-fixture-token"}

	saveCredentials := func(credentials map[string]string) {
		t.Helper()
		if err := app.store.SaveCredentials(slug, credentials); err != nil {
			t.Fatal(err)
		}
	}
	saveBalance := func(currency string) {
		t.Helper()
		if _, err := app.store.SaveEarnings(store.EarningsRecord{Platform: slug, Balance: 30, Currency: currency}); err != nil {
			t.Fatal(err)
		}
	}
	wantPayoutCurrency := func(override, want string) {
		t.Helper()
		p, err := app.recordPayout(slug, 5, override, "", "", payoutNow)
		if err != nil || p.Currency != want {
			t.Fatalf("cash-out: %+v, %v; want %s", p, err, want)
		}
	}

	saveCredentials(oldAccount)
	saveBalance("EUR")
	wantPayoutCurrency("", "EUR")
	saveCredentials(oldAccount)
	wantPayoutCurrency("", "EUR")

	saveCredentials(newAccount)
	if history := app.store.ListDailyBalances(7); len(history) != 1 || history[0].Currency != "EUR" {
		t.Fatalf("balance history = %+v; want the previous account's balance retained", history)
	}
	saveFailedCheck(t, app, slug)
	wantPayoutCurrency("", "USD") // catalog fallback until the new account has a balance
	wantPayoutCurrency("EUR", "EUR")

	saveBalance("GBP")
	saveFailedCheck(t, app, slug)
	wantPayoutCurrency("", "GBP")
}

func TestBlankPayoutCurrencyReportsReadErrors(t *testing.T) {
	for _, tc := range []struct {
		slug, fault, wantError string
	}{
		{
			slug: "unmineable",
			fault: `INSERT INTO credentials(slug, value, updated_at)
				VALUES('unmineable', 'invalid ciphertext', datetime('now'))`,
			wantError: "illegal base64 data",
		},
		{
			slug:      "earnapp",
			fault:     "ALTER TABLE earnings_currency_cutoffs RENAME TO unavailable_currency_cutoffs",
			wantError: "no such table: earnings_currency_cutoffs",
		},
	} {
		t.Run(tc.slug, func(t *testing.T) {
			app := payoutApp(t)
			db := rawDB(t, app.cfg.DataDir())
			if _, err := db.Exec(tc.fault); err != nil {
				t.Fatal(err)
			}

			got, err := app.recordPayout(tc.slug, 5, "", "", "", payoutNow)
			if err == nil || !strings.Contains(err.Error(), tc.wantError) || got != (store.Payout{}) {
				t.Fatalf("cash-out with unreadable currency = %+v, %v; want %q", got, err, tc.wantError)
			}
			if ledger, err := app.store.ListPayouts(tc.slug); err != nil || len(ledger) != 0 {
				t.Fatalf("ledger after refused cash-out = %+v, %v; want no payouts", ledger, err)
			}
			explicit, err := app.recordPayout(tc.slug, 5, "USD", "", "", payoutNow)
			if err != nil || explicit.Currency != "USD" {
				t.Fatalf("explicit cash-out = %+v, %v; want USD with no currency lookup", explicit, err)
			}
		})
	}
}
