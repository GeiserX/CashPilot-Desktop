package exchange

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestFreshUSDRateRefusesStaleCacheButKeepsUSDParity(t *testing.T) {
	svc := NewService()
	svc.cryptoUSD["MYST"] = 0.25
	svc.lastFetch = time.Now().Add(-StaleThreshold - time.Minute)

	if r, ok := svc.FreshUSDRate("USD"); !ok || r != 1.0 {
		t.Fatalf("FreshUSDRate(USD) = (%v, %v), want (1, true)", r, ok)
	}
	if r, ok := svc.FreshUSDRate("MYST"); ok {
		t.Fatalf("FreshUSDRate(stale MYST) = (%v, %v), want (0, false)", r, ok)
	}
	// Dashboard ToUSD remains stale-graceful.
	if r, ok := svc.ToUSD(1, "MYST"); !ok || r != 0.25 {
		t.Fatalf("ToUSD(stale MYST) = (%v, %v), want (0.25, true)", r, ok)
	}

	svc.lastFetch = time.Now()
	if r, ok := svc.FreshUSDRate("MYST"); !ok || r != 0.25 {
		t.Fatalf("FreshUSDRate(fresh MYST) = (%v, %v), want (0.25, true)", r, ok)
	}
}

func TestFetchDailyFiatRatesUSDShortCircuits(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	svc := NewService(WithBaseURLs("", srv.URL))
	got, err := svc.FetchDailyFiatRates(context.Background(), "USD", "2026-01-01", "2026-01-31")
	if err != nil {
		t.Fatalf("FetchDailyFiatRates(USD): %v", err)
	}
	if called {
		t.Fatal("USD should not call Frankfurter")
	}
	if got["2026-01-01"] != 1.0 {
		t.Fatalf("got = %v, want {2026-01-01: 1}", got)
	}
}

func TestFetchDailyFiatRatesValidRange(t *testing.T) {
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"base": "USD",
			"start_date": "2025-11-13",
			"end_date": "2025-11-17",
			"rates": {
				"2025-11-13": {"EUR": 0.92},
				"2025-11-14": {"EUR": 0.93},
				"2025-11-17": {"EUR": 0.94}
			}
		}`))
	}))
	defer srv.Close()

	svc := NewService(WithBaseURLs("", srv.URL))
	got, err := svc.FetchDailyFiatRates(context.Background(), "EUR", "2025-11-13", "2025-11-17")
	if err != nil {
		t.Fatalf("FetchDailyFiatRates(EUR): %v", err)
	}
	if gotPath != "/2025-11-13..2025-11-17" {
		t.Fatalf("path = %q, want /2025-11-13..2025-11-17", gotPath)
	}
	if gotQuery != "from=USD&to=EUR" {
		t.Fatalf("query = %q, want from=USD&to=EUR", gotQuery)
	}
	if got["2025-11-13"] != 0.92 || got["2025-11-17"] != 0.94 {
		t.Fatalf("got = %v", got)
	}
}

func TestFetchDailyFiatRatesRejectsBadResponses(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantErrIs  error
	}{
		{"404 unknown currency", http.StatusNotFound, `{"message":"not found"}`, ErrUnknownFiat},
		{"500 upstream error", http.StatusInternalServerError, `boom`, nil},
		{"wrong base", http.StatusOK, `{"base":"EUR","rates":{"2025-11-13":{"EUR":1}}}`, nil},
		{"zero rate", http.StatusOK, `{"base":"USD","rates":{"2025-11-13":{"EUR":0}}}`, nil},
		{"negative rate", http.StatusOK, `{"base":"USD","rates":{"2025-11-13":{"EUR":-0.9}}}`, nil},
		{"date after end", http.StatusOK, `{"base":"USD","rates":{"2025-11-13":{"EUR":0.92},"2025-11-18":{"EUR":0.95}}}`, nil},
		{"does not cover start", http.StatusOK, `{"base":"USD","rates":{"2025-11-14":{"EUR":0.93}}}`, nil},
		{"empty rates", http.StatusOK, `{"base":"USD","rates":{}}`, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			svc := NewService(WithBaseURLs("", srv.URL))
			_, err := svc.FetchDailyFiatRates(context.Background(), "EUR", "2025-11-13", "2025-11-17")
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
				t.Fatalf("err = %v, want errors.Is(_, %v)", err, tc.wantErrIs)
			}
		})
	}
}
