package store

import "testing"

func TestObligationAnchorsAreKeptPerAccount(t *testing.T) {
	s := openTestStore(t)
	if rows, err := s.ListObligationAnchors(); err != nil || len(rows) != 0 {
		t.Fatalf("a new store has anchors: %+v, %v", rows, err)
	}
	for _, a := range []ObligationAnchor{
		{Slug: "salad", Rule: "keep-active", AccountID: "B", AnchorAt: "2026-12-13"},
		{Slug: "salad", Rule: "keep-active", AccountID: "A", AnchorAt: "2026-02-16", AnchorCensored: true},
	} {
		if err := s.SetObligationAccountAnchor(a.Slug, a.Rule, a.AccountID, a.AnchorAt, a.AnchorCensored); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.ListObligationAnchors()
	if err != nil || len(rows) != 2 {
		t.Fatalf("ListObligationAnchors = %+v, %v", rows, err)
	}
	if rows[0].AccountID != "A" || rows[0].AnchorAt != "2026-02-16" || !rows[0].AnchorCensored ||
		rows[1].AccountID != "B" || rows[1].AnchorAt != "2026-12-13" || rows[1].AnchorCensored {
		t.Fatalf("the accounts' anchors are mixed up: %+v", rows)
	}

	// A new start for one account replaces only its own row, and "" clears it.
	if err := s.SetObligationAccountAnchor("salad", "keep-active", "A", "2026-03-01", false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetObligationAccountAnchor("salad", "keep-active", "B", "", false); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ListObligationAnchors()
	if err != nil || len(rows) != 2 || rows[0].AnchorAt != "2026-03-01" || rows[0].AnchorCensored || rows[1].AnchorAt != "" {
		t.Fatalf("after the update: %+v, %v", rows, err)
	}

	// The pre-account anchor in obligation_state is a separate value.
	if state, err := s.ListObligationState(); err != nil || len(state) != 0 {
		t.Fatalf("an account anchor wrote obligation_state: %+v, %v", state, err)
	}
}

func TestObligationAnchorsReportAFailedRead(t *testing.T) {
	s := openTestStore(t)
	_ = s.Close()
	if rows, err := s.ListObligationAnchors(); err == nil {
		t.Fatalf("a closed store returned anchors %+v with no error", rows)
	}
	if got := s.ListLatestAccountBalances(); got != nil {
		t.Fatalf("a closed store returned balances %+v", got)
	}
}

func TestASuccessfulBalanceNeedsAnAccountSelector(t *testing.T) {
	s := openTestStore(t)
	if _, _, err := s.SaveEarningsIfCredentialsMatch(EarningsRecord{Platform: "honeygain", Balance: 1, Currency: "USD"}, "", nil); err == nil {
		t.Fatal("a successful balance was saved with no account")
	}
	// A failed read has no balance to attribute, so it needs none.
	if _, _, err := s.SaveEarningsIfCredentialsMatch(EarningsRecord{Platform: "honeygain", Error: "down"}, "", nil); err != nil {
		t.Fatal(err)
	}
}

func TestAnEmptyStoreHasNoAccountHistoryToSend(t *testing.T) {
	s := openTestStore(t)
	rows, through, err := s.PendingAccountBalances("server", "desktop", 400)
	if err != nil || through != 0 || len(rows) != 0 {
		t.Fatalf("PendingAccountBalances = %+v, %d, %v", rows, through, err)
	}
	_ = s.Close()
	if _, _, err := s.PendingAccountBalances("server", "desktop", 400); err == nil {
		t.Fatal("a closed store reported nothing to send instead of an error")
	}
}
