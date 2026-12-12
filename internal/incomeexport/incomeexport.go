// Package incomeexport builds the tax-ready income CSV mirroring the web
// CashPilot's app/income_export.py column names and semantics.
package incomeexport

import (
	"bytes"
	"context"
	"encoding/csv"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/GeiserX/CashPilot-Desktop/internal/exchange"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// Header matches GeiserX/CashPilot app/income_export.py HEADER verbatim.
var Header = []string{
	"date",
	"period_start",
	"kind",
	"service",
	"coin",
	"amount",
	"usd_rate",
	"usd_value",
	"local_currency",
	"local_rate",
	"local_value",
	"method",
}

// Input holds the snapshots and lookup callbacks needed to build an income CSV.
type Input struct {
	// Start and End bound the exported UTC days (YYYY-MM-DD, inclusive). Empty
	// Start includes all history up to End.
	Start    string
	End      string
	Currency string
	// Readings are closing successful daily readings up to End in chronological
	// order (including readings before Start, which supply opening baselines).
	Readings []store.DailyBalance
	// Payouts are confirmed cash-outs in [Start, End], oldest first.
	Payouts []store.Payout
	// IsPool reports whether a service slug uses pool accrual ("accrued") rather
	// than withdrawable service credit ("earned").
	IsPool func(slug string) bool
	// RatesFrom fetches daily USD->Currency ECB rates starting from the first
	// exported row's UTC day through End. Called lazily only when at least one
	// row is exported.
	RatesFrom func(ctx context.Context, firstDay string) (map[string]float64, error)
}

// Result is the rendered CSV payload and the earliest exported UTC day (empty
// when the export contains only the header).
type Result struct {
	Data     []byte
	FirstDay string
}

type earnedStep struct {
	platform string
	since    string
	date     string
	currency string
	amount   float64
	rate     *float64
}

type seriesKey struct {
	accountID       string
	platform        string
	poolAddressHash string
}

type prevReading struct {
	currency string
	balance  float64
	day      string
}

func usdRate(currency string, stored *float64) *float64 {
	if currency == "USD" {
		one := 1.0
		return &one
	}
	if stored == nil || math.IsNaN(*stored) || math.IsInf(*stored, 0) || *stored <= 0 {
		return nil
	}
	v := *stored
	return &v
}

func csvSafe(text string) string {
	if text == "" {
		return ""
	}
	if strings.HasPrefix(text, "\t") || strings.HasPrefix(text, "\r") || strings.HasPrefix(text, "\n") {
		return "'" + text
	}
	trimmed := strings.TrimLeftFunc(text, unicode.IsSpace)
	for _, prefix := range []string{"=", "+", "-", "@", "＝", "＋", "－", "＠"} {
		if strings.HasPrefix(trimmed, prefix) {
			return "'" + text
		}
	}
	return text
}

func fmtFloat(value *float64, places int) string {
	if value == nil || math.IsNaN(*value) || math.IsInf(*value, 0) {
		return ""
	}
	v := *value
	if v == 0 {
		return "0"
	}
	s := strconv.FormatFloat(v, 'f', places, 64)
	if strings.ContainsRune(s, '.') {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	if s == "-0" {
		return "0"
	}
	return s
}

func rateOn(days []string, rates map[string]float64, day string) *float64 {
	idx := sort.SearchStrings(days, day)
	if idx < len(days) && days[idx] == day {
		v := rates[days[idx]]
		return &v
	}
	if idx > 0 {
		v := rates[days[idx-1]]
		return &v
	}
	return nil
}

func buildRow(
	day, periodStart, kind, service, coin string,
	amount float64,
	usdR *float64,
	localCurrency string,
	localR *float64,
	method string,
) []string {
	var usdVal, localVal *float64
	if usdR != nil {
		u := amount * (*usdR)
		usdVal = &u
		if localR != nil {
			l := u * (*localR)
			localVal = &l
		}
	}
	amt := amount
	return []string{
		day,
		periodStart,
		kind,
		csvSafe(service),
		csvSafe(coin),
		fmtFloat(&amt, 12),
		fmtFloat(usdR, 12),
		fmtFloat(usdVal, 8),
		csvSafe(localCurrency),
		fmtFloat(localR, 12),
		fmtFloat(localVal, 8),
		csvSafe(method),
	}
}

// BuildCSV produces the dated income CSV in chronological order.
func BuildCSV(ctx context.Context, in Input) (Result, error) {
	currency := strings.ToUpper(strings.TrimSpace(in.Currency))
	if currency == "" {
		currency = "USD"
	}

	// Compute positive native deltas per (platform, account, poolAddressHash) series in day order.
	readings := append([]store.DailyBalance(nil), in.Readings...)
	sort.SliceStable(readings, func(i, j int) bool {
		if readings[i].Day != readings[j].Day {
			return readings[i].Day < readings[j].Day
		}
		return readings[i].Platform < readings[j].Platform
	})
	prev := make(map[seriesKey]prevReading)
	var steps []earnedStep
	for _, r := range readings {
		if in.End != "" && r.Day > in.End {
			continue
		}
		cur := strings.ToUpper(strings.TrimSpace(r.Currency))
		if cur == "" {
			cur = "USD"
		}
		key := seriesKey{platform: r.Platform, accountID: r.AccountID, poolAddressHash: r.PoolAddressHash}
		before, hasBefore := prev[key]
		prev[key] = prevReading{currency: cur, balance: r.Balance, day: r.Day}
		if !hasBefore || before.currency != cur {
			continue
		}
		delta := r.Balance - before.balance
		if delta <= 0 || exchange.PointsCurrencies[cur] {
			continue
		}
		if in.Start != "" && r.Day < in.Start {
			continue
		}
		steps = append(steps, earnedStep{
			platform: r.Platform,
			since:    before.day,
			date:     r.Day,
			currency: cur,
			amount:   delta,
			rate:     usdRate(cur, r.FxRateUSD),
		})
	}

	// Keep steps and payouts in chronological order even if a caller passes
	// readings grouped by platform.
	sort.SliceStable(steps, func(i, j int) bool {
		if steps[i].date != steps[j].date {
			return steps[i].date < steps[j].date
		}
		return steps[i].platform < steps[j].platform
	})

	// Filter payouts to [Start, End] in case caller passed an unfiltered slice,
	// and skip internal points currencies just like earnings readings.
	var payouts []store.Payout
	for _, p := range in.Payouts {
		if in.Start != "" && p.PaidOn < in.Start {
			continue
		}
		if in.End != "" && p.PaidOn > in.End {
			continue
		}
		if exchange.PointsCurrencies[strings.ToUpper(strings.TrimSpace(p.Currency))] {
			continue
		}
		payouts = append(payouts, p)
	}
	sort.SliceStable(payouts, func(i, j int) bool {
		if payouts[i].PaidOn != payouts[j].PaidOn {
			return payouts[i].PaidOn < payouts[j].PaidOn
		}
		return payouts[i].ID < payouts[j].ID
	})

	var (
		fiatLoaded bool
		fiatRates  map[string]float64
		fiatDays   []string
		firstDay   string
	)
	localRate := func(day string) (*float64, error) {
		if !fiatLoaded {
			firstDay = day
			if in.RatesFrom != nil {
				rates, err := in.RatesFrom(ctx, day)
				if err != nil {
					return nil, err
				}
				fiatRates = rates
				fiatDays = make([]string, 0, len(rates))
				for d := range rates {
					fiatDays = append(fiatDays, d)
				}
				sort.Strings(fiatDays)
			}
			fiatLoaded = true
		}
		return rateOn(fiatDays, fiatRates, day), nil
	}

	kindFor := func(slug string) string {
		if in.IsPool != nil && in.IsPool(slug) {
			return "accrued"
		}
		return "earned"
	}

	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.UseCRLF = true
	if err := w.Write(Header); err != nil {
		return Result{}, err
	}

	si, pi := 0, 0
	for si < len(steps) || pi < len(payouts) {
		if pi < len(payouts) && (si >= len(steps) || payouts[pi].PaidOn < steps[si].date) {
			p := payouts[pi]
			pi++
			lr, err := localRate(p.PaidOn)
			if err != nil {
				return Result{}, err
			}
			coin := strings.ToUpper(strings.TrimSpace(p.Currency))
			if coin == "" {
				coin = "USD"
			}
			amt := max(0.0, p.Amount)
			row := buildRow(
				p.PaidOn,
				"",
				"payout",
				p.Platform,
				coin,
				amt,
				usdRate(coin, p.FxRateUSD),
				currency,
				lr,
				p.Method,
			)
			if err := w.Write(row); err != nil {
				return Result{}, err
			}
		} else {
			s := steps[si]
			si++
			lr, err := localRate(s.date)
			if err != nil {
				return Result{}, err
			}
			row := buildRow(
				s.date,
				s.since,
				kindFor(s.platform),
				s.platform,
				s.currency,
				s.amount,
				s.rate,
				currency,
				lr,
				"",
			)
			if err := w.Write(row); err != nil {
				return Result{}, err
			}
		}
	}

	w.Flush()
	if err := w.Error(); err != nil {
		return Result{}, err
	}
	return Result{Data: buf.Bytes(), FirstDay: firstDay}, nil
}
