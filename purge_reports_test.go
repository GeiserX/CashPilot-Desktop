package main

import (
	"context"
	"fmt"
	"math"
	mrand "math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/incomeexport"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

func round9(v float64) float64 { return math.Round(v*1e9) / 1e9 }

func normalizeSummary(s EarningsSummary) EarningsSummary {
	s.Total = round9(s.Total)
	s.Today = round9(s.Today)
	s.Month = round9(s.Month)
	s.TodayChange = round9(s.TodayChange)
	s.MonthChange = round9(s.MonthChange)
	if s.PaidOut != nil {
		v := round9(*s.PaidOut)
		s.PaidOut = &v
	}
	if s.EarnedAllTime != nil {
		v := round9(*s.EarnedAllTime)
		s.EarnedAllTime = &v
	}
	if len(s.Daily) > 0 {
		daily := make([]DailyPoint, len(s.Daily))
		for i, d := range s.Daily {
			d.Amount = round9(d.Amount)
			daily[i] = d
		}
		s.Daily = daily
	}
	return s
}

// incomeCSV builds the income export exactly as exportIncomeCSV does
// (income_export.go:69 then incomeexport.BuildCSV), without the save dialog.
func incomeCSV(t *testing.T, app *App, start, end string) string {
	t.Helper()
	readings, err := app.store.ListIncomeDailyReadings(end)
	if err != nil {
		t.Fatal(err)
	}
	payouts, err := app.store.ListPayoutsInRange(start, end)
	if err != nil {
		t.Fatal(err)
	}
	res, err := incomeexport.BuildCSV(context.Background(), incomeexport.Input{
		Start: start, End: end, Currency: "USD", Readings: readings, Payouts: payouts,
		IsPool: func(string) bool { return false },
		RatesFrom: func(_ context.Context, first string) (map[string]float64, error) {
			return map[string]float64{first: 1}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(res.Data)
}

// Default retention (400 days). The day-300 reading is inside the window and its
// earning is measured from the day-410 opening. The purge keeps only the
// account's latest row, so the visible day loses its opening and its earning.
func TestPurgeKeepsIncomeExportOpening(t *testing.T) {
	for _, account := range []string{"acct-1", ""} {
		t.Run("account="+account, func(t *testing.T) {
			app, st := newEarningsTestApp(t, `{}`, `{"amount":1,"base":"USD","rates":{"EUR":0.9}}`, nil, true)
			now := time.Now().UTC()
			seedEarnings(t, st,
				store.EarningsRecord{Platform: "honeygain", AccountID: account, Balance: 5, Currency: "USD", CreatedAt: atUTC(now.AddDate(0, 0, -410), 10)},
				store.EarningsRecord{Platform: "honeygain", AccountID: account, Balance: 11, Currency: "USD", CreatedAt: atUTC(now.AddDate(0, 0, -300), 10)},
				store.EarningsRecord{Platform: "honeygain", AccountID: account, Balance: 12, Currency: "USD", CreatedAt: atUTC(now.AddDate(0, 0, -1), 10)},
			)
			start := now.AddDate(0, 0, -399).Format("2006-01-02")
			end := now.Format("2006-01-02")
			before := incomeCSV(t, app, start, end)
			if _, err := st.PurgeOldData(400); err != nil {
				t.Fatal(err)
			}
			if after := incomeCSV(t, app, start, end); after != before {
				t.Fatalf("income export for visible days changed after purge\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

// A hand-set retentionDays below the summary's ~68-day read window. Day -29 is
// the first bar of the 30-day chart; its earning is measured from the day -30
// close, which lies just before the cutoff.
func TestPurgeKeepsDashboardBaselineShortRetention(t *testing.T) {
	app, st := newEarningsTestApp(t, `{}`, `{"amount":1,"base":"USD","rates":{"EUR":0.9}}`, nil, true)
	now := time.Now().UTC()
	seedEarnings(t, st,
		store.EarningsRecord{Platform: "honeygain", AccountID: "acct-1", Balance: 9, Currency: "USD", CreatedAt: now.AddDate(0, 0, -30).Add(-time.Hour).Format(time.RFC3339Nano)},
		store.EarningsRecord{Platform: "honeygain", AccountID: "acct-1", Balance: 11, Currency: "USD", CreatedAt: now.AddDate(0, 0, -29).Format(time.RFC3339Nano)},
		store.EarningsRecord{Platform: "honeygain", AccountID: "acct-1", Balance: 12, Currency: "USD", CreatedAt: now.AddDate(0, 0, -1).Format(time.RFC3339Nano)},
	)
	before := app.computeEarningsSummaryAt(st.ListLatestEarnings(), now)
	if _, err := st.PurgeOldData(30); err != nil {
		t.Fatal(err)
	}
	after := app.computeEarningsSummaryAt(st.ListLatestEarnings(), now)
	if !reflect.DeepEqual(before.Daily, after.Daily) || before.Month != after.Month || before.Total != after.Total {
		t.Fatalf("dashboard changed after purge:\nDaily[0] %+v -> %+v\nMonth %v -> %v\nTotal %v -> %v",
			before.Daily[0], after.Daily[0], before.Month, after.Month, before.Total, after.Total)
	}
}

// Control for (b): the account registry is outside the purge, so a write after
// the purge maps the same login to the same account.
func TestPurgeKeepsAccountRegistry(t *testing.T) {
	_, st := newEarningsTestApp(t, `{}`, `{"amount":1,"base":"USD","rates":{"EUR":0.9}}`, nil, true)
	now := time.Now().UTC()
	old, _, err := st.SaveEarningsIfCredentialsMatch(store.EarningsRecord{Platform: "honeygain", Balance: 3, Currency: "USD", CreatedAt: atUTC(now.AddDate(0, 0, -500), 10)}, "old@example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SaveEarningsIfCredentialsMatch(store.EarningsRecord{Platform: "honeygain", Balance: 7, Currency: "USD"}, "new@example.test", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PurgeOldData(400); err != nil {
		t.Fatal(err)
	}
	late, _, err := st.SaveEarningsIfCredentialsMatch(store.EarningsRecord{Platform: "honeygain", Balance: 3, Currency: "USD"}, "old@example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if late.AccountID != old.AccountID {
		t.Fatalf("late write got a new account %s, want %s", late.AccountID, old.AccountID)
	}
}

// Report-level comparison over randomized multi-platform history across every
// day of the retention window (production checks input equality; report-level
// comparison lives here in tests).
func TestPurgePreservesReportsRandomWindow(t *testing.T) {
	for _, window := range []int{30, 90, 400} {
		t.Run(fmt.Sprintf("window=%d", window), func(t *testing.T) {
			app, st := newEarningsTestApp(t, `{}`, `{"amount":1,"base":"USD","rates":{"EUR":0.9}}`, nil, true)
			rng := mrand.New(mrand.NewPCG(uint64(window), 20261214))
			now := time.Now().UTC()

			var records []store.EarningsRecord
			// Active platforms: readings before and inside the window (including
			// multi-account, legacy empty account, and occasional error rows).
			activePlatforms := []struct {
				platform string
				accounts []string
			}{
				{"honeygain", []string{"acct-a", "acct-b"}},
				{"pawns", []string{""}},
				{"earnapp", []string{"acct-c"}},
			}
			for _, ap := range activePlatforms {
				for _, acct := range ap.accounts {
					bal := 1.0 + float64(rng.IntN(50))
					// Seed history from -(window + 60) days up to today.
					for d := window + 60; d >= 0; d-- {
						// Always seed at least one pre-cutoff opening and one in-window row;
						// otherwise include ~35% of days so every day of the window is exercised.
						if d != window+15 && d != 1 && rng.IntN(100) >= 35 {
							continue
						}
						if rng.IntN(10) == 0 {
							records = append(records, store.EarningsRecord{
								Platform: ap.platform, AccountID: acct, Currency: "USD",
								Error: "transient", CreatedAt: atUTC(now.AddDate(0, 0, -d), 9),
							})
							continue
						}
						bal += float64(rng.IntN(500)) / 100.0
						records = append(records, store.EarningsRecord{
							Platform: ap.platform, AccountID: acct, Balance: bal, Currency: "USD",
							CreatedAt: atUTC(now.AddDate(0, 0, -d), 10+rng.IntN(8)),
						})
					}
				}
			}
			// Expired platforms: silent for the entire window, with multiple old rows
			// so the purge deletes non-latest rows while keeping each account's latest.
			for _, acct := range []string{"old-1", "old-2"} {
				for k := 3; k >= 1; k-- {
					records = append(records, store.EarningsRecord{
						Platform: "retired-svc", AccountID: acct, Balance: float64(10 - k), Currency: "USD",
						CreatedAt: atUTC(now.AddDate(0, 0, -(window+20*k)), 12),
					})
				}
			}
			seedEarnings(t, st, records...)

			start := now.AddDate(0, 0, -(window - 1)).Format("2006-01-02")
			end := now.Format("2006-01-02")

			summaryBefore := app.computeEarningsSummaryAt(st.ListLatestEarnings(), now)
			latestBefore := st.ListLatestEarnings()
			accountsBefore := st.ListLatestAccountBalances()
			fullCSVBefore := incomeCSV(t, app, start, end)

			// Snapshot single-day income exports for every day inside the window.
			perDayBefore := make([]string, window)
			for d := 0; d < window; d++ {
				day := now.AddDate(0, 0, -d).Format("2006-01-02")
				perDayBefore[d] = incomeCSV(t, app, day, day)
			}

			deleted, err := st.PurgeOldData(window)
			if err != nil {
				t.Fatalf("PurgeOldData(%d): %v", window, err)
			}
			if deleted != 4 {
				t.Fatalf("PurgeOldData(%d) deleted = %d, want 4 (2 non-latest rows x 2 expired accounts)", window, deleted)
			}

			summaryAfter := app.computeEarningsSummaryAt(st.ListLatestEarnings(), now)
			if !reflect.DeepEqual(normalizeSummary(summaryBefore), normalizeSummary(summaryAfter)) {
				t.Fatalf("dashboard summary changed after purge:\nbefore: %+v\nafter:  %+v", summaryBefore, summaryAfter)
			}
			if got := st.ListLatestEarnings(); !reflect.DeepEqual(latestBefore, got) {
				t.Fatalf("ListLatestEarnings changed after purge:\nbefore: %+v\nafter:  %+v", latestBefore, got)
			}
			if got := st.ListLatestAccountBalances(); !reflect.DeepEqual(accountsBefore, got) {
				t.Fatalf("ListLatestAccountBalances changed after purge:\nbefore: %+v\nafter:  %+v", accountsBefore, got)
			}
			if after := incomeCSV(t, app, start, end); after != fullCSVBefore {
				t.Fatalf("full-window income CSV changed after purge")
			}
			for d := 0; d < window; d++ {
				day := now.AddDate(0, 0, -d).Format("2006-01-02")
				if after := incomeCSV(t, app, day, day); after != perDayBefore[d] {
					t.Fatalf("income CSV for day %s (offset -%d) changed after purge\nbefore:\n%s\nafter:\n%s", day, d, perDayBefore[d], after)
				}
			}
		})
	}
}

// computeEarningsSummaryAt derives the SQLite read cutoff from the pinned now
// rather than SQLite's date('now'), so snapshots pinned just before or just
// after UTC midnight use the exact window of their pinned date (and fail if
// readDailyBalances falls back to date('now', ?)).
func TestComputeEarningsSummaryAtUsesPinnedCutoffAcrossUTCMidnight(t *testing.T) {
	app, st := newEarningsTestApp(t, `{}`, `{"amount":1,"base":"USD","rates":{"EUR":0.9}}`, nil, true)
	// Historical UTC midnight boundary far from wall-clock time.Now().
	beforeMidnight := time.Date(2025, 3, 15, 23, 59, 59, 0, time.UTC)
	afterMidnight := time.Date(2025, 3, 16, 0, 0, 1, 0, time.UTC)

	seedEarnings(t, st,
		store.EarningsRecord{Platform: "honeygain", AccountID: "acct-1", Balance: 10, Currency: "USD", CreatedAt: "2025-02-28T12:00:00Z"},
		store.EarningsRecord{Platform: "honeygain", AccountID: "acct-1", Balance: 12, Currency: "USD", CreatedAt: "2025-03-14T12:00:00Z"},
		store.EarningsRecord{Platform: "honeygain", AccountID: "acct-1", Balance: 15, Currency: "USD", CreatedAt: "2025-03-15T12:00:00Z"},
	)

	// Two snapshots pinned to beforeMidnight must match and reflect the 2025-03 window.
	snapBefore1 := app.computeEarningsSummaryAt(st.ListLatestEarnings(), beforeMidnight)
	snapBefore2 := app.computeEarningsSummaryAt(st.ListLatestEarnings(), beforeMidnight)
	if !reflect.DeepEqual(snapBefore1, snapBefore2) {
		t.Fatalf("beforeMidnight snapshots differ: %+v vs %+v", snapBefore1, snapBefore2)
	}
	if snapBefore1.Month != 5 {
		t.Fatalf("beforeMidnight Month = %v, want 5 (store cutoff must use pinned now, not date('now'))", snapBefore1.Month)
	}
	if last := snapBefore1.Daily[len(snapBefore1.Daily)-1]; last.Day != "Mar 15" || last.Amount != 3 {
		t.Fatalf("beforeMidnight last Daily = %+v, want {Day:Mar 15 Amount:3}", last)
	}

	// Two snapshots pinned to afterMidnight must match and advance the chart by 1 day.
	snapAfter1 := app.computeEarningsSummaryAt(st.ListLatestEarnings(), afterMidnight)
	snapAfter2 := app.computeEarningsSummaryAt(st.ListLatestEarnings(), afterMidnight)
	if !reflect.DeepEqual(snapAfter1, snapAfter2) {
		t.Fatalf("afterMidnight snapshots differ: %+v vs %+v", snapAfter1, snapAfter2)
	}
	if snapAfter1.Month != 5 {
		t.Fatalf("afterMidnight Month = %v, want 5", snapAfter1.Month)
	}
	if last := snapAfter1.Daily[len(snapAfter1.Daily)-1]; last.Day != "Mar 16" || last.Amount != 0 {
		t.Fatalf("afterMidnight last Daily = %+v, want {Day:Mar 16 Amount:0}", last)
	}
	if prev := snapAfter1.Daily[len(snapAfter1.Daily)-2]; prev.Day != "Mar 15" || prev.Amount != 3 {
		t.Fatalf("afterMidnight prev Daily = %+v, want {Day:Mar 15 Amount:3}", prev)
	}
}
