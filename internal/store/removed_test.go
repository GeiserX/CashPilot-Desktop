package store

import "testing"

// A removal mark lasts until the service is deployed again.
func TestRemovedMarkClearsOnTheNextDeploy(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.MarkRemoved("honeygain"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.RemovedSlugs(); err != nil || !got["honeygain"] || len(got) != 1 {
		t.Fatalf("marked: %v, %v", got, err)
	}
	if err := s.UpsertDeployment(Deployment{Slug: "honeygain", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.RemovedSlugs(); err != nil || len(got) != 0 {
		t.Fatalf("deployed again, still marked: %v, %v", got, err)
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
