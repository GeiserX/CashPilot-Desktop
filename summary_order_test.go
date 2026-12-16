package main

import (
	"math"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// The dashboard redraws only when a read differs from what it drew, so the same
// balances must give the same summary, to the last bit, on every read. Go's map
// order changes from call to call, and float sums depend on order.
func TestTheSameBalancesGiveTheSameSummaryOnEveryRead(t *testing.T) {
	var seed []store.EarningsRecord
	for i, slug := range []string{"honeygain", "earnapp", "packetstream", "traffmonetizer", "repocket"} {
		step := []float64{0.05, 0.10, 0.15}[i%3]
		for day := 4; day >= 2; day-- {
			seed = append(seed, store.EarningsRecord{Platform: slug, Balance: 0, Currency: "USD", CreatedAt: daysAgoTS(day, 10)})
		}
		seed = append(seed,
			store.EarningsRecord{Platform: slug, Balance: step, Currency: "USD", CreatedAt: daysAgoTS(1, 10)},
			store.EarningsRecord{Platform: slug, Balance: 2 * step, Currency: "USD", CreatedAt: daysAgoTS(0, 10)},
		)
	}
	for _, id := range []string{"acct-b", "acct-a"} {
		bal := map[string]float64{"acct-a": 1, "acct-b": 2}[id]
		seed = append(seed, store.EarningsRecord{AccountID: id, Platform: "grass", Balance: bal, Currency: "GRASS", CreatedAt: daysAgoTS(0, 10)})
	}

	first := summaryFor(t, "USD", `{"EUR":0.9}`, seed)
	if len(first.Points) < 2 {
		t.Fatalf("precondition: want both Grass accounts in Points, got %+v", first.Points)
	}
	same := func(a, b float64) bool { return math.Float64bits(a) == math.Float64bits(b) }
	for i := 0; i < 40; i++ {
		got := summaryFor(t, "USD", `{"EUR":0.9}`, seed)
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
