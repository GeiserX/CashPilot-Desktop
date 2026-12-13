package services

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// Stop, Start, Restart and HoldDirect read the service's row after the
// runtime acted and write it back with the new status. A deploy or a removal
// by another Desktop process can land between that read and that write. It
// wins: the deploy's row stays as the deploy wrote it, and a removed row stays
// gone with its removal mark. The status write is dropped, with an event.

// statusOps are the four writers of a status, each with the status it writes.
var statusOps = []struct {
	name   string
	status string
	run    func(t *testing.T, m *Manager) error
}{
	{"Stop", "stopped", func(_ *testing.T, m *Manager) error { return m.Stop(context.Background(), "example") }},
	{"Start", "running", func(_ *testing.T, m *Manager) error { return m.Start(context.Background(), "example") }},
	{"Restart", "running", func(_ *testing.T, m *Manager) error { return m.Restart(context.Background(), "example") }},
	{"HoldDirect", "stopped", func(t *testing.T, m *Manager) error {
		t.Setenv(ProxiedOnlyEnv, "true")
		if got := m.HoldDirect(context.Background()); !slices.Equal(got, []string{"example"}) {
			return fmt.Errorf("HoldDirect stopped %q", got)
		}
		return nil
	}},
}

// betweenStatusReadAndWrite runs change once, inside the next status write,
// after its read of the row and before its write.
func betweenStatusReadAndWrite(t *testing.T, change func()) *bool {
	t.Helper()
	ran := false
	prev := afterStatusRead
	t.Cleanup(func() { afterStatusRead = prev })
	afterStatusRead = func(slug string) {
		if slug == "example" && !ran {
			ran = true
			change()
		}
	}
	return &ran
}

func TestAStatusWriteKeepsADeployMadeAfterItsRead(t *testing.T) {
	for _, op := range statusOps {
		t.Run(op.name, func(t *testing.T) {
			dir, st := newTestStoreInDir(t)
			recordExample(t, st, "cid-x")
			m := NewManager(&fakeProvider{listResult: []runtime.ContainerInfo{exampleIn("cid-x")}}, newTestCatalog(t), st)
			var genY string
			ran := betweenStatusReadAndWrite(t, func() { genY = recordExample(t, st, "cid-y") })
			if err := op.run(t, m); err != nil {
				t.Fatal(err)
			}
			if !*ran {
				t.Fatal("the deploy never ran")
			}
			dep, ok, err := st.GetDeployment("example")
			if err != nil || !ok || dep.ContainerID != "cid-y" || dep.Generation != genY {
				t.Fatalf("the deploy's row after the status write: %+v, %v, %v; want cid-y of generation %q", dep, ok, err, genY)
			}
			if !slices.ContainsFunc(historyOf(t, dir, "example"), func(e string) bool { return strings.HasPrefix(e, "status_kept:") }) {
				t.Fatalf("the dropped write left no event: %q", historyOf(t, dir, "example"))
			}
		})
	}
}

func TestAStatusWriteKeepsARemovalMadeAfterItsRead(t *testing.T) {
	for _, op := range statusOps {
		t.Run(op.name, func(t *testing.T) {
			dir, st := newTestStoreInDir(t)
			gen := recordExample(t, st, "cid-x")
			m := NewManager(&fakeProvider{listResult: []runtime.ContainerInfo{exampleIn("cid-x")}}, newTestCatalog(t), st)
			// The sweep in another process removes the row's generation.
			ran := betweenStatusReadAndWrite(t, func() {
				if ok, err := st.RemoveDeploymentGeneration("example", gen); !ok || err != nil {
					t.Errorf("the removal: %v, %v", ok, err)
				}
			})
			if err := op.run(t, m); err != nil {
				t.Fatal(err)
			}
			if !*ran {
				t.Fatal("the removal never ran")
			}
			if dep, ok, _ := st.GetDeployment("example"); ok {
				t.Fatalf("the status write brought the removed row back: %+v", dep)
			}
			if !marked(t, st) {
				t.Fatal("the removal mark went")
			}
			if !slices.ContainsFunc(historyOf(t, dir, "example"), func(e string) bool { return strings.HasPrefix(e, "status_kept:") }) {
				t.Fatalf("the dropped write left no event: %q", historyOf(t, dir, "example"))
			}
		})
	}
}

// Control: with nothing in between, each writes its status into the row and
// keeps the row's generation.
func TestAStatusWriteWithNothingInBetween(t *testing.T) {
	for _, op := range statusOps {
		t.Run(op.name, func(t *testing.T) {
			st := newTestStore(t)
			if err := st.RecordDeployment(store.Deployment{Slug: "example", ContainerID: "cid-x", Status: "unknown"}); err != nil {
				t.Fatal(err)
			}
			before, _, _ := st.GetDeployment("example")
			m := NewManager(&fakeProvider{listResult: []runtime.ContainerInfo{exampleIn("cid-x")}}, newTestCatalog(t), st)
			if err := op.run(t, m); err != nil {
				t.Fatal(err)
			}
			dep, ok, _ := st.GetDeployment("example")
			if !ok || dep.Status != op.status || dep.Generation != before.Generation {
				t.Fatalf("the row: %+v, %v; want status %q of generation %q", dep, ok, op.status, before.Generation)
			}
		})
	}
}
