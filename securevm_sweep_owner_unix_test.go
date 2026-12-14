//go:build !windows

package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// sweepTwoManagers is a store and two services managers on one data folder,
// as two Desktop processes have.
func sweepTwoManagers(t *testing.T) (*store.Store, *services.Manager, *services.Manager) {
	t.Helper()
	dir := t.TempDir()
	open := func() (*store.Store, *services.Manager) {
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		cat, err := catalog.LoadEmbedded(serviceFiles)
		if err != nil {
			t.Fatal(err)
		}
		return st, services.NewManager(runtime.NewDockerProvider(), cat, st)
	}
	st, m := open()
	_, other := open()
	return st, m, other
}

func desktopLabels(service string) map[string]string {
	return map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: service}
}

// A custom service of Desktop's that runs an earner's image is a host copy of
// that earner, but its changes take its own lock, not the earner's. The sweep
// takes the custom service's lock, so a redeploy of it in another process
// waits for the sweep, and the copy that redeploy makes stays.
func TestSweepLocksTheServiceACopyBelongsTo(t *testing.T) {
	sock := sweepSocketEnv(t)
	d := sweepSocketEngine(t, sock, "engine-a")
	st, m, other := sweepTwoManagers(t)
	const image = "repocket/repocket:2.6.0"
	first := d.Seed(harness.Container{Name: "cashpilot-custom-example", Image: image, State: "running", Labels: desktopLabels("custom-example")})
	second := ""
	var done <-chan struct{}
	var redeployErr error
	s := newHostCopySweeper(runtime.ListHostCopies, m.RemoveOnEngine, runtime.RemoveHostCopy, st)
	s.resolved = runtime.ResolvedEngine
	s.canon = runtime.CanonicalEngine
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sweepHoldAround(s, m, nil, func() {
		// The redeploy replaces the copy under the custom service's lock.
		done = sweepQueued(t, func() {
			redeployErr = otherProcessHolds(ctx, other, []string{"custom-example"}, func() {
				second = d.Seed(harness.Container{Name: "cashpilot-custom-example", Image: image, State: "running", Labels: desktopLabels("custom-example")})
			})
		})
	})
	run, err := sweepOnce(ctx, s)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if done == nil {
		t.Fatal("the redeploy never ran")
	}
	<-done
	if redeployErr != nil {
		t.Fatalf("the redeploy: %v", redeployErr)
	}
	if !slices.Contains(run.removed, "cashpilot-custom-example") {
		t.Fatalf("the sweep removed %q, want the first copy", run.removed)
	}
	if _, ok := d.Container(first); ok {
		t.Fatal("the first copy stayed")
	}
	if c, ok := d.Container("cashpilot-custom-example"); !ok || c.ID != second {
		t.Fatalf("the redeploy's copy: %+v, %v, want %s", c, ok, second)
	}
}

// A run that ends done but finds a copy of a service it did not lock leaves
// that service to the next run, which takes it, though nothing is owed.
func TestSweepRunsAgainForACopyItFoundLate(t *testing.T) {
	sock := sweepSocketEnv(t)
	d := sweepSocketEngine(t, sock, "engine-a")
	st, m := sweepSocketStore(t)
	creds := map[string]string{"RP_EMAIL": "someone@example.com", "RP_API_KEY": "0123abcd-0123-4abc-8abc-0123456789ab"}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := m.DeployWith(ctx, "repocket", creds, services.DeployOptions{}); err != nil {
		t.Fatal(err)
	}
	dep, _, err := st.GetDeployment("repocket")
	if err != nil {
		t.Fatal(err)
	}
	scan, err := runtime.ListHostCopies(ctx)
	if err != nil || len(scan.Copies) != 1 {
		t.Fatalf("list: %+v, %v", scan, err)
	}
	ref := scan.Copies[0].Ref()
	// An earlier run ended done and owes repocket's removal.
	const install = "install-1"
	owed := store.SweepOwed{Slug: "repocket", Addr: ref.Addr, Socket: ref.Socket, Daemon: ref.Daemon, Gen: dep.Generation}
	if err := st.RecordSecureVMSweep(store.SecureVMSweep{InstallID: install, Done: true, Owed: []store.SweepOwed{owed}}); err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(1_800_000_000, 0)
	s := newHostCopySweeper(runtime.ListHostCopies, m.RemoveOnEngine, runtime.RemoveHostCopy, st)
	s.resolved = runtime.ResolvedEngine
	s.canon = runtime.CanonicalEngine
	s.now = func() time.Time { return clock }
	late := ""
	sweepHoldAround(s, m, func() {
		late = d.Seed(harness.Container{Name: "cashpilot-earnfm", Image: "earnfm/earnfm-client:1.0.0", State: "running", Labels: desktopLabels("earnfm")})
	}, nil)
	if ran, err := s.sweep(ctx, install); !ran || !errors.Is(err, errSweepCopyLate) {
		t.Fatalf("the first run: %v, %v; want the late copy left", ran, err)
	}
	if _, ok := d.Container(late); !ok {
		t.Fatal("the first run took the late copy")
	}
	rec, _, err := st.GetSecureVMSweep(install)
	if err != nil || !rec.Done || len(rec.Owed) != 0 {
		t.Fatalf("after the first run: %+v, %v; want done with repocket settled", rec, err)
	}
	clock = clock.Add(2 * sweepRetry)
	if ran, err := s.sweep(ctx, install); !ran || err != nil {
		t.Fatalf("the second run: ran %v, %v", ran, err)
	}
	if _, ok := d.Container(late); ok {
		t.Fatal("the late copy stayed after the next run")
	}
	if rec, _, err = st.GetSecureVMSweep(install); err != nil || !rec.Done || len(rec.Owed) != 0 || len(rec.Late) != 0 || !slices.Contains(rec.Removed, "cashpilot-earnfm") {
		t.Fatalf("after the second run: %+v, %v", rec, err)
	}
	clock = clock.Add(2 * sweepRetry)
	if ran, err := s.sweep(ctx, install); ran || err != nil {
		t.Fatalf("a third run: ran %v, %v; want none", ran, err)
	}
}

// A custom service of Desktop's that runs an earner's image goes the way the
// Remove button removes it, by its own row: the sweep owes the custom
// service's entry, the services remove that row and its container, and
// nothing of it stays. A late copy of it holds back only its own service,
// never an entry of the earner its image is of.
func TestSweepRemovesACustomServiceByItsOwnRow(t *testing.T) {
	const image = "repocket/repocket:2.6.0"
	setup := func(t *testing.T) (*harness.Docker, *store.Store, *services.Manager, *hostCopySweeper, *[]string) {
		sock := sweepSocketEnv(t)
		d := sweepSocketEngine(t, sock, "engine-a")
		st, m := sweepSocketStore(t)
		var asked []string
		removeSlug := func(ctx context.Context, slug string, ref allow.EngineRef, gen string) error {
			asked = append(asked, slug)
			return m.RemoveOnEngine(ctx, slug, ref, gen)
		}
		s := newHostCopySweeper(runtime.ListHostCopies, removeSlug, runtime.RemoveHostCopy, st)
		s.resolved = runtime.ResolvedEngine
		s.canon = runtime.CanonicalEngine
		return d, st, m, s, &asked
	}
	t.Run("its row", func(t *testing.T) {
		d, st, m, s, asked := setup(t)
		sweepHold(s, m)
		id := d.Seed(harness.Container{Name: "cashpilot-custom-example", Image: image, State: "running", Labels: desktopLabels("custom-example")})
		if err := st.UpsertDeployment(store.Deployment{Slug: "custom-example", ContainerID: id, Name: "cashpilot-custom-example", Image: image, Status: "running", Runtime: "existing-docker"}); err != nil {
			t.Fatal(err)
		}
		var owed []store.SweepOwed
		ahead := func(o []store.SweepOwed) error { owed = append(owed, o...); return nil }
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		run, err := s.removeOurs(ctx, nil, ahead, nil, nil)
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		if len(owed) != 1 || owed[0].Slug != "custom-example" {
			t.Fatalf("owed %+v, want the custom service's entry", owed)
		}
		if !slices.Equal(*asked, []string{"custom-example"}) {
			t.Fatalf("the services were asked to remove %q, want the custom service", *asked)
		}
		if dep, ok, err := st.GetDeployment("custom-example"); err != nil || ok {
			t.Fatalf("the custom service's row stayed: %+v, %v", dep, err)
		}
		if _, ok := d.Container(id); ok {
			t.Fatal("the custom service's container stayed")
		}
		if !slices.Equal(run.removed, []string{"cashpilot-custom-example"}) || len(run.owed) != 0 {
			t.Fatalf("removed %q, owed %+v", run.removed, run.owed)
		}
	})
	t.Run("a late copy of it", func(t *testing.T) {
		d, _, m, s, _ := setup(t)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		scan, err := runtime.ListHostCopies(ctx)
		if err != nil || len(scan.Read) != 1 {
			t.Fatalf("list: %+v, %v", scan, err)
		}
		ref := scan.Read[0]
		// An entry of the earner, whose row went since: it settles once a
		// list reads its engine with no copy of the earner there.
		owed := store.SweepOwed{Slug: "repocket", Addr: ref.Addr, Socket: ref.Socket, Daemon: ref.Daemon, Gen: "gone"}
		late := ""
		sweepHoldAround(s, m, func() {
			late = d.Seed(harness.Container{Name: "cashpilot-custom-example", Image: image, State: "running", Labels: desktopLabels("custom-example")})
		}, nil)
		run, err := s.removeOurs(ctx, nil, nil, []store.SweepOwed{owed}, nil)
		if !errors.Is(err, errSweepCopyLate) {
			t.Fatalf("sweep = %v, want the late copy left", err)
		}
		if _, ok := d.Container(late); !ok {
			t.Fatal("the late copy went")
		}
		if !slices.Equal(run.late, []string{"custom-example"}) {
			t.Fatalf("late %q, want the custom service", run.late)
		}
		if len(run.owed) != 0 || !slices.Equal(run.settled, []store.SweepOwed{owed}) {
			t.Fatalf("owed %+v, settled %+v; the earner's entry was held back", run.owed, run.settled)
		}
	})
}
