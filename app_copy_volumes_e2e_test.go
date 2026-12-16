package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
)

// Traffmonetizer keeps its device id in $HOME/.config/traffmonetizer, and the
// catalog mounts traffmonetizer-data at HOME (/var/lib/tm) with
// docker.volume_per_copy. Copy N mounts traffmonetizer-data-N, so each copy keeps
// its own device id across updates and no two copies share one. These drive the
// real catalog entry through the bindings the interface calls, against the fake
// daemon.

const tmVolume = "traffmonetizer-data"

// tmMounts is what a Traffmonetizer container mounts, as "source:target".
func tmMounts(t *testing.T, app *appUnderTest, name string) []string {
	t.Helper()
	c, ok := app.Docker.Container(name)
	if !ok {
		t.Fatalf("%s is not in the runtime; have %v", name, app.Docker.Names())
	}
	out := make([]string, 0, len(c.Mounts))
	for _, m := range c.Mounts {
		if !m.Anonymous {
			out = append(out, m.Source+":"+m.Target)
		}
	}
	return out
}

func deployTraffmonetizer(t *testing.T, app *appUnderTest, copies int) {
	t.Helper()
	creds := map[string]string{"TRAFFMONETIZER_TOKEN": "not-a-real-token"}
	if _, err := app.DeployService("traffmonetizer", creds, nil, &copies); err != nil {
		t.Fatalf("DeployService(%d): %v", copies, err)
	}
}

func hasVolume(app *appUnderTest, name string) bool {
	return slices.Contains(app.Docker.Volumes(), name)
}

// Two copies get two volumes, each at HOME, and a redeploy mounts the same volume
// on the same copy again.
func TestEachTraffmonetizerCopyKeepsItsOwnVolume(t *testing.T) {
	app := newAppUnderTest(t)
	want := map[string]string{
		"cashpilot-traffmonetizer":   tmVolume + ":/var/lib/tm",
		"cashpilot-traffmonetizer-2": tmVolume + "-2:/var/lib/tm",
	}
	for round := 1; round <= 2; round++ {
		deployTraffmonetizer(t, app, 2)
		for name, mount := range want {
			if got := tmMounts(t, app, name); !slices.Equal(got, []string{mount}) {
				t.Errorf("deploy %d: %s mounts %v, want [%s]", round, name, got, mount)
			}
			c, _ := app.Docker.Container(name)
			if !slices.Contains(c.Env, "HOME=/var/lib/tm") {
				t.Errorf("deploy %d: %s env %v, want HOME=/var/lib/tm", round, name, c.Env)
			}
		}
	}
}

// Scaling down removes the copies above the new count and each one's own volume.
// Copy 1's volume, and the volume of a copy that stays, are never touched.
func TestScalingTraffmonetizerDownRemovesOnlyThatCopysVolume(t *testing.T) {
	app := newAppUnderTest(t)
	deployTraffmonetizer(t, app, 3)
	for _, v := range []string{tmVolume, tmVolume + "-2", tmVolume + "-3"} {
		if !hasVolume(app, v) {
			t.Fatalf("control: %s was never made; volumes %v", v, app.Docker.Volumes())
		}
	}

	deployTraffmonetizer(t, app, 2)
	if _, ok := app.Docker.Container("cashpilot-traffmonetizer-3"); ok {
		t.Fatal("copy 3 survived the scale-down to 2")
	}
	if hasVolume(app, tmVolume+"-3") {
		t.Errorf("copy 3's volume survived the scale-down to 2: %v", app.Docker.Volumes())
	}
	if !hasVolume(app, tmVolume) || !hasVolume(app, tmVolume+"-2") {
		t.Errorf("the scale-down to 2 removed a volume of a copy that stays: %v", app.Docker.Volumes())
	}

	deployTraffmonetizer(t, app, 1)
	if got := app.Docker.Volumes(); !slices.Equal(got, []string{tmVolume}) {
		t.Errorf("after the scale-down to 1 the volumes are %v, want only %s", got, tmVolume)
	}
}

// Removing the service keeps every copy's volume, as it keeps copy 1's, unless the
// owner deletes the data: then every copy's volume goes.
func TestRemovingTraffmonetizerDeletesCopyVolumesOnlyWithItsData(t *testing.T) {
	app := newAppUnderTest(t)
	deployTraffmonetizer(t, app, 2)
	if err := app.RemoveService("traffmonetizer", false, false, ""); err != nil {
		t.Fatalf("RemoveService: %v", err)
	}
	if got := app.Docker.Volumes(); !slices.Equal(got, []string{tmVolume, tmVolume + "-2"}) {
		t.Fatalf("a removal that keeps the data left volumes %v, want both copies'", got)
	}

	deployTraffmonetizer(t, app, 2)
	if err := app.RemoveService("traffmonetizer", true, false, ""); err != nil {
		t.Fatalf("RemoveService(deleteData): %v", err)
	}
	if names := app.Docker.Names(); len(names) != 0 {
		t.Fatalf("containers left: %v", names)
	}
	if got := app.Docker.Volumes(); len(got) != 0 {
		t.Fatalf("a removal that deletes the data left volumes %v", got)
	}
}

// A copy's volume Docker refuses to delete is reported, never a clean success:
// removing the service with its data still removes every container and the
// row, then names the volume that stayed. A volume already gone is no failure.
func TestARemovalReportsACopyVolumeLeftOnDisk(t *testing.T) {
	app := newAppUnderTest(t)
	deployTraffmonetizer(t, app, 3)
	app.Docker.FailVolumeRemove(tmVolume + "-2")
	// Gone already, as after a docker volume rm by hand: it stays no failure.
	app.Docker.DropVolume(tmVolume + "-3")
	err := app.RemoveService("traffmonetizer", true, false, "")
	if err == nil || !strings.Contains(err.Error(), tmVolume+"-2") {
		t.Fatalf("RemoveService(deleteData) = %v, want an error naming %s-2", err, tmVolume)
	}
	if strings.Contains(err.Error(), tmVolume+"-3") {
		t.Errorf("a deleted volume was reported as left: %v", err)
	}
	if names := app.Docker.Names(); len(names) != 0 {
		t.Fatalf("containers left: %v", names)
	}
	if got := app.Docker.Volumes(); !slices.Equal(got, []string{tmVolume + "-2"}) {
		t.Fatalf("volumes left %v, want only the refused %s-2", got, tmVolume)
	}
	if _, ok, _ := app.store.GetDeployment("traffmonetizer"); ok {
		t.Fatal("the deployment row stayed although the service was removed")
	}
}

// A scale-down whose copy volume Docker refuses still removes the copy and goes
// on, then names the volume that stayed: the copy is gone, so nothing else will.
// The deploy itself worked, so the answer never asks for a retry.
func TestAScaleDownGoesOnWhenACopyVolumeStays(t *testing.T) {
	app := newAppUnderTest(t)
	deployTraffmonetizer(t, app, 3)
	app.Docker.FailVolumeRemove(tmVolume + "-3")
	one := 1
	_, err := app.DeployService("traffmonetizer", map[string]string{"TRAFFMONETIZER_TOKEN": "not-a-real-token"}, nil, &one)
	var left *runtime.VolumesLeftError
	if !errors.As(err, &left) || !strings.Contains(err.Error(), tmVolume+"-3") {
		t.Fatalf("DeployService(1) = %v, want an error naming %s-3", err, tmVolume)
	}
	var partial savedPartialDeployError
	if errors.As(err, &partial) {
		t.Fatalf("a deploy that worked asks for a retry: %v", err)
	}
	if dep, ok, _ := app.store.GetDeployment("traffmonetizer"); !ok || dep.Instances != 1 {
		t.Fatalf("deployment after the scale-down = %+v (found %v), want 1 instance", dep, ok)
	}
	if names := app.Docker.Names(); !slices.Equal(names, []string{"cashpilot-traffmonetizer"}) {
		t.Fatalf("containers after the scale-down: %v", names)
	}
	if got := app.Docker.Volumes(); !slices.Equal(got, []string{tmVolume, tmVolume + "-3"}) {
		t.Fatalf("volumes after the scale-down %v, want copy 1's and the refused %s-3", got, tmVolume)
	}
}

// useCatalog gives app the embedded catalog with Traffmonetizer's entry changed by
// edit, or dropped when edit returns nil, as after a catalog update.
func useCatalog(t *testing.T, app *appUnderTest, edit func([]byte) []byte) {
	t.Helper()
	files := fstest.MapFS{}
	err := fs.WalkDir(serviceFiles, "services", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, err := fs.ReadFile(serviceFiles, path)
		if err != nil {
			return err
		}
		if path == "services/bandwidth/traffmonetizer.yml" {
			if raw = edit(raw); raw == nil {
				return nil
			}
		}
		files[path] = &fstest.MapFile{Data: raw}
		return nil
	})
	if err != nil {
		t.Fatalf("reading the embedded catalog: %v", err)
	}
	cat, err := catalog.LoadEmbedded(files)
	if err != nil {
		t.Fatalf("catalog.LoadEmbedded: %v", err)
	}
	app.catalog = cat
	app.services = services.NewManager(app.runtime, cat, app.store)
}

// leftAfter is the plan's list of the volumes a removal leaves, as the interface
// reads it from JSON: leftWhenDeleted when the data goes, leftWhenKept otherwise.
func leftAfter(t *testing.T, plan runtime.RemovalPlan, deleteData bool) []string {
	t.Helper()
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var read struct {
		LeftWhenKept    []string `json:"leftWhenKept"`
		LeftWhenDeleted []string `json:"leftWhenDeleted"`
	}
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	left := read.LeftWhenKept
	if deleteData {
		left = read.LeftWhenDeleted
	}
	out := slices.Clone(left)
	slices.Sort(out)
	return out
}

// anonymousVolume is a name the way Docker names an anonymous volume: 64 hex digits.
func anonymousVolume(n int) string { return fmt.Sprintf("%064x", 0xa0000+n) }

// seedDesktop seeds a container the app made, with labels on top of Desktop's own.
func seedDesktop(app *appUnderTest, name string, labels map[string]string, mounts ...harness.Mount) {
	all := map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: "traffmonetizer"}
	for k, v := range labels {
		all[k] = v
	}
	app.Docker.Seed(harness.Container{Name: name, Image: "traffmonetizer/cli_v2:1.0.0", State: "running", Labels: all, Mounts: mounts})
}

// After a removal, every volume still on the daemon is one the plan said may be
// left, for both answers to "delete the data too", and every named volume the plan
// said would be left is. An unnamed volume the plan names may go with its
// container: Docker keeps one another container still uses, so the plan never says
// it is deleted, and the message after the removal names what the check finds.
// Every container a removal touches counts: the service, its copies, what a deploy
// set aside beside either, and the copies that run through a proxy.
func TestThePlanNamesEveryVolumeARemovalLeaves(t *testing.T) {
	cases := map[string]struct {
		copies int
		edit   func([]byte) []byte
		setup  func(app *appUnderTest)
		kept   []string
		delete []string
	}{
		// A direct service with a copy through proxy 3: removing the service removes
		// that copy's containers, but never its own volume. The tunnel's anonymous
		// secret volume goes with the tunnel either way.
		"with a proxied copy": {
			copies: 1,
			setup: func(app *appUnderTest) {
				seedDesktop(app, "cashpilot-traffmonetizer-p3", map[string]string{runtime.LabelProxy: "3"},
					harness.Mount{Source: tmVolume + "-p3", Target: "/var/lib/tm"})
				seedDesktop(app, "cashpilot-tunnel-traffmonetizer-p3", map[string]string{runtime.LabelProxy: "3", runtime.LabelRole: runtime.RoleTunnel},
					harness.Mount{Source: anonymousVolume(1), Target: "/run/secrets", Anonymous: true})
			},
			kept:   []string{tmVolume, tmVolume + "-p3"},
			delete: []string{tmVolume + "-p3"},
		},
		// The catalog renamed the volume of a single-copy service: the volume the
		// container mounts goes with the data all the same.
		"single copy, volume renamed": {
			copies: 1,
			edit:   func(raw []byte) []byte { return bytes.ReplaceAll(raw, []byte(tmVolume+":"), []byte("tm-data:")) },
			kept:   []string{tmVolume},
			delete: nil,
		},
		// The catalog renamed the volume of a service that runs twice: copy 2's old
		// volume is no longer the one the catalog names as its own, so it stays.
		"two copies, volume renamed": {
			copies: 2,
			edit:   func(raw []byte) []byte { return bytes.ReplaceAll(raw, []byte(tmVolume+":"), []byte("tm-data:")) },
			kept:   []string{tmVolume, tmVolume + "-2"},
			delete: []string{tmVolume + "-2"},
		},
		// A service that left the catalog: nothing names copy 2's volume as its own,
		// so it stays even when the data is deleted.
		"left the catalog": {
			copies: 2,
			edit:   func([]byte) []byte { return nil },
			kept:   []string{tmVolume, tmVolume + "-2"},
			delete: []string{tmVolume + "-2"},
		},
		// What a deploy set aside beside the service and beside copy 2. The service's
		// goes with its anonymous volumes when the data is deleted, a copy's without
		// them, and neither takes a named volume the live container does not mount.
		"set aside": {
			copies: 2,
			setup: func(app *appUnderTest) {
				seedDesktop(app, "cashpilot-traffmonetizer-replaced", nil,
					harness.Mount{Source: "tm-old-data", Target: "/var/lib/tm"},
					harness.Mount{Source: anonymousVolume(2), Target: "/cache", Anonymous: true})
				seedDesktop(app, "cashpilot-traffmonetizer-2-replaced", map[string]string{runtime.LabelInstance: "2"},
					harness.Mount{Source: tmVolume + "-2", Target: "/var/lib/tm"},
					harness.Mount{Source: anonymousVolume(3), Target: "/cache", Anonymous: true})
			},
			kept:   []string{anonymousVolume(2), anonymousVolume(3), "tm-old-data", tmVolume, tmVolume + "-2"},
			delete: []string{anonymousVolume(3), "tm-old-data"},
		},
	}
	for name, tc := range cases {
		for _, deleteData := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/deleteData=%v", name, deleteData), func(t *testing.T) {
				app := newAppUnderTest(t)
				deployTraffmonetizer(t, app, tc.copies)
				if tc.setup != nil {
					tc.setup(app)
				}
				if tc.edit != nil {
					useCatalog(t, app, tc.edit)
				}
				plan, err := app.PlanServiceRemoval("traffmonetizer")
				if err != nil {
					t.Fatalf("PlanServiceRemoval: %v", err)
				}
				said := leftAfter(t, plan, deleteData)
				if err := app.RemoveService("traffmonetizer", deleteData, deleteData, ""); err != nil {
					t.Fatalf("RemoveService(%v): %v", deleteData, err)
				}
				if names := app.Docker.Names(); len(names) != 0 {
					t.Fatalf("containers left: %v", names)
				}
				got := app.Docker.Volumes()
				want := tc.kept
				if deleteData {
					want = tc.delete
				}
				if !slices.Equal(got, want) && !(len(got) == 0 && len(want) == 0) {
					t.Fatalf("control: the removal left %v, want %v", got, want)
				}
				for _, v := range got {
					if !slices.Contains(said, v) {
						t.Errorf("the plan said %v may be left, and the removal also left %s", said, v)
					}
				}
				for _, v := range said {
					if !slices.Contains(got, v) && !isUnnamed(v) {
						t.Errorf("the plan said the named volume %s would be left, and the removal deleted it", v)
					}
				}
			})
		}
	}
}

// isUnnamed reports a name of 64 hex digits, the name Docker gives a volume it
// makes without one.
func isUnnamed(name string) bool {
	if len(name) != 64 {
		return false
	}
	for _, r := range name {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}
