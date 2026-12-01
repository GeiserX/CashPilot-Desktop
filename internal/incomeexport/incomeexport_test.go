package incomeexport

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

func ptr(v float64) *float64 { return &v }

func parseCSV(t *testing.T, raw []byte) ([]string, []map[string]string) {
	t.Helper()
	r := csv.NewReader(bytes.NewReader(raw))
	records, err := r.ReadAll()
	if err != nil {
		t.Fatalf("csv.ReadAll: %v\n%s", err, string(raw))
	}
	if len(records) == 0 {
		t.Fatal("empty CSV")
	}
	header := records[0]
	var rows []map[string]string
	for _, rec := range records[1:] {
		m := make(map[string]string, len(header))
		for i, col := range header {
			m[col] = rec[i]
		}
		rows = append(rows, m)
	}
	return header, rows
}

func TestHeaderMatchesWebExactly(t *testing.T) {
	want := "date,period_start,kind,service,coin,amount,usd_rate,usd_value,local_currency,local_rate,local_value,method"
	if strings.Join(Header, ",") != want {
		t.Fatalf("Header = %q, want %q", strings.Join(Header, ","), want)
	}
}

func TestCSVFormulaInjectionGuard(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"PayPal", "PayPal"},
		{"=SUM(A1)", "'=SUM(A1)"},
		{" +cmd", "' +cmd"},
		{"-1", "'-1"},
		{"@evil", "'@evil"},
		{"\t123", "'\t123"},
		{"\r\n123", "'\r\n123"},
		{"＝fullwidth", "'＝fullwidth"},
		{"＋plus", "'＋plus"},
		{"－minus", "'－minus"},
		{"＠at", "'＠at"},
	} {
		if got := csvSafe(tc.in); got != tc.want {
			t.Errorf("csvSafe(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuildCSVDistinguishesEarnedAccruedAndPayoutAndKeepsNativeUnpriced(t *testing.T) {
	const (
		earlier  = "2025-11-13"
		saturday = "2025-11-15"
		sunday   = "2025-11-16"
		monday   = "2025-11-17"
	)

	readings := []store.DailyBalance{
		// Earned service (honeygain, USD)
		{Platform: "honeygain", Currency: "USD", Day: earlier, Balance: 10, FxRateUSD: ptr(1)},
		{Platform: "honeygain", Currency: "USD", Day: saturday, Balance: 15, FxRateUSD: ptr(1)},
		// Balance drop after payout clamps to 0 (emits no step)
		{Platform: "honeygain", Currency: "USD", Day: sunday, Balance: 3, FxRateUSD: ptr(1)},
		{Platform: "honeygain", Currency: "USD", Day: monday, Balance: 4, FxRateUSD: ptr(1)},
		// Accrued pool service (ocean, BTC)
		{Platform: "ocean", Currency: "BTC", Day: earlier, Balance: 0.001, PoolAddressHash: "addr-1"},
		{Platform: "ocean", Currency: "BTC", Day: saturday, Balance: 0.00112345, FxRateUSD: ptr(100000), PoolAddressHash: "addr-1"},
		// Missing stored USD rate keeps native amount and never invents a rate
		{Platform: "unmineable", Currency: "KAS", Day: earlier, Balance: 10, FxRateUSD: nil, PoolAddressHash: "kas-1"},
		{Platform: "unmineable", Currency: "KAS", Day: saturday, Balance: 12.5, FxRateUSD: nil, PoolAddressHash: "kas-1"},
		{Platform: "unmineable", Currency: "KAS", Day: monday, Balance: 13, FxRateUSD: ptr(0.5), PoolAddressHash: "kas-1"},
		// Points currency (GRASS) is skipped
		{Platform: "grass", Currency: "GRASS", Day: earlier, Balance: 100},
		{Platform: "grass", Currency: "GRASS", Day: saturday, Balance: 250},
	}

	payouts := []store.Payout{
		{ID: 1, Platform: "ocean", Amount: 0.00012345, Currency: "BTC", FxRateUSD: nil, Method: "wallet", PaidOn: earlier},
		{ID: 2, Platform: "honeygain", Amount: 12.5, Currency: "USD", FxRateUSD: ptr(9), Method: "card", PaidOn: sunday},
		{ID: 3, Platform: "mysterium", Amount: 8, Currency: "MYST", FxRateUSD: ptr(0.25), Method: "crypto", PaidOn: monday},
		// Points payout must be excluded just like points readings.
		{ID: 4, Platform: "grass", Amount: 500, Currency: "GRASS", Method: "points", PaidOn: monday},
	}

	isPool := func(slug string) bool {
		return slug == "ocean" || slug == "unmineable"
	}

	fiatCalls := 0
	var fetchedFrom string
	ratesFrom := func(ctx context.Context, firstDay string) (map[string]float64, error) {
		fiatCalls++
		fetchedFrom = firstDay
		return map[string]float64{
			earlier:      0.90,
			"2025-11-14": 0.92, // Friday rate carries over Saturday & Sunday
			monday:       0.95,
		}, nil
	}

	res, err := BuildCSV(context.Background(), Input{
		Start:     earlier,
		End:       monday,
		Currency:  "EUR",
		Readings:  readings,
		Payouts:   payouts,
		IsPool:    isPool,
		RatesFrom: ratesFrom,
	})
	if err != nil {
		t.Fatalf("BuildCSV: %v", err)
	}
	if fiatCalls != 1 || fetchedFrom != earlier {
		t.Fatalf("RatesFrom called %d times from %q, want 1 from %q", fiatCalls, fetchedFrom, earlier)
	}
	if res.FirstDay != earlier {
		t.Fatalf("FirstDay = %q, want %q", res.FirstDay, earlier)
	}

	_, rows := parseCSV(t, res.Data)
	// Expected chronological order:
	// 1. 2025-11-13 payout ocean (unpriced BTC)
	// 2. 2025-11-15 earned honeygain (+5 USD, EUR @ 0.92)
	// 3. 2025-11-15 accrued ocean (+0.00012345 BTC @ 100000 = 12.345 USD, EUR @ 0.92)
	// 4. 2025-11-15 accrued unmineable (+2.5 KAS, unpriced -> usd_rate/usd_value/local_value blank, local_rate=0.92)
	// 5. 2025-11-16 payout honeygain (12.5 USD -> usd_rate forced to 1, ignoring stored 9, EUR @ 0.92)
	// 6. 2025-11-17 earned honeygain (+1 USD, EUR @ 0.95)
	// 7. 2025-11-17 accrued unmineable (+0.5 KAS @ 0.5 = 0.25 USD, EUR @ 0.95)
	// 8. 2025-11-17 payout mysterium (8 MYST @ 0.25 = 2 USD, EUR @ 0.95)
	if len(rows) != 8 {
		t.Fatalf("len(rows) = %d, want 8:\n%s", len(rows), string(res.Data))
	}

	// Row 0: unpriced BTC payout
	r0 := rows[0]
	if r0["date"] != earlier || r0["period_start"] != "" || r0["kind"] != "payout" || r0["service"] != "ocean" ||
		r0["coin"] != "BTC" || r0["amount"] != "0.00012345" || r0["usd_rate"] != "" || r0["usd_value"] != "" ||
		r0["local_currency"] != "EUR" || r0["local_rate"] != "0.9" || r0["local_value"] != "" || r0["method"] != "wallet" {
		t.Fatalf("row 0 mismatch: %+v", r0)
	}

	// Row 1: earned honeygain
	r1 := rows[1]
	if r1["date"] != saturday || r1["period_start"] != earlier || r1["kind"] != "earned" || r1["service"] != "honeygain" ||
		r1["amount"] != "5" || r1["usd_rate"] != "1" || r1["usd_value"] != "5" || r1["local_rate"] != "0.92" || r1["local_value"] != "4.6" {
		t.Fatalf("row 1 mismatch: %+v", r1)
	}

	// Row 2: accrued ocean
	r2 := rows[2]
	if r2["kind"] != "accrued" || r2["service"] != "ocean" || r2["amount"] != "0.00012345" || r2["usd_rate"] != "100000" || r2["usd_value"] != "12.345" {
		t.Fatalf("row 2 mismatch: %+v", r2)
	}

	// Row 3: unpriced accrued unmineable
	r3 := rows[3]
	if r3["kind"] != "accrued" || r3["service"] != "unmineable" || r3["coin"] != "KAS" || r3["amount"] != "2.5" ||
		r3["usd_rate"] != "" || r3["usd_value"] != "" || r3["local_rate"] != "0.92" || r3["local_value"] != "" {
		t.Fatalf("row 3 mismatch: %+v", r3)
	}

	// Row 4: USD payout ignores bad stored rate (9) and uses parity 1
	r4 := rows[4]
	if r4["date"] != sunday || r4["kind"] != "payout" || r4["service"] != "honeygain" ||
		r4["usd_rate"] != "1" || r4["usd_value"] != "12.5" || r4["local_rate"] != "0.92" || r4["local_value"] != "11.5" || r4["method"] != "card" {
		t.Fatalf("row 4 mismatch: %+v", r4)
	}

	// Row 7: MYST payout on Monday
	r7 := rows[7]
	if r7["date"] != monday || r7["kind"] != "payout" || r7["service"] != "mysterium" ||
		r7["coin"] != "MYST" || r7["amount"] != "8" || r7["usd_rate"] != "0.25" || r7["usd_value"] != "2" ||
		r7["local_rate"] != "0.95" || r7["local_value"] != "1.9" || r7["method"] != "crypto" {
		t.Fatalf("row 7 mismatch: %+v", r7)
	}
}

func TestBuildCSVPoolAddressChangeStartsNewBaseline(t *testing.T) {
	readings := []store.DailyBalance{
		{Platform: "ocean", Currency: "BTC", Day: "2026-03-01", Balance: 0.01, FxRateUSD: ptr(80000), PoolAddressHash: "addr-a"},
		{Platform: "ocean", Currency: "BTC", Day: "2026-03-02", Balance: 0.012, FxRateUSD: ptr(80000), PoolAddressHash: "addr-a"},
		// New address starts with balance 0.05 — must NOT book +0.038 as accrued!
		{Platform: "ocean", Currency: "BTC", Day: "2026-03-02", Balance: 0.05, FxRateUSD: ptr(80000), PoolAddressHash: "addr-b"},
		{Platform: "ocean", Currency: "BTC", Day: "2026-03-03", Balance: 0.053, FxRateUSD: ptr(80000), PoolAddressHash: "addr-b"},
	}

	res, err := BuildCSV(context.Background(), Input{
		Start:    "2026-03-01",
		End:      "2026-03-03",
		Currency: "USD",
		Readings: readings,
		IsPool:   func(string) bool { return true },
		RatesFrom: func(context.Context, string) (map[string]float64, error) {
			return map[string]float64{"2026-03-01": 1}, nil
		},
	})
	if err != nil {
		t.Fatalf("BuildCSV: %v", err)
	}
	_, rows := parseCSV(t, res.Data)
	if len(rows) != 2 {
		t.Fatalf("len(rows) = %d, want 2:\n%s", len(rows), string(res.Data))
	}
	if rows[0]["date"] != "2026-03-02" || rows[0]["amount"] != "0.002" {
		t.Fatalf("row 0 = %+v", rows[0])
	}
	if rows[1]["date"] != "2026-03-03" || rows[1]["amount"] != "0.003" {
		t.Fatalf("row 1 = %+v", rows[1])
	}
}

func TestBuildCSVEmptyHistoryDoesNotFetchFiatRates(t *testing.T) {
	res, err := BuildCSV(context.Background(), Input{
		Start:    "2026-03-01",
		End:      "2026-03-10",
		Currency: "EUR",
		RatesFrom: func(context.Context, string) (map[string]float64, error) {
			return nil, errors.New("should not be called when there are no rows")
		},
	})
	if err != nil {
		t.Fatalf("BuildCSV(empty): %v", err)
	}
	header, rows := parseCSV(t, res.Data)
	if len(header) != len(Header) || len(rows) != 0 {
		t.Fatalf("header=%v rows=%v", header, rows)
	}
}
