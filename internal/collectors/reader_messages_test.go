package collectors

import (
	"context"
	"strings"
	"testing"
)

// A person who presses Collect sees the error as written here. "Collector for
// proxybase-xyz is not ported yet" and "CASHPILOT_EARNFM_SUPABASE_ANON_KEY must be
// configured" are words for the developer: they name an internal slug or an
// environment variable the person cannot set in the app. The message must say what
// CashPilotClub cannot do and what to do instead.
func TestCollectorMessagesSayWhatAPersonCanDo(t *testing.T) {
	t.Setenv("CASHPILOT_EARNFM_SUPABASE_ANON_KEY", "")
	t.Setenv("CASHPILOT_REPOCKET_FIREBASE_KEY", "")
	registry := newTestRegistry(t, &stubTransport{})
	cases := []struct {
		slug, provider string
		creds          map[string]string
	}{
		{"proxybase-xyz", "", nil},
		{"earnfm", "Earn.fm", map[string]string{"EARNFM_EMAIL": "a@example.com", "EARNFM_PASSWORD": "x"}},
		{"repocket", "Repocket", map[string]string{"REPOCKET_EMAIL": "a@example.com", "REPOCKET_PASSWORD": "x"}},
	}
	for _, c := range cases {
		record, err := registry.Collect(context.Background(), c.slug, c.creds)
		if err != nil {
			t.Fatalf("%s: %v", c.slug, err)
		}
		msg := record.Error
		for _, dev := range []string{"ported", "Collector for", "CASHPILOT_", "must be configured", c.slug + " "} {
			if strings.Contains(msg, dev) {
				t.Errorf("%s: %q holds developer words %q", c.slug, msg, dev)
			}
		}
		if !strings.Contains(msg, "website or app") {
			t.Errorf("%s: %q does not say where to check the balance instead", c.slug, msg)
		}
		if c.provider != "" && !strings.Contains(msg, c.provider) {
			t.Errorf("%s: %q does not name %s", c.slug, msg, c.provider)
		}
	}
}
