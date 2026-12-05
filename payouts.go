package main

import (
	"errors"
	"log"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/GeiserX/CashPilot-Desktop/internal/collectors"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// The payout ledger: cash-outs the user records by hand, so cashing out stops
// looking like a loss. The balance total drops by every withdrawal; lifetime
// earned is that total plus what was cashed out. Port of GeiserX/CashPilot#487.
//
// Desktop does not detect payouts from balance drops, so every entry here is one
// the user typed: a cash-out made before CashPilot was installed, or any other.

// ListPayouts returns one service's recorded cash-outs, newest first.
func (a *App) ListPayouts(slug string) ([]store.Payout, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	paid, err := a.store.ListPayouts(slug)
	for i := range paid {
		if svc, ok := a.catalog.Get(paid[i].Platform); ok {
			paid[i].Currency = svc.Cashout.CanonicalCurrency(paid[i].Currency)
		}
	}
	return paid, err
}

// RecordPayout records a cash-out for a catalog service. currency "" is the unit
// set by the cash-out policy or inferred from the balance. Enter a currency
// if neither gives one. Date "" is today, otherwise YYYY-MM-DD and not in the future.
func (a *App) RecordPayout(slug string, amount float64, currency, method, date string) (store.Payout, error) {
	if err := a.ready(); err != nil {
		return store.Payout{}, err
	}
	return a.recordPayout(slug, amount, currency, method, date, time.Now().UTC())
}

// RemovePayout removes a cash-out recorded by mistake.
func (a *App) RemovePayout(id int64) error {
	if err := a.ready(); err != nil {
		return err
	}
	return a.removePayout(id)
}

func (a *App) removePayout(id int64) error {
	removed, err := a.store.DeletePayout(id)
	if err != nil {
		return err
	}
	if !removed {
		return errors.New(i18n.T("go.app.payout.notFound"))
	}
	return nil
}

func (a *App) recordPayout(slug string, amount float64, currency, method, date string, now time.Time) (store.Payout, error) {
	svc, ok := a.catalog.Get(slug)
	if !ok {
		return store.Payout{}, errors.New(i18n.T("go.app.payout.unknownService", "slug", strconv.Quote(slug)))
	}
	if math.IsNaN(amount) || math.IsInf(amount, 0) || amount <= 0 {
		return store.Payout{}, errors.New(i18n.T("go.app.payout.amount"))
	}
	method = strings.TrimSpace(method)
	if utf8.RuneCountInString(method) > 40 {
		return store.Payout{}, errors.New(i18n.T("go.app.payout.methodLong", "n", 40))
	}
	today := now.Format("2006-01-02")
	date = strings.TrimSpace(date)
	if date != "" {
		day, err := time.Parse("2006-01-02", date)
		if err != nil {
			return store.Payout{}, errors.New(i18n.T("go.app.payout.dateInvalid", "format", "YYYY-MM-DD"))
		}
		if day.Format("2006-01-02") > today {
			return store.Payout{}, errors.New(i18n.T("go.app.payout.dateFuture"))
		}
	}
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if len(currency) > 12 {
		return store.Payout{}, errors.New(i18n.T("go.app.payout.currencyLong", "n", 12))
	}
	if currency == "" && !svc.Cashout.PreferPayoutCurrency {
		balance, err := a.balanceCurrency(slug)
		if err != nil {
			return store.Payout{}, err
		}
		currency = strings.ToUpper(strings.TrimSpace(balance))
	}
	if currency == "" {
		currency = strings.ToUpper(strings.TrimSpace(svc.Cashout.Currency))
	}
	if currency == "" {
		// unMineable pays in the coin the miner picked, so the catalog names no
		// unit. USD would be a guess.
		return store.Payout{}, errors.New(i18n.T("go.app.payout.currencyNeeded"))
	}
	currency = svc.Cashout.CanonicalCurrency(currency)
	// Only today's quote exists. A past cash-out in a token priced at it would be
	// restated by today's price, so it stays unpriced and is counted as such.
	var rate *float64
	if currency == "USD" {
		one := 1.0
		rate = &one
	} else if (date == "" || date == today) && a.exchange != nil {
		if r, ok := a.exchange.FreshUSDRate(currency); ok {
			rate = &r
		} else if currency == svc.Cashout.Currency {
			// The exchange cache may still list this asset under its retired ticker.
			for _, alias := range svc.Cashout.CurrencyAliases {
				if r, ok := a.exchange.FreshUSDRate(alias); ok {
					rate = &r
					break
				}
			}
		}
	}
	return a.store.AddPayout(store.Payout{
		Platform:  slug,
		Amount:    amount,
		Currency:  currency,
		FxRateUSD: rate,
		Method:    method,
		PaidOn:    date,
	})
}

// balanceCurrency is the unit of the service's current balance: its latest
// successful read, even when a later check failed. For a pool that read must be
// of the saved payout address (on unMineable, the address and the coin), as the
// summary's Total uses. For other services it must follow the last change to
// saved credentials. The currency is empty when there is no such read.
func (a *App) balanceCurrency(slug string) (string, error) {
	hash, pool := collectors.PoolAddressHash(slug, nil)
	if pool {
		creds, err := a.store.GetCredentials(slug)
		if err != nil {
			return "", err
		}
		if hash, _ = collectors.PoolAddressHash(slug, creds); hash == "" {
			return "", nil
		}
	}
	return a.store.LatestBalanceCurrency(slug, pool, hash)
}

// addLifetime fills PaidOut, EarnedAllTime and UnpricedPayouts on a summary
// whose Total is already computed. A ledger that cannot be read, or a display
// currency with no rate, leaves both figures nil: 0 would claim nothing was ever
// cashed out. EarnedAllTime is also nil while the balance total is unknown.
func (a *App) addLifetime(summary *EarningsSummary) {
	payouts, err := a.store.ListPayouts("")
	if err != nil {
		log.Printf("payouts: could not total cash-outs, reporting them as unknown: %v", err)
		return
	}
	var paid float64
	unpriced := 0
	for _, p := range payouts {
		if p.FxRateUSD == nil {
			unpriced++
			continue
		}
		conv, ok := a.exchange.FromUSD(p.Amount*(*p.FxRateUSD), summary.DisplayCurrency)
		if !ok {
			return
		}
		paid += conv
		if math.IsNaN(paid) || math.IsInf(paid, 0) {
			log.Print("payouts: cash-out total is outside the representable range")
			return
		}
	}
	summary.UnpricedPayouts = unpriced
	summary.PaidOut = &paid
	if summary.TotalKnown {
		all := summary.Total + paid
		if !math.IsNaN(all) && !math.IsInf(all, 0) {
			summary.EarnedAllTime = &all
		}
	}
}
