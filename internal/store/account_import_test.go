package store

import "testing"

func TestAccountImportCheckpointBoundedByRead(t *testing.T) {
	st := openTestStore(t)
	save := func(platform string, amount float64) EarningsRecord {
		t.Helper()
		row, _, err := st.SaveEarningsIfCredentialsMatch(EarningsRecord{Platform: platform, Currency: "USD", Balance: amount}, "same handle", nil)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	first := save("honeygain", 10)
	other := save("repocket", 10)
	if first.AccountID == other.AccountID {
		t.Fatal("local ID reused across providers")
	}
	rows, through, err := st.PendingAccountBalances("server", "desktop", 400)
	if err != nil || len(rows) != 2 {
		t.Fatalf("initial pending rows %+v, %v", rows, err)
	}
	last := save("honeygain", 11)
	if last.AccountID != first.AccountID {
		t.Fatal("unstable local ID")
	}
	if err := st.ConfirmAccountBalances("server", "desktop", through); err != nil {
		t.Fatal(err)
	}
	rows, _, err = st.PendingAccountBalances("server", "desktop", 400)
	if err != nil || len(rows) != 1 || rows[0].Balance != 11 {
		t.Fatalf("concurrent close lost %+v, %v", rows, err)
	}
	for _, pair := range [][2]string{{"other", "desktop"}, {"server", "other"}} {
		rows, _, err = st.PendingAccountBalances(pair[0], pair[1], 400)
		if err != nil || len(rows) != 2 {
			t.Fatalf("wrong checkpoint for %v: %+v, %v", pair, rows, err)
		}
	}
}

func TestAccountMigrationLeavesLegacyReadingsUnassigned(t *testing.T) {
	st := openTestStore(t)
	if _, err := st.db.Exec(`
    ALTER TABLE earnings DROP COLUMN account_id;
    DROP TABLE earnings_accounts;
    DROP TABLE earnings_imports;
    INSERT INTO earnings(platform,balance,currency,created_at) VALUES('honeygain',10,'USD',datetime('now'));
 `); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveCredentials("honeygain", map[string]string{"HONEYGAIN_EMAIL": "new@example.test"}); err != nil {
		t.Fatal(err)
	}
	if err := st.migrate(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SaveEarningsIfCredentialsMatch(EarningsRecord{Platform: "honeygain", Balance: 10, Currency: "USD"}, "new@example.test", nil); err != nil {
		t.Fatal(err)
	}
	if err := st.migrate(); err != nil {
		t.Fatal(err)
	}
	daily, err := st.DailyBalances(1)
	if err != nil || len(daily) != 2 || daily[0].AccountID != "" || daily[1].AccountID == "" {
		t.Fatalf("unexpected migration %+v %v", daily, err)
	}
}
