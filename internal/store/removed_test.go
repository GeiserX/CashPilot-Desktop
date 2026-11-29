package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// A removal mark stays through UpsertDeployment: Refresh calls it without the
// deploy lock. Only ClearRemoved, called on a real re-add, forgets it.
func TestRemovedMarkStaysUntilCleared(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.MarkRemoved("honeygain"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertDeployment(Deployment{Slug: "honeygain", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.RemovedSlugs(); err != nil || !got["honeygain"] || len(got) != 1 {
		t.Fatalf("a row write cleared the mark: %v, %v", got, err)
	}
	if err := s.ClearRemoved("honeygain"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.RemovedSlugs(); err != nil || len(got) != 0 {
		t.Fatalf("cleared, still marked: %v, %v", got, err)
	}
}

// An install from before the mark: services removed then kept their credentials
// and had no mark. The first open marks each one whose newest add or remove event
// is a removal and that has no deployment row, once.
func TestUpgradeMarksTheRemovalsMadeBefore(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"honeygain", "bitping", "grass"} {
		if err := s.SaveCredentials(slug, map[string]string{"K": "v"}); err != nil {
			t.Fatal(err)
		}
	}
	s.RecordEvent("honeygain", "deployed", "")
	s.RecordEvent("honeygain", "removed", "")
	s.RecordEvent("honeygain", "health_down", "") // a later event of another kind
	// Removed, then deployed again: in use.
	s.RecordEvent("bitping", "removed", "")
	s.RecordEvent("bitping", "deployed", "")
	if err := s.UpsertDeployment(Deployment{Slug: "bitping", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	// Removed, with a row left by a later refresh: not marked.
	s.RecordEvent("repocket", "removed", "")
	if err := s.UpsertDeployment(Deployment{Slug: "repocket", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	// Removed, then deployed again, with no row now (a refresh reconciled it):
	// the newest event is the deploy, so not marked.
	s.RecordEvent("mysterium", "removed", "")
	s.RecordEvent("mysterium", "deployed", "")
	// Grass: credentials only, no events. Never marked.
	_ = s.Close()

	raw, err := sql.Open("sqlite", filepath.Join(dir, "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`DROP TABLE removed_services`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.RemovedSlugs()
	if err != nil || len(got) != 1 || !got["honeygain"] {
		t.Fatalf("upgrade marked %v, %v; want honeygain only", got, err)
	}
	// Once: a mark cleared after the upgrade does not come back on the next open.
	if err := s.ClearRemoved("honeygain"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got, err := s.RemovedSlugs(); err != nil || len(got) != 0 {
		t.Fatalf("the seed ran again: %v, %v", got, err)
	}
}

// The reminders read these with their errors: a failed read is unknown.
func TestRemovedAndCredentialReadsReturnTheirErrors(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, table := range []string{"removed_services", "credentials"} {
		if _, err := s.db.Exec("DROP TABLE " + table); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.RemovedSlugs(); err == nil {
		t.Fatal("RemovedSlugs on a missing table returned no error")
	}
	if _, err := s.CredentialSlugs(); err == nil {
		t.Fatal("CredentialSlugs on a missing table returned no error")
	}
	if got := s.ListCredentialSlugs(); got != nil {
		t.Fatalf("ListCredentialSlugs keeps failing closed to nil, got %v", got)
	}
}

// The table, its check and its seed are one transaction: a seed that fails
// leaves no table, so the next start seeds instead of skipping it for good.
func TestAFailedSeedRunsAgainOnTheNextStart(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCredentials("honeygain", map[string]string{"K": "v"}); err != nil {
		t.Fatal(err)
	}
	s.RecordEvent("honeygain", "deployed", "")
	s.RecordEvent("honeygain", "removed", "")
	_ = s.Close()
	raw, err := sql.Open("sqlite", filepath.Join(dir, "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`DROP TABLE removed_services`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	good := seedRemovedServicesSQL
	seedRemovedServicesSQL = `INSERT INTO no_such_table VALUES (1)`
	if s, err := Open(dir); err == nil {
		_ = s.Close()
		seedRemovedServicesSQL = good
		t.Fatal("the seed failed and Open said nothing")
	}
	seedRemovedServicesSQL = good

	s, err = Open(dir)
	if err != nil {
		t.Fatalf("the restart after a failed seed: %v", err)
	}
	defer s.Close()
	if got, err := s.RemovedSlugs(); err != nil || !got["honeygain"] {
		t.Fatalf("the restart did not seed: %v, %v", got, err)
	}
}
