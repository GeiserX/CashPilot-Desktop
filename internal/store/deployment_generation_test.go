package store

import (
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
)

// gen is slug's Generation as the store holds it, "" without a row.
func gen(t *testing.T, s *Store, slug string) string {
	t.Helper()
	dep, ok, err := s.GetDeployment(slug)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return ""
	}
	return dep.Generation
}

// UpsertDeployment gives a row its generation when it inserts it. The
// refresh, a stop and a start write the row again with it and keep it,
// while the row names the same container; a removal followed by a deploy
// gives the new row another one. A write that brings back a row removed
// since, with the old row's generation in hand, starts a new one too.
func TestDeploymentGenerationIsSetOnInsertOnly(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.UpsertDeployment(Deployment{Slug: "repocket", ContainerID: "c1", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	first := gen(t, s, "repocket")
	if first == "" {
		t.Fatal("an inserted row has no generation")
	}
	// The refresh writes what it lists; a stop writes the row it read.
	if err := s.UpsertDeployment(Deployment{Slug: "repocket", ContainerID: "c1", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	dep, _, _ := s.GetDeployment("repocket")
	dep.Status = "stopped"
	if err := s.UpsertDeployment(dep); err != nil {
		t.Fatal(err)
	}
	if got := gen(t, s, "repocket"); got != first {
		t.Fatalf("an update changed the generation from %q to %q", first, got)
	}
	if err := s.DeleteDeployment("repocket"); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertDeployment(Deployment{Slug: "repocket", ContainerID: "c3", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	second := gen(t, s, "repocket")
	if second == "" || second == first {
		t.Fatalf("the next deployment has generation %q, the first had %q", second, first)
	}
	if err := s.DeleteDeployment("repocket"); err != nil {
		t.Fatal(err)
	}
	dep.Generation = second
	if err := s.UpsertDeployment(dep); err != nil {
		t.Fatal(err)
	}
	if got := gen(t, s, "repocket"); got == "" || got == second || got == first {
		t.Fatalf("a row written back after its removal kept generation %q", got)
	}
}

// The generation follows the container. A refresh that lists another
// container under the slug, as one another process just made, writes its
// ID and gives the row a new generation, so a removal that read the first
// row never takes the new container. The same ID keeps the generation.
func TestUpsertDeploymentOfAnotherContainerGivesANewGeneration(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.UpsertDeployment(Deployment{Slug: "repocket", ContainerID: "c1", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	first := gen(t, s, "repocket")
	if err := s.UpsertDeployment(Deployment{Slug: "repocket", ContainerID: "c1", Status: "stopped"}); err != nil {
		t.Fatal(err)
	}
	if got := gen(t, s, "repocket"); got != first {
		t.Fatalf("a write of the same container changed the generation from %q to %q", first, got)
	}
	if err := s.UpsertDeployment(Deployment{Slug: "repocket", ContainerID: "c2", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	dep, _, _ := s.GetDeployment("repocket")
	if dep.Generation == "" || dep.Generation == first || dep.ContainerID != "c2" {
		t.Fatalf("a write of another container: %+v, the first generation %q", dep, first)
	}
}

// A deploy or a restore writes its row with RecordDeployment: a new
// generation each time, over a row that is there too, while the custom
// image, the copy count and the wallet address stay.
func TestRecordDeploymentGivesANewGeneration(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c1", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	first := gen(t, s, "repocket")
	if first == "" {
		t.Fatal("a recorded row has no generation")
	}
	if err := s.SetInstances("repocket", 2); err != nil {
		t.Fatal(err)
	}
	// The same container ID: only RecordDeployment's own rule gives the
	// row a new generation, never the change of container.
	if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c1", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	dep, _, _ := s.GetDeployment("repocket")
	if dep.Generation == "" || dep.Generation == first || dep.ContainerID != "c1" || dep.Instances != 2 {
		t.Fatalf("a deploy over the row: %+v, the first generation %q", dep, first)
	}
	second := dep.Generation
	if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c2", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	dep, _, _ = s.GetDeployment("repocket")
	if dep.Generation == "" || dep.Generation == second || dep.ContainerID != "c2" || dep.Instances != 2 {
		t.Fatalf("a deploy of another container: %+v, the generation before %q", dep, second)
	}
}

// RemoveDeploymentGeneration deletes the row only while it is the
// generation given, says whether it did, and marks only the slug whose row
// it deleted removed.
func TestRemoveDeploymentGeneration(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if ok, err := s.RemoveDeploymentGeneration("repocket", "g"); ok || err != nil {
		t.Fatalf("no row: %v, %v", ok, err)
	}
	if err := s.UpsertDeployment(Deployment{Slug: "repocket", ContainerID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertDeployment(Deployment{Slug: "iproyal", ContainerID: "c2"}); err != nil {
		t.Fatal(err)
	}
	g := gen(t, s, "repocket")
	if ok, err := s.RemoveDeploymentGeneration("repocket", g+"x"); ok || err != nil || gen(t, s, "repocket") != g {
		t.Fatalf("another generation: %v, %v; the row is %q", ok, err, gen(t, s, "repocket"))
	}
	if ok, err := s.RemoveDeploymentGeneration("repocket", g); !ok || err != nil {
		t.Fatalf("its generation: %v, %v", ok, err)
	}
	if gen(t, s, "repocket") != "" || gen(t, s, "iproyal") == "" {
		t.Fatal("the delete took the wrong rows")
	}
	if marks, err := s.RemovedSlugs(); err != nil || !marks["repocket"] || marks["iproyal"] {
		t.Fatalf("marks %v, %v", marks, err)
	}
}

// A deployments table from before the generation gets the column on Open,
// and each row in it a generation of its own, which the next Open keeps.
func TestDeploymentsMigrateTheGenerationColumn(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	raw, err := sql.Open("sqlite", filepath.Join(dir, "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE deployments`,
		`CREATE TABLE deployments (slug TEXT PRIMARY KEY, container_id TEXT NOT NULL, name TEXT NOT NULL, image TEXT NOT NULL,
			status TEXT NOT NULL, runtime TEXT NOT NULL, cpu_percent REAL NOT NULL DEFAULT 0, memory_mb REAL NOT NULL DEFAULT 0,
			custom_image TEXT NOT NULL DEFAULT '', instances INTEGER NOT NULL DEFAULT 1, wallet_address TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`INSERT INTO deployments (slug, container_id, name, image, status, runtime, created_at, updated_at)
			VALUES ('repocket', 'c1', 'cashpilot-repocket', 'repocket/repocket', 'running', 'docker', 'then', 'then'),
			       ('iproyal', 'c2', 'cashpilot-iproyal', 'iproyal/pawns-cli', 'running', 'docker', 'then', 'then')`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_ = raw.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatalf("reopening a table without generation: %v", err)
	}
	a, b := gen(t, s, "repocket"), gen(t, s, "iproyal")
	if a == "" || b == "" || a == b {
		t.Fatalf("generations %q and %q", a, b)
	}
	_ = s.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if gen(t, s, "repocket") != a || gen(t, s, "iproyal") != b {
		t.Fatal("a later Open changed the generations")
	}
}

// The window and the --daemon helper can open the same store at once, the
// first time after an update that adds columns. Both find a column missing
// and add it; the one whose ALTER comes second finds it there and opens
// all the same.
func TestOpenConcurrentAddsMissingColumns(t *testing.T) {
	for round := 0; round < 20; round++ {
		dir := t.TempDir()
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertDeployment(Deployment{Slug: "repocket", ContainerID: "c1", Status: "running"}); err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
		raw, err := sql.Open("sqlite", filepath.Join(dir, "cashpilot-desktop.db"))
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range []string{
			`ALTER TABLE deployments DROP COLUMN generation`,
			`ALTER TABLE proxied_copies DROP COLUMN tripped`,
			`ALTER TABLE securevm_sweeps DROP COLUMN owed`,
		} {
			if _, err := raw.Exec(q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		_ = raw.Close()
		start := make(chan struct{})
		errs := make(chan error, 6)
		var wg sync.WaitGroup
		for range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				s, err := Open(dir)
				if err == nil {
					err = s.Close()
				}
				errs <- err
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("round %d: Open = %v", round, err)
			}
		}
		s, err = Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		if gen(t, s, "repocket") == "" {
			t.Fatalf("round %d: the row has no generation", round)
		}
		_ = s.Close()
	}
}
