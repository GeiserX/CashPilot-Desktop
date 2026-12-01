package collectors

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

func TestCollectPersistsUSDRateAtReadingTime(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Stand-in HTTP responses for honeygain (USD) and supportxmr (XMR).
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(req.URL.Path, "/users/tokens"):
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"data":{"access_token":"sample"}}`)),
				}, nil
			case strings.Contains(req.URL.Host, "honeygain"):
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"data":{"payout":{"usd_cents":1250}}}`)),
				}, nil
			case strings.Contains(req.URL.Host, "supportxmr"):
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"lastHash":1700000000,"totalHashes":1000,"amtPaid":0,"amtDue":50000000000}`)),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Body:       io.NopCloser(strings.NewReader("unexpected")),
				}, nil
			}
		}),
	}

	rates := map[string]float64{"XMR": 180.5}
	reg := NewRegistry(
		st,
		WithHTTPClient(client),
		WithUSDRate(func(currency string) (float64, bool) {
			r, ok := rates[currency]
			return r, ok
		}),
	)

	// USD reading always records 1.0 even without consulting the map.
	hg, err := reg.Collect(context.Background(), "honeygain", map[string]string{
		"HONEYGAIN_EMAIL":    "sample@example.test",
		"HONEYGAIN_PASSWORD": "sample-word",
	})
	if err != nil {
		t.Fatalf("Collect(honeygain): %v", err)
	}
	if hg.Error != "" {
		t.Fatalf("honeygain error: %s", hg.Error)
	}
	if hg.FxRateUSD == nil || *hg.FxRateUSD != 1.0 {
		t.Fatalf("honeygain FxRateUSD = %v, want 1.0", hg.FxRateUSD)
	}

	// Token reading stores the live USD rate when known.
	xmr, err := reg.Collect(context.Background(), "supportxmr", map[string]string{"SUPPORTXMR_ADDRESS": supportXMRFund})
	if err != nil {
		t.Fatalf("Collect(supportxmr): %v", err)
	}
	if xmr.Error != "" {
		t.Fatalf("supportxmr error: %s", xmr.Error)
	}
	if xmr.FxRateUSD == nil || *xmr.FxRateUSD != 180.5 {
		t.Fatalf("supportxmr FxRateUSD = %v, want 180.5", xmr.FxRateUSD)
	}

	// Missing rate leaves FxRateUSD nil, never 0 or invented.
	delete(rates, "XMR")
	xmrUnpriced, err := reg.Collect(context.Background(), "supportxmr", map[string]string{"SUPPORTXMR_ADDRESS": supportXMRFund})
	if err != nil {
		t.Fatalf("Collect(supportxmr unpriced): %v", err)
	}
	if xmrUnpriced.Error != "" {
		t.Fatalf("supportxmr unpriced error: %s", xmrUnpriced.Error)
	}
	if xmrUnpriced.FxRateUSD != nil {
		t.Fatalf("supportxmr unpriced FxRateUSD = %v, want nil", *xmrUnpriced.FxRateUSD)
	}

	// Failed reading leaves FxRateUSD nil.
	failed, err := reg.Collect(context.Background(), "not-a-service", nil)
	if err != nil {
		t.Fatalf("Collect(failed): %v", err)
	}
	if failed.Error == "" || failed.FxRateUSD != nil {
		t.Fatalf("failed reading = %+v, want error and nil FxRateUSD", failed)
	}
}
