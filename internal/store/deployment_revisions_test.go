package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func revision(t *testing.T, s *Store, slug string) int64 {
	t.Helper()
	revs, err := s.DeploymentRevisions()
	if err != nil {
		t.Fatal(err)
	}
	return revs[slug]
}

// Every change of a row moves its slug's revision: a deploy, a write that
// inserts the row or names another container, a delete, a removal of its
// generation and a removal mark. A write of the row's own container, the
// columns a deploy sets beside it, and a removal of another generation keep it.
func TestARowChangeMovesTheRevision(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dep := Deployment{Slug: "repocket", ContainerID: "c1", Status: "running"}
	steps := []struct {
		name  string
		do    func() error
		moves bool
	}{
		{"an insert", func() error { return s.UpsertDeployment(dep) }, true},
		{"a status write of the same container", func() error {
			d := dep
			d.Status = "stopped"
			return s.UpsertDeployment(d)
		}, false},
		{"the custom image, the copies and the wallet", func() error {
			if err := s.SetCustomImage("repocket", "x/y:1"); err != nil {
				return err
			}
			if err := s.SetInstances("repocket", 2); err != nil {
				return err
			}
			return s.SetWalletAddress("repocket", "0xabc")
		}, false},
		{"another container", func() error { return s.UpsertDeployment(Deployment{Slug: "repocket", ContainerID: "c2"}) }, true},
		{"a deploy of the same container", func() error { return s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c2"}) }, true},
		{"a removal of another generation", func() error {
			_, err := s.RemoveDeploymentGeneration("repocket", "not-this-one")
			return err
		}, false},
		{"a removal of its generation", func() error {
			_, err := s.RemoveDeploymentGeneration("repocket", gen(t, s, "repocket"))
			return err
		}, true},
		{"a removal mark", func() error { return s.MarkRemoved("repocket") }, true},
		{"a deploy", func() error { return s.RecordDeployment(dep) }, true},
		{"a delete", func() error { return s.DeleteDeployment("repocket") }, true},
		{"a delete of no row", func() error { return s.DeleteDeployment("repocket") }, false},
	}
	for _, step := range steps {
		before := revision(t, s, "repocket")
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if moved := revision(t, s, "repocket") != before; moved != step.moves {
			t.Fatalf("%s: revision %d -> %d, want moved %v", step.name, before, revision(t, s, "repocket"), step.moves)
		}
	}
}

// A write or a delete at a revision read before another process changed the
// row is refused and leaves the row as that process left it, even when the
// change removed the row. At the revision now, both go through.
func TestWritesAtAnOldRevisionAreRefused(t *testing.T) {
	dir := t.TempDir()
	refresh, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer refresh.Close()
	// other is a second Desktop process on the same store.
	other, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "x"}); err != nil {
		t.Fatal(err)
	}

	read := revision(t, refresh, "repocket")
	if err := other.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "y"}); err != nil {
		t.Fatal(err)
	}
	genY := gen(t, other, "repocket")
	if ok, err := refresh.UpsertDeploymentAt(Deployment{Slug: "repocket", ContainerID: "x"}, read); ok || err != nil {
		t.Fatalf("a write over a deploy made since: %v, %v", ok, err)
	}
	if ok, err := refresh.DeleteDeploymentAt("repocket", read); ok || err != nil {
		t.Fatalf("a delete of a deploy made since: %v, %v", ok, err)
	}
	if dep, ok, _ := other.GetDeployment("repocket"); !ok || dep.ContainerID != "y" || dep.Generation != genY {
		t.Fatalf("the deploy's row: %+v, %v", dep, ok)
	}

	read = revision(t, refresh, "repocket")
	if ok, err := other.RemoveDeploymentGeneration("repocket", genY); !ok || err != nil {
		t.Fatalf("the sweep's removal: %v, %v", ok, err)
	}
	if ok, err := refresh.UpsertDeploymentAt(Deployment{Slug: "repocket", ContainerID: "y"}, read); ok || err != nil {
		t.Fatalf("a write after a removal made since: %v, %v", ok, err)
	}
	if _, ok, _ := other.GetDeployment("repocket"); ok {
		t.Fatal("a write at an old revision brought the removed row back")
	}

	read = revision(t, refresh, "repocket")
	if ok, err := refresh.UpsertDeploymentAt(Deployment{Slug: "repocket", ContainerID: "z"}, read); !ok || err != nil {
		t.Fatalf("a write at the revision now: %v, %v", ok, err)
	}
	read = revision(t, refresh, "repocket")
	if ok, err := refresh.DeleteDeploymentAt("repocket", read); !ok || err != nil {
		t.Fatalf("a delete at the revision now: %v, %v", ok, err)
	}
}

// A store from before the revisions gets the table on Open. Each slug is at
// revision 0 then, so a refresh reads 0 and writes, and the next change
// moves the slug on from there.
func TestDeploymentRevisionsMigrate(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertDeployment(Deployment{Slug: "repocket", ContainerID: "c1"}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	raw, err := sql.Open("sqlite", filepath.Join(dir, "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`DROP TABLE deployment_revisions`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	s, err = Open(dir)
	if err != nil {
		t.Fatalf("reopening a store without revisions: %v", err)
	}
	defer s.Close()
	if revs, err := s.DeploymentRevisions(); err != nil || len(revs) != 0 {
		t.Fatalf("revisions after the upgrade: %v, %v", revs, err)
	}
	if ok, err := s.UpsertDeploymentAt(Deployment{Slug: "repocket", ContainerID: "c1", Status: "stopped"}, 0); !ok || err != nil {
		t.Fatalf("a refresh at revision 0: %v, %v", ok, err)
	}
	if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: "c2"}); err != nil {
		t.Fatal(err)
	}
	if got := revision(t, s, "repocket"); got != 1 {
		t.Fatalf("revision after the first deploy: %d", got)
	}
	if ok, err := s.UpsertDeploymentAt(Deployment{Slug: "repocket", ContainerID: "c1"}, 0); ok || err != nil {
		t.Fatalf("a refresh that read revision 0 before the deploy: %v, %v", ok, err)
	}
}

// GetDeploymentWithRevision reads the row with its slug's revision now, and
// no row as none.
func TestGetDeploymentWithRevision(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, rev, ok, err := s.GetDeploymentWithRevision("repocket"); ok || rev != 0 || err != nil {
		t.Fatalf("no row: %v, %d, %v", ok, rev, err)
	}
	for _, container := range []string{"c1", "c2"} {
		if err := s.RecordDeployment(Deployment{Slug: "repocket", ContainerID: container, Status: "running"}); err != nil {
			t.Fatal(err)
		}
		dep, rev, ok, err := s.GetDeploymentWithRevision("repocket")
		if !ok || err != nil || dep.ContainerID != container || dep.Generation != gen(t, s, "repocket") || rev != revision(t, s, "repocket") || rev == 0 {
			t.Fatalf("after deploying %s: %+v, %d, %v, %v; revision now %d", container, dep, rev, ok, err, revision(t, s, "repocket"))
		}
	}
}
