package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/exchange"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/incomeexport"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

var (
	isoDatePattern  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
)

// ExportIncomeCSV builds the tax-ready income CSV for [start, end] in currency
// and opens a save dialog. Empty start exports all available history through
// end; empty end defaults to today (UTC); empty currency defaults to USD.
// Returns the chosen file path, or "" if the user cancels the save dialog.
func (a *App) ExportIncomeCSV(start, end, currency string) (string, error) {
	if err := a.ready(); err != nil {
		return "", err
	}
	return a.exportIncomeCSV(start, end, currency, time.Now().UTC())
}

func (a *App) exportIncomeCSV(start, end, currency string, now time.Time) (string, error) {
	start = strings.TrimSpace(start)
	end = strings.TrimSpace(end)
	for _, field := range []struct{ name, val string }{{"start", start}, {"end", end}} {
		if field.val == "" {
			continue
		}
		if !isoDatePattern.MatchString(field.val) {
			return "", errors.New(i18n.T("go.app.incomeExport.dateInvalid", "format", "YYYY-MM-DD"))
		}
		parsed, err := time.Parse("2006-01-02", field.val)
		if err != nil || parsed.Format("2006-01-02") != field.val {
			return "", errors.New(i18n.T("go.app.incomeExport.dateInvalid", "format", "YYYY-MM-DD"))
		}
	}

	today := now.UTC().Format("2006-01-02")
	if end == "" {
		end = today
	}
	if end > today {
		return "", errors.New(i18n.T("go.app.incomeExport.endFuture"))
	}
	if start != "" && start > end {
		return "", errors.New(i18n.T("go.app.incomeExport.startAfterEnd"))
	}

	currency = strings.ToUpper(strings.TrimSpace(currency))
	if currency == "" {
		currency = "USD"
	}
	if !currencyPattern.MatchString(currency) {
		return "", errors.New(i18n.T("go.app.incomeExport.currencyInvalid"))
	}

	readings, err := a.store.ListIncomeDailyReadings(end)
	if err != nil {
		return "", err
	}
	payouts, err := a.store.ListPayoutsInRange(start, end)
	if err != nil {
		return "", err
	}

	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	res, err := incomeexport.BuildCSV(ctx, incomeexport.Input{
		Start:    start,
		End:      end,
		Currency: currency,
		Readings: readings,
		Payouts:  payouts,
		IsPool: func(slug string) bool {
			if a.catalog == nil {
				return false
			}
			svc, ok := a.catalog.Get(slug)
			return ok && svc.Collector.Accrual == "pool"
		},
		RatesFrom: func(ctx context.Context, firstDay string) (map[string]float64, error) {
			if currency == "USD" {
				return map[string]float64{firstDay: 1.0}, nil
			}
			if a.exchange == nil {
				return nil, errors.New(i18n.T("go.app.incomeExport.ratesFailed"))
			}
			rates, err := a.exchange.FetchDailyFiatRates(ctx, currency, firstDay, end)
			if errors.Is(err, exchange.ErrUnknownFiat) {
				return nil, errors.New(i18n.T("go.app.incomeExport.unknownFiat", "currency", currency))
			}
			if err != nil {
				return nil, errors.New(i18n.T("go.app.incomeExport.ratesFailed"))
			}
			return rates, nil
		},
	})
	if err != nil {
		return "", err
	}

	effectiveStart := start
	if effectiveStart == "" {
		if res.FirstDay != "" {
			effectiveStart = res.FirstDay
		} else {
			effectiveStart = end
		}
	}

	path, err := a.askWhereToSave(wailsruntime.SaveDialogOptions{
		Title:                i18n.T("go.app.incomeExport.saveTitle"),
		DefaultFilename:      fmt.Sprintf("cashpilot-income-%s_%s-%s.csv", effectiveStart, end, currency),
		CanCreateDirectories: true,
		Filters: []wailsruntime.FileFilter{
			{DisplayName: i18n.T("go.app.incomeExport.filter", "patterns", "*.csv"), Pattern: "*.csv"},
		},
	})
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(path) == "" {
		return "", nil
	}
	if err := os.WriteFile(path, res.Data, 0o600); err != nil {
		return "", fmt.Errorf("%s: %w", i18n.T("go.app.incomeExport.saveFailed"), err)
	}
	return path, nil
}
