package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSecureVMPlacementsRoundTrip(t *testing.T) {
	s := openTestStore(t)
	this, other := strings.Repeat("ab", 16), strings.Repeat("cd", 16)
	if _, ok, err := s.GetSecureVMPlacement("repocket"); ok || err != nil {
		t.Fatalf("an empty table has a record: %v %v", ok, err)
	}
	sent := time.Unix(1796000000, 0)
	if err := s.UpsertSecureVMPlacement(SecureVMPlacement{Slug: "repocket", State: PlacementDeploying, InstallID: this, SentAt: sent}); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.GetSecureVMPlacement("repocket")
	if err != nil || !ok || got.State != PlacementDeploying || got.InstallID != this || !got.SentAt.Equal(sent) || got.ContainerID != "" || got.UpdatedAt.IsZero() {
		t.Fatalf("read back %+v, %v %v", got, ok, err)
	}
	id := strings.Repeat("0f", 32)
	if err := s.UpsertSecureVMPlacement(SecureVMPlacement{Slug: "repocket", State: PlacementPlaced, InstallID: this, SentAt: sent, ContainerID: id}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSecureVMPlacement("repocket"); got.State != PlacementPlaced || got.ContainerID != id {
		t.Fatalf("a second write did not replace the first: %+v", got)
	}
	// A state the table does not know never lands.
	if err := s.UpsertSecureVMPlacement(SecureVMPlacement{Slug: "earnfm", State: "running", InstallID: this}); err == nil {
		t.Fatal("the table took the state running")
	}
	if _, ok, _ := s.GetSecureVMPlacement("earnfm"); ok {
		t.Fatal("a refused state left a record")
	}
	// No sent_at reads as zero.
	if err := s.UpsertSecureVMPlacement(SecureVMPlacement{Slug: "earnfm", State: PlacementPlaced, InstallID: other}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetSecureVMPlacement("earnfm"); !got.SentAt.IsZero() {
		t.Fatalf("no sent_at reads %v", got.SentAt)
	}
	if err := s.UpsertSecureVMPlacement(SecureVMPlacement{Slug: "iproyal", State: PlacementRemoving, InstallID: this}); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListSecureVMPlacements()
	if err != nil || len(list) != 3 || list[0].Slug != "earnfm" || list[1].Slug != "iproyal" || list[2].Slug != "repocket" {
		t.Fatalf("list %+v, %v", list, err)
	}
	// Clear keeps only the records of the install in force.
	if n, err := s.ClearSecureVMPlacements(this); err != nil || n != 1 {
		t.Fatalf("clear kept %s: %d, %v", this, n, err)
	}
	if _, ok, _ := s.GetSecureVMPlacement("earnfm"); ok {
		t.Fatal("a record of another install stayed")
	}
	if _, ok, _ := s.GetSecureVMPlacement("repocket"); !ok {
		t.Fatal("a record of this install went")
	}
	if err := s.DeleteSecureVMPlacement("iproyal"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.GetSecureVMPlacement("iproyal"); ok {
		t.Fatal("a deleted record stayed")
	}
	if err := s.DeleteSecureVMPlacement("iproyal"); err != nil {
		t.Fatalf("deleting no record: %v", err)
	}
	if n, err := s.ClearSecureVMPlacements(""); err != nil || n != 1 {
		t.Fatalf("clear all: %d, %v", n, err)
	}
	if list, _ := s.ListSecureVMPlacements(); len(list) != 0 {
		t.Fatalf("records after clear all: %+v", list)
	}
}

// A database from before placement has no securevm_placements table. Opening
// it adds the table and keeps what was there.
func TestSecureVMPlacementsMigrateAnOlderDatabase(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveEarnings(EarningsRecord{Platform: "honeygain", Balance: 21, Currency: "USD"}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	raw, err := sql.Open("sqlite", filepath.Join(dir, "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"securevm_placements", "securevm_sweeps"} {
		if _, err := raw.Exec(`DROP TABLE ` + table); err != nil {
			t.Fatalf("%s should exist after Open: %v", table, err)
		}
	}
	_ = raw.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatalf("reopening an older database: %v", err)
	}
	defer s.Close()
	if list, err := s.ListSecureVMPlacements(); err != nil || len(list) != 0 {
		t.Fatalf("the migrated table lists %+v, %v", list, err)
	}
	if _, ok, err := s.GetSecureVMSweep(strings.Repeat("ab", 16)); ok || err != nil {
		t.Fatalf("the migrated sweeps table: %v %v", ok, err)
	}
	if got := s.ListLatestEarnings(); len(got) != 1 || got[0].Balance != 21 {
		t.Fatalf("the old earnings are gone: %+v", got)
	}
}
