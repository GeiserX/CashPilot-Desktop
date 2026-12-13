package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func openStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// A deploy records its row with the generation it labelled its containers
// with; a deploy that names none gets a new one. Every generation the row
// has is kept in the slug's set, the one a refresh gives a row it inserts
// too, and DeploymentSnapshot reads the set with the row and its revision.
func TestRecordDeploymentKeepsEveryGenerationOfTheRow(t *testing.T) {
	s := openStore(t)
	if err := s.UpsertDeployment(Deployment{Slug: "repocket", ContainerID: "c0"}); err != nil {
		t.Fatal(err)
	}
	g0 := gen(t, s, "repocket")
	if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c1", Generation: "g1"}); err != nil {
		t.Fatal(err)
	}
	if got := gen(t, s, "repocket"); got != "g1" {
		t.Fatalf("generation %q, want the deploy's g1", got)
	}
	if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c2"}); err != nil {
		t.Fatal(err)
	}
	g2 := gen(t, s, "repocket")
	if g2 == "" || g2 == "g1" || g2 == g0 {
		t.Fatalf("a deploy with no generation got %q", g2)
	}
	// A status write of the same container keeps the generation and adds none.
	if err := s.UpsertDeployment(Deployment{Slug: "repocket", ContainerID: "c2", Status: "stopped"}); err != nil {
		t.Fatal(err)
	}
	dep, rev, gens, ok, err := s.DeploymentSnapshot("repocket")
	if err != nil || !ok || dep.Generation != g2 || rev != revision(t, s, "repocket") {
		t.Fatalf("snapshot %+v, %d, %v, %v", dep, rev, ok, err)
	}
	if len(gens) != 3 || !gens[g0] || !gens["g1"] || !gens[g2] {
		t.Fatalf("generations %v, want %s, g1 and %s", gens, g0, g2)
	}
	if _, _, _, ok, err := s.DeploymentSnapshot("other"); ok || err != nil {
		t.Fatalf("no row: %v, %v", ok, err)
	}
}

// A proxied copy beside the row is recorded with the row's generation, only
// while the row is still that generation, and its record moves the revision.
func TestSaveProxiedCopyAtNeedsItsGeneration(t *testing.T) {
	s := openStore(t)
	if err := s.SaveProxiedCopyAt(1, "repocket", nil, "g1"); !errors.Is(err, ErrRowMoved) {
		t.Fatalf("no row: %v", err)
	}
	if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c1", Generation: "g1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveProxiedCopyAt(1, "repocket", nil, "g0"); !errors.Is(err, ErrRowMoved) {
		t.Fatalf("another generation: %v", err)
	}
	before := revision(t, s, "repocket")
	if err := s.SaveProxiedCopyAt(1, "repocket", []string{"risk"}, "g1"); err != nil {
		t.Fatal(err)
	}
	if after := revision(t, s, "repocket"); after != before+1 {
		t.Fatalf("revision %d, want %d", after, before+1)
	}
	copies, err := s.ListProxiedCopies(0)
	if err != nil || len(copies) != 1 || copies[0].Generation != "g1" || len(copies[0].Acknowledged) != 1 {
		t.Fatalf("records %+v, %v", copies, err)
	}
	// A routed copy has no row beside it, and no generation.
	if err := s.SaveProxiedCopy(1, "repocket", nil); err != nil {
		t.Fatal(err)
	}
	if copies, _ := s.ListProxiedCopies(0); copies[0].Generation != "" {
		t.Fatalf("a routed record kept %q", copies[0].Generation)
	}
}

// The row goes, with the proxied records of the generations the removal read
// and those with none, and the removal mark, only at the revision it read
// them at. A record of another generation stays. A revision that moved, or
// another generation, keeps everything.
func TestRemoveDeploymentGenerationAt(t *testing.T) {
	setup := func(t *testing.T) (*Store, int64, map[string]bool) {
		s := openStore(t)
		if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c1", Generation: "g1"}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveProxiedCopyAt(1, "repocket", nil, "g1"); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveProxiedCopy(2, "repocket", nil); err != nil {
			t.Fatal(err)
		}
		// A record another process wrote beside a later generation.
		if _, err := s.db.Exec(`INSERT INTO proxied_copies(proxy_id, slug, created_at, generation) VALUES(3, 'repocket', 'now', 'g9')`); err != nil {
			t.Fatal(err)
		}
		_, rev, gens, _, err := s.DeploymentSnapshot("repocket")
		if err != nil {
			t.Fatal(err)
		}
		return s, rev, gens
	}
	t.Run("at its revision", func(t *testing.T) {
		s, rev, gens := setup(t)
		if ok, err := s.RemoveDeploymentGenerationAt("repocket", "g1", rev, gens); !ok || err != nil {
			t.Fatalf("%v, %v", ok, err)
		}
		if _, ok, _ := s.GetDeployment("repocket"); ok {
			t.Fatal("the row stayed")
		}
		if marks, _ := s.RemovedSlugs(); !marks["repocket"] {
			t.Fatal("no removal mark")
		}
		if copies, _ := s.ListProxiedCopies(0); len(copies) != 1 || copies[0].ProxyID != 3 {
			t.Fatalf("records %+v, want only the later generation's", copies)
		}
	})
	t.Run("the revision moved", func(t *testing.T) {
		s, rev, gens := setup(t)
		if err := s.SaveProxiedCopyAt(4, "repocket", nil, "g1"); err != nil {
			t.Fatal(err)
		}
		if ok, err := s.RemoveDeploymentGenerationAt("repocket", "g1", rev, gens); ok || err != nil {
			t.Fatalf("%v, %v", ok, err)
		}
		if _, ok, _ := s.GetDeployment("repocket"); !ok {
			t.Fatal("the row went")
		}
		if copies, _ := s.ListProxiedCopies(0); len(copies) != 4 {
			t.Fatalf("records %+v, want all four", copies)
		}
		if marks, _ := s.RemovedSlugs(); marks["repocket"] {
			t.Fatal("marked removed")
		}
	})
	t.Run("another generation", func(t *testing.T) {
		s, rev, gens := setup(t)
		if ok, err := s.RemoveDeploymentGenerationAt("repocket", "g0", rev, gens); ok || err != nil {
			t.Fatalf("%v, %v", ok, err)
		}
		if _, ok, _ := s.GetDeployment("repocket"); !ok {
			t.Fatal("the row went")
		}
	})
}

// A database from before the generations set and the proxied records'
// generation opens: the set starts with each row's generation, a record has
// none, and a removal of the row then takes that record with it.
func TestDeploymentGenerationsMigrate(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveProxiedCopy(1, "repocket", nil); err != nil {
		t.Fatal(err)
	}
	g := gen(t, s, "repocket")
	_ = s.Close()
	raw, err := sql.Open("sqlite", filepath.Join(dir, "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE deployment_generations`, `ALTER TABLE proxied_copies DROP COLUMN generation`} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_ = raw.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatalf("reopening a store from before: %v", err)
	}
	defer s.Close()
	_, rev, gens, ok, err := s.DeploymentSnapshot("repocket")
	if err != nil || !ok || len(gens) != 1 || !gens[g] {
		t.Fatalf("snapshot after the upgrade: %v, %v, %v", gens, ok, err)
	}
	if copies, err := s.ListProxiedCopies(0); err != nil || len(copies) != 1 || copies[0].Generation != "" {
		t.Fatalf("records after the upgrade: %+v, %v", copies, err)
	}
	if ok, err := s.RemoveDeploymentGenerationAt("repocket", g, rev, gens); !ok || err != nil {
		t.Fatalf("removal after the upgrade: %v, %v", ok, err)
	}
	if copies, _ := s.ListProxiedCopies(0); len(copies) != 0 {
		t.Fatalf("records %+v left", copies)
	}
}

// generationRows is how many generations the slug's set holds.
func generationRows(t *testing.T, s *Store, slug string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM deployment_generations WHERE slug = ?`, slug).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A removal that commits takes the slug's generations with the row, so the
// set never outlives the rows it was kept for. Another slug's stay.
func TestARemovalClearsItsGenerations(t *testing.T) {
	s := openStore(t)
	for _, g := range []string{"g0", "g1"} {
		if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c-" + g, Generation: g}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecordDeployment(Deployment{Slug: "other", ContainerID: "o1", Generation: "o1"}); err != nil {
		t.Fatal(err)
	}
	_, rev, gens, _, err := s.DeploymentSnapshot("repocket")
	if err != nil || generationRows(t, s, "repocket") != 2 {
		t.Fatalf("control: %d generations, %v", generationRows(t, s, "repocket"), err)
	}
	if ok, err := s.RemoveDeploymentGenerationAt("repocket", "g1", rev, gens); !ok || err != nil {
		t.Fatalf("%v, %v", ok, err)
	}
	if n := generationRows(t, s, "repocket"); n != 0 {
		t.Fatalf("%d generations left after the removal", n)
	}
	if n := generationRows(t, s, "other"); n != 1 {
		t.Fatalf("another slug's generations: %d", n)
	}
}

// A deploy that records after the removal's snapshot moves the revision, so
// the removal's transaction does not run, and every generation stays: the
// new one and the ones the removal read.
func TestARedeployAfterTheSnapshotKeepsTheGenerations(t *testing.T) {
	s := openStore(t)
	if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c1", Generation: "g1"}); err != nil {
		t.Fatal(err)
	}
	_, rev, gens, _, err := s.DeploymentSnapshot("repocket")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c2", Generation: "g2"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RemoveDeploymentGenerationAt("repocket", "g1", rev, gens); ok || err != nil {
		t.Fatalf("%v, %v", ok, err)
	}
	if n := generationRows(t, s, "repocket"); n != 2 {
		t.Fatalf("%d generations, want g1 and g2", n)
	}
	if gen(t, s, "repocket") != "g2" {
		t.Fatal("the redeploy's row went")
	}
}

// The Remove button deletes the row whatever its generation, and the slug's
// generations with it, in the same transaction.
func TestDeleteDeploymentClearsTheGenerations(t *testing.T) {
	s := openStore(t)
	if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c1", Generation: "g1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDeployment("repocket"); err != nil {
		t.Fatal(err)
	}
	if n := generationRows(t, s, "repocket"); n != 0 {
		t.Fatalf("%d generations left", n)
	}
}
