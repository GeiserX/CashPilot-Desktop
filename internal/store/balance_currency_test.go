package store

import (
	"maps"
	"strings"
	"testing"
)

func TestLatestBalanceCurrencyFollowsSavedCredentials(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	const slug = "earnapp"
	account := map[string]string{"token": "first-fixture"}
	saveBalance := func(platform, currency, readError string) {
		t.Helper()
		// Every reading has the same timestamp. The cutoff and lookup must
		// use insertion order even when the clock cannot distinguish them.
		_, err := s.SaveEarnings(EarningsRecord{
			Platform: platform, Currency: currency, Error: readError, CreatedAt: "2026-07-01T00:00:00Z",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	wantCurrency := func(st *Store, platform, want string) {
		t.Helper()
		got, err := st.LatestBalanceCurrency(platform, false, "")
		if err != nil || got != want {
			t.Fatalf("LatestBalanceCurrency(%q) = %q, %v; want %q", platform, got, err, want)
		}
	}

	saveBalance(slug, "EUR", "")
	saveBalance("honeygain", "USD", "")
	wantCurrency(s, slug, "EUR")
	if err := s.SaveCredentials(slug, account); err != nil {
		t.Fatal(err)
	}
	wantCurrency(s, slug, "")
	wantCurrency(s, "honeygain", "USD")

	saveBalance(slug, "GBP", "")
	saveBalance(slug, "USD", "balance unavailable")
	if err := s.SaveCredentials(slug, account); err != nil {
		t.Fatal(err)
	}
	wantCurrency(s, slug, "GBP")
	if err := s.DeleteCredentials(slug); err != nil {
		t.Fatal(err)
	}
	wantCurrency(s, slug, "")

	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	wantCurrency(reopened, slug, "")
	creds, err := reopened.GetCredentials(slug)
	if err != nil || len(creds) != 0 {
		t.Fatalf("credentials after deletion = %v, %v; want an empty account", creds, err)
	}
	saveBalance(slug, "CAD", "")
	wantCurrency(reopened, slug, "CAD")
}

func TestLatestBalanceCurrencyMatchesPoolAddress(t *testing.T) {
	s := openTestStore(t)
	const slug = "unmineable"
	for _, reading := range []EarningsRecord{
		{Platform: slug, PoolAddressHash: "current-hash", Currency: "DOGE"},
		{Platform: slug, PoolAddressHash: "previous-hash", Currency: "XMR"},
		{Platform: slug, PoolAddressHash: "current-hash", Currency: "USD", Error: "pool unavailable"},
	} {
		if _, err := s.SaveEarnings(reading); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SaveCredentials(slug, map[string]string{"PAYOUT_COIN": "DOGE"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.LatestBalanceCurrency(slug, true, "current-hash")
	if err != nil || got != "DOGE" {
		t.Fatalf("pool currency = %q, %v; want DOGE from the matching address", got, err)
	}
}

func TestSaveCredentialsReplacesUnreadableCredentialsAndResetsCurrency(t *testing.T) {
	s := openTestStore(t)
	const slug = "earnapp"
	if _, err := s.SaveEarnings(EarningsRecord{Platform: slug, Currency: "EUR"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO credentials(slug, value, updated_at) VALUES(?, 'invalid ciphertext', datetime('now'))`, slug); err != nil {
		t.Fatal(err)
	}
	// A corrupt value cannot be used to establish that an empty save was a no-op.
	if err := s.SaveCredentials(slug, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	creds, err := s.GetCredentials(slug)
	if err != nil || len(creds) != 0 {
		t.Fatalf("recovered credentials = %v, %v; want a readable empty account", creds, err)
	}
	if got, err := s.LatestBalanceCurrency(slug, false, ""); err != nil || got != "" {
		t.Fatalf("currency after recovering credentials = %q, %v; want no inferred currency", got, err)
	}
}

func TestCredentialCurrencyCutoffRollsBackOnDatabaseErrors(t *testing.T) {
	for _, tc := range []struct {
		name, fault, repair, wantError string
	}{
		{
			name:      "read credentials",
			fault:     "ALTER TABLE credentials RENAME TO unavailable_credentials",
			repair:    "ALTER TABLE unavailable_credentials RENAME TO credentials",
			wantError: "no such table: credentials",
		},
		{
			name:      "write credentials",
			fault:     "PRAGMA query_only = ON",
			repair:    "PRAGMA query_only = OFF",
			wantError: "readonly database",
		},
		{
			name: "write cutoff",
			fault: `CREATE TRIGGER refuse_cutoff BEFORE INSERT ON earnings_currency_cutoffs
				BEGIN SELECT RAISE(ABORT, 'cutoff write refused'); END`,
			repair:    "DROP TRIGGER refuse_cutoff",
			wantError: "cutoff write refused",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			const slug = "earnapp"
			original := map[string]string{"token": "first-fixture"}
			replacement := map[string]string{"token": "second-fixture"}
			if err := s.SaveCredentials(slug, original); err != nil {
				t.Fatal(err)
			}
			if _, err := s.SaveEarnings(EarningsRecord{Platform: slug, Currency: "EUR"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(tc.fault); err != nil {
				t.Fatal(err)
			}
			if err := s.SaveCredentials(slug, replacement); err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("save with database fault = %v; want %q", err, tc.wantError)
			}
			if _, err := s.db.Exec(tc.repair); err != nil {
				t.Fatal(err)
			}
			if got, err := s.GetCredentials(slug); err != nil || !maps.Equal(got, original) {
				t.Fatalf("credentials after failed save = %v, %v; want the original account", got, err)
			}
			if got, err := s.LatestBalanceCurrency(slug, false, ""); err != nil || got != "EUR" {
				t.Fatalf("currency after failed save = %q, %v; want EUR", got, err)
			}

			if err := s.SaveCredentials(slug, replacement); err != nil {
				t.Fatal(err)
			}
			if got, err := s.LatestBalanceCurrency(slug, false, ""); err != nil || got != "" {
				t.Fatalf("currency after retry = %q, %v; want no inferred currency", got, err)
			}
		})
	}
}

func TestCredentialsAndCurrencyReportClosedStore(t *testing.T) {
	s := openTestStore(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCredentials("earnapp", map[string]string{"token": "fixture"}); err == nil {
		t.Fatal("saving credentials on a closed store should fail")
	}
	if got, err := s.LatestBalanceCurrency("earnapp", false, ""); err == nil || got != "" {
		t.Fatalf("currency on a closed store = %q, %v; want an error", got, err)
	}
}
