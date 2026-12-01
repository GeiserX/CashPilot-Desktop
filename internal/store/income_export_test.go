package store

import (
	"math"
	"path/filepath"
	"testing"
)

func TestEarningsPersistsFxRateUSD(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	mystRate := 0.25
	if _, err := s.SaveEarnings(EarningsRecord{
		Platform:  "mysterium",
		Balance:   12,
		Currency:  "MYST",
		FxRateUSD: &mystRate,
		CreatedAt: "2026-03-01T10:00:00Z",
	}); err != nil {
		t.Fatalf("SaveEarnings(priced): %v", err)
	}
	if _, err := s.SaveEarnings(EarningsRecord{
		Platform:  "unmineable",
		Balance:   5.5,
		Currency:  "KAS",
		FxRateUSD: nil,
		CreatedAt: "2026-03-01T11:00:00Z",
	}); err != nil {
		t.Fatalf("SaveEarnings(unpriced): %v", err)
	}
	// Non-positive or non-finite rates must be stored as NULL, never invented or zeroed.
	zero := 0.0
	if _, err := s.SaveEarnings(EarningsRecord{
		Platform:  "ocean",
		Balance:   0.001,
		Currency:  "BTC",
		FxRateUSD: &zero,
		CreatedAt: "2026-03-01T12:00:00Z",
	}); err != nil {
		t.Fatalf("SaveEarnings(zero rate): %v", err)
	}
	nan := math.NaN()
	if _, err := s.SaveEarnings(EarningsRecord{
		Platform:  "supportxmr",
		Balance:   0.02,
		Currency:  "XMR",
		FxRateUSD: &nan,
		CreatedAt: "2026-03-01T13:00:00Z",
	}); err != nil {
		t.Fatalf("SaveEarnings(nan rate): %v", err)
	}

	latest := map[string]EarningsRecord{}
	for _, r := range s.ListLatestEarnings() {
		latest[r.Platform] = r
	}
	if latest["mysterium"].FxRateUSD == nil || *latest["mysterium"].FxRateUSD != 0.25 {
		t.Fatalf("mysterium FxRateUSD = %v, want 0.25", latest["mysterium"].FxRateUSD)
	}
	if latest["unmineable"].FxRateUSD != nil {
		t.Fatalf("unmineable FxRateUSD = %v, want nil", *latest["unmineable"].FxRateUSD)
	}
	if latest["ocean"].FxRateUSD != nil {
		t.Fatalf("ocean zero FxRateUSD = %v, want nil", *latest["ocean"].FxRateUSD)
	}
	if latest["supportxmr"].FxRateUSD != nil {
		t.Fatalf("supportxmr NaN FxRateUSD = %v, want nil", *latest["supportxmr"].FxRateUSD)
	}
}

func TestListIncomeDailyReadingsKeepsClosingRowAndPoolHashesSeparate(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	r1 := 0.20
	r2 := 0.25
	r3 := 100000.0
	records := []EarningsRecord{
		{Platform: "mysterium", Balance: 10, Currency: "MYST", FxRateUSD: &r1, CreatedAt: "2026-03-01T08:00:00Z"},
		{Platform: "mysterium", Balance: 14, Currency: "MYST", FxRateUSD: &r2, CreatedAt: "2026-03-01T20:00:00Z"},
		// Error rows must not overwrite the day's closing balance.
		{Platform: "mysterium", Balance: 0, Currency: "MYST", Error: "timeout", CreatedAt: "2026-03-01T21:00:00Z"},
		// Pool with two payout addresses on the same day keeps both series separate.
		{Platform: "ocean", Balance: 0.001, Currency: "BTC", FxRateUSD: &r3, PoolAddressHash: "addr-a", CreatedAt: "2026-03-02T09:00:00Z"},
		{Platform: "ocean", Balance: 0.002, Currency: "BTC", FxRateUSD: &r3, PoolAddressHash: "addr-a", CreatedAt: "2026-03-02T10:00:00Z"},
		{Platform: "ocean", Balance: 0.0005, Currency: "BTC", FxRateUSD: &r3, PoolAddressHash: "addr-b", CreatedAt: "2026-03-02T15:00:00Z"},
		// After end date: must be excluded.
		{Platform: "mysterium", Balance: 99, Currency: "MYST", FxRateUSD: &r2, CreatedAt: "2026-03-05T10:00:00Z"},
	}
	for _, rec := range records {
		if _, err := s.SaveEarnings(rec); err != nil {
			t.Fatalf("SaveEarnings(%+v): %v", rec, err)
		}
	}

	got, err := s.ListIncomeDailyReadings("2026-03-02")
	if err != nil {
		t.Fatalf("ListIncomeDailyReadings: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3: %+v", len(got), got)
	}
	if got[0].Platform != "mysterium" || got[0].Day != "2026-03-01" || got[0].Balance != 14 || got[0].FxRateUSD == nil || *got[0].FxRateUSD != 0.25 {
		t.Fatalf("row 0 = %+v", got[0])
	}
	if got[1].Platform != "ocean" || got[1].PoolAddressHash != "addr-a" || got[1].Balance != 0.002 {
		t.Fatalf("row 1 = %+v", got[1])
	}
	if got[2].Platform != "ocean" || got[2].PoolAddressHash != "addr-b" || got[2].Balance != 0.0005 {
		t.Fatalf("row 2 = %+v", got[2])
	}
}

func TestListPayoutsInRangeOrdersOldestFirst(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	rate := 0.25
	if _, err := s.AddPayout(Payout{Platform: "mysterium", Amount: 8, Currency: "MYST", FxRateUSD: &rate, Method: "crypto", PaidOn: "2026-03-10"}); err != nil {
		t.Fatalf("AddPayout 1: %v", err)
	}
	if _, err := s.AddPayout(Payout{Platform: "honeygain", Amount: 20, Currency: "USD", Method: "PayPal", PaidOn: "2026-03-02"}); err != nil {
		t.Fatalf("AddPayout 2: %v", err)
	}
	if _, err := s.AddPayout(Payout{Platform: "ocean", Amount: 0.01, Currency: "BTC", PaidOn: "2026-02-28"}); err != nil {
		t.Fatalf("AddPayout 3: %v", err)
	}
	if _, err := s.AddPayout(Payout{Platform: "earnapp", Amount: 5, Currency: "USD", PaidOn: "2026-03-11"}); err != nil {
		t.Fatalf("AddPayout 4: %v", err)
	}

	got, err := s.ListPayoutsInRange("2026-03-01", "2026-03-10")
	if err != nil {
		t.Fatalf("ListPayoutsInRange: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2: %+v", len(got), got)
	}
	if got[0].Platform != "honeygain" || got[0].PaidOn != "2026-03-02" {
		t.Fatalf("row 0 = %+v, want honeygain on 2026-03-02", got[0])
	}
	if got[1].Platform != "mysterium" || got[1].PaidOn != "2026-03-10" || got[1].FxRateUSD == nil || *got[1].FxRateUSD != 0.25 {
		t.Fatalf("row 1 = %+v, want mysterium on 2026-03-10 with rate 0.25", got[1])
	}
}
