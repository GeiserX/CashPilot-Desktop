package main

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// A removal deletes only what the owner agreed to, and the plan the dialog reads
// says only true things about what stays. These drive the bindings the interface
// calls against the fake daemon, which deletes a volume as Docker does: by name, or
// with its container when Docker made it for an image's VOLUME path.

// seedProxiedCopy seeds Traffmonetizer's copy through proxy id: the earner keeps its
// data in data, an anonymous volume its image declares, and the tunnel keeps its
// secrets in another anonymous volume.
func seedProxiedCopy(app *appUnderTest, id int64, data, secrets string) {
	proxy := map[string]string{runtime.LabelProxy: itoa(id)}
	seedDesktop(app, "cashpilot-traffmonetizer-p"+itoa(id), proxy,
		harness.Mount{Source: data, Target: "/var/lib/tm", Anonymous: true})
	seedDesktop(app, "cashpilot-tunnel-traffmonetizer-p"+itoa(id), map[string]string{runtime.LabelProxy: itoa(id), runtime.LabelRole: runtime.RoleTunnel},
		harness.Mount{Source: secrets, Target: "/run/secrets", Anonymous: true})
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// proxiedRecord records a copy of Traffmonetizer through a new proxy, and routes the
// service through it when routed is set.
func proxiedRecord(t *testing.T, app *appUnderTest, routed bool) int64 {
	t.Helper()
	id, err := app.store.InsertProxy([]byte(`{"name":"Gate","kind":"socks5","host":"203.0.113.50","port":"1080"}`))
	if err != nil {
		t.Fatal(err)
	}
	if routed {
		if _, _, err := app.store.SetRoute("traffmonetizer", id); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.store.SaveProxiedCopy(slughold.MintForTest("traffmonetizer"), id, "traffmonetizer", nil); err != nil {
		t.Fatal(err)
	}
	return id
}

// planJSON is the plan as the interface reads it.
type planJSON struct {
	Volumes         []runtime.DataMount `json:"volumes"`
	Binds           []runtime.DataMount `json:"binds"`
	LeftWhenKept    []string            `json:"leftWhenKept"`
	LeftWhenDeleted []string            `json:"leftWhenDeleted"`
	Fingerprint     string              `json:"fingerprint"`
}

func readPlan(t *testing.T, plan runtime.RemovalPlan) planJSON {
	t.Helper()
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	var read planJSON
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatal(err)
	}
	return read
}

// Point 1. A proxied copy's own data stays whatever is answered (docs/proxies.md), and
// the dialogs say so. That holds for an anonymous volume the earner's image declares
// too: only the tunnel's secrets go with it. The ordinary removal, with either answer,
// names the earner's volume among those left.
func TestRemovingAServiceKeepsItsProxiedEarnersAnonymousData(t *testing.T) {
	for _, deleteData := range []bool{false, true} {
		t.Run(map[bool]string{false: "kept", true: "deleted"}[deleteData], func(t *testing.T) {
			app := newAppUnderTest(t)
			deployTraffmonetizer(t, app, 1)
			data, secrets := anonymousVolume(10), anonymousVolume(11)
			seedProxiedCopy(app, 3, data, secrets)
			plan, err := app.PlanServiceRemoval("traffmonetizer")
			if err != nil {
				t.Fatalf("PlanServiceRemoval: %v", err)
			}
			if left := leftAfter(t, plan, deleteData); !slices.Contains(left, data) {
				t.Errorf("the plan leaves %v, and does not name the earner's data %s", left, data)
			}
			if err := app.RemoveService("traffmonetizer", deleteData, deleteData, plan.Fingerprint); err != nil {
				t.Fatalf("RemoveService: %v", err)
			}
			if !hasVolume(app, data) {
				t.Errorf("the proxied earner's anonymous data volume was deleted; volumes %v", app.Docker.Volumes())
			}
			if hasVolume(app, secrets) {
				t.Errorf("control: the tunnel's secrets stayed; volumes %v", app.Docker.Volumes())
			}
		})
	}
}

// Point 1, for a routed service: removing it removes its only copy, the one through
// the proxy, and that copy's data stays, as the routed question says.
func TestRemovingARoutedServiceKeepsItsEarnersAnonymousData(t *testing.T) {
	app := newAppUnderTest(t)
	id := proxiedRecord(t, app, true)
	data, secrets := anonymousVolume(12), anonymousVolume(13)
	seedProxiedCopy(app, id, data, secrets)
	plan, err := app.PlanServiceRemoval("traffmonetizer")
	if err != nil || !plan.Routed {
		t.Fatalf("control: the plan is %+v, %v; want a routed one", plan, err)
	}
	if err := app.RemoveService("traffmonetizer", false, false, plan.Fingerprint); err != nil {
		t.Fatalf("RemoveService: %v", err)
	}
	if names := app.Docker.Names(); len(names) != 0 {
		t.Fatalf("control: containers left %v", names)
	}
	if !hasVolume(app, data) {
		t.Errorf("removing a routed service deleted its earner's data; volumes %v", app.Docker.Volumes())
	}
	if hasVolume(app, secrets) {
		t.Errorf("control: the tunnel's secrets stayed; volumes %v", app.Docker.Volumes())
	}
}

// Point 1, in Fleet: "Remove this proxied copy? Its saved data stays on this
// computer." The earner's anonymous data volume stays.
func TestRemovingAProxiedCopyInFleetKeepsItsAnonymousData(t *testing.T) {
	app := newAppUnderTest(t)
	deployTraffmonetizer(t, app, 1)
	id := proxiedRecord(t, app, false)
	data, secrets := anonymousVolume(14), anonymousVolume(15)
	seedProxiedCopy(app, id, data, secrets)
	if err := app.RemoveProxiedCopy("traffmonetizer", id); err != nil {
		t.Fatalf("RemoveProxiedCopy: %v", err)
	}
	if _, ok := app.Docker.Container("cashpilot-traffmonetizer-p" + itoa(id)); ok {
		t.Fatal("control: the proxied copy is still there")
	}
	if !hasVolume(app, data) {
		t.Errorf("removing a proxied copy in Fleet deleted its data; volumes %v", app.Docker.Volumes())
	}
	if hasVolume(app, secrets) {
		t.Errorf("control: the tunnel's secrets stayed; volumes %v", app.Docker.Volumes())
	}
}

// Point 2. A service that left the catalog, whose only data is an anonymous volume
// on what a deploy set aside. Nothing can say what it holds, so it counts as
// critical: the dialog says so, and a delete without the separate yes is refused
// and deletes nothing. With the yes it goes.
func TestADeleteRefusesACriticalVolumeOnlyTheSetAsideContainerMounts(t *testing.T) {
	app := newAppUnderTest(t)
	identity := anonymousVolume(20)
	seedDesktop(app, "cashpilot-traffmonetizer", nil)
	seedDesktop(app, "cashpilot-traffmonetizer-replaced", nil, harness.Mount{Source: identity, Target: "/var/lib/tm", Anonymous: true})
	useCatalog(t, app, func([]byte) []byte { return nil })

	plan, err := app.PlanServiceRemoval("traffmonetizer")
	if err != nil {
		t.Fatalf("PlanServiceRemoval: %v", err)
	}
	read := readPlan(t, plan)
	critical := slices.ContainsFunc(read.Volumes, func(v runtime.DataMount) bool { return v.Source == identity && v.Critical })
	if !critical {
		t.Errorf("the plan's volumes are %+v; the dialog cannot say %s is critical", read.Volumes, identity)
	}
	err = app.RemoveService("traffmonetizer", true, false, plan.Fingerprint)
	if err == nil || !strings.Contains(err.Error(), identity) {
		t.Errorf("a delete without the yes for critical data = %v, want a refusal naming %s", err, identity)
	}
	if !hasVolume(app, identity) {
		t.Fatalf("a delete without the yes for critical data destroyed %s", identity)
	}
	if err := app.RemoveService("traffmonetizer", true, true, plan.Fingerprint); err != nil {
		t.Fatalf("control: RemoveService with the yes: %v", err)
	}
	if hasVolume(app, identity) {
		t.Errorf("control: with the yes, %s stayed", identity)
	}
}

// Point 3. The owner confirmed a removal while the service ran once; a second copy
// was deployed before the removal ran. The confirmation said nothing about copy 2's
// volume, so the removal refuses and deletes nothing. A confirmation of the plan as
// it is now goes through.
func TestARemovalConfirmedBeforeACopyWasAddedIsRefused(t *testing.T) {
	app := newAppUnderTest(t)
	deployTraffmonetizer(t, app, 1)
	stale, err := app.PlanServiceRemoval("traffmonetizer")
	if err != nil {
		t.Fatalf("PlanServiceRemoval: %v", err)
	}
	deployTraffmonetizer(t, app, 2)
	err = app.RemoveService("traffmonetizer", true, false, stale.Fingerprint)
	if err == nil || !strings.Contains(err.Error(), "changed since you confirmed") {
		t.Errorf("a removal confirmed before copy 2 = %v, want a refusal that says the service changed", err)
	}
	for _, v := range []string{tmVolume, tmVolume + "-2"} {
		if !hasVolume(app, v) {
			t.Errorf("a stale confirmation deleted %s; volumes %v", v, app.Docker.Volumes())
		}
	}
	fresh, err := app.PlanServiceRemoval("traffmonetizer")
	if err != nil {
		t.Fatalf("PlanServiceRemoval: %v", err)
	}
	if err := app.RemoveService("traffmonetizer", true, false, fresh.Fingerprint); err != nil {
		t.Fatalf("control: RemoveService on a fresh confirmation: %v", err)
	}
	if got := app.Docker.Volumes(); len(got) != 0 {
		t.Errorf("control: volumes left %v", got)
	}
}

// Point 4. A named volume whose name is 64 hex digits, as an anonymous volume's is.
// Docker keeps a named volume when its container goes, so the plan must never say
// that deleting the data deletes it: it names it as one that may still be here, and
// after the removal the real check finds it.
func TestThePlanNeverClaimsANamedVolumeThatLooksAnonymousIsDeleted(t *testing.T) {
	app := newAppUnderTest(t)
	deployTraffmonetizer(t, app, 1)
	hex := strings.Repeat("ab", 32)
	seedDesktop(app, "cashpilot-traffmonetizer-replaced", nil, harness.Mount{Source: hex, Target: "/cache"})
	plan, err := app.PlanServiceRemoval("traffmonetizer")
	if err != nil {
		t.Fatalf("PlanServiceRemoval: %v", err)
	}
	if left := leftAfter(t, plan, true); !slices.Contains(left, hex) {
		t.Errorf("deleting the data leaves %v; the plan claims the named volume %s is deleted", left, hex)
	}
	if !slices.ContainsFunc(readPlan(t, plan).Volumes, func(m runtime.DataMount) bool { return m.Source == hex && m.Uncertain }) {
		t.Errorf("the plan's volumes are %+v, want %s marked uncertain", plan.Volumes, hex)
	}
	if err := app.RemoveService("traffmonetizer", true, true, plan.Fingerprint); err != nil {
		t.Fatalf("RemoveService: %v", err)
	}
	if !hasVolume(app, hex) {
		t.Fatalf("control: the fake daemon deleted a named volume; volumes %v", app.Docker.Volumes())
	}
	present, err := app.VolumesOnComputer("traffmonetizer", append(slices.Clone(plan.LeftWhenKept), plan.LeftWhenDeleted...))
	if err != nil || !slices.Equal(present, []string{hex}) {
		t.Errorf("the check after the removal found %v, %v; want only %s", present, err, hex)
	}
}

// Point 5. A host folder only what a deploy set aside uses, and one a proxied copy
// uses as well, are each named once: the remove question lists every folder the
// removal leaves alone.
func TestThePlanNamesEachHostFolderOfEveryContainerOnce(t *testing.T) {
	app := newAppUnderTest(t)
	deployTraffmonetizer(t, app, 1)
	folder := "/srv/tm-old"
	seedDesktop(app, "cashpilot-traffmonetizer-replaced", nil, harness.Mount{Source: folder, Target: "/var/lib/tm-old", Bind: true})
	seedDesktop(app, "cashpilot-traffmonetizer-p3", map[string]string{runtime.LabelProxy: "3"},
		harness.Mount{Source: folder, Target: "/var/lib/tm-old", Bind: true})
	plan, err := app.PlanServiceRemoval("traffmonetizer")
	if err != nil {
		t.Fatalf("PlanServiceRemoval: %v", err)
	}
	var named []string
	for _, b := range readPlan(t, plan).Binds {
		named = append(named, b.Source)
	}
	if !slices.Equal(named, []string{folder}) {
		t.Errorf("the plan names the host folders %v, want %s once", named, folder)
	}
}

// Docker's anonymous label says how a volume was made, not that a removal deletes
// it: Docker leaves one another container still uses, and ignores that "in use".
// The plan never says such a volume is deleted, and the check after the removal,
// which the message is built from, finds it.
func TestAnAnonymousVolumeAnotherContainerUsesIsNeverCalledDeleted(t *testing.T) {
	app := newAppUnderTest(t)
	deployTraffmonetizer(t, app, 1)
	shared := anonymousVolume(30)
	seedDesktop(app, "cashpilot-traffmonetizer-replaced", nil, harness.Mount{Source: shared, Target: "/cache", Anonymous: true})
	app.Docker.Seed(harness.Container{Name: "someone-elses", Image: "busybox:1.36", State: "running",
		Mounts: []harness.Mount{{Source: shared, Target: "/data", Anonymous: true}}})
	plan, err := app.PlanServiceRemoval("traffmonetizer")
	if err != nil {
		t.Fatalf("PlanServiceRemoval: %v", err)
	}
	if left := leftAfter(t, plan, true); !slices.Contains(left, shared) {
		t.Errorf("deleting the data leaves %v; the plan calls %s deleted", left, shared)
	}
	if err := app.RemoveService("traffmonetizer", true, true, plan.Fingerprint); err != nil {
		t.Fatalf("RemoveService: %v", err)
	}
	if !hasVolume(app, shared) {
		t.Fatalf("control: Docker deleted a volume another container uses; volumes %v", app.Docker.Volumes())
	}
	present, err := app.VolumesOnComputer("traffmonetizer", append(slices.Clone(plan.LeftWhenKept), plan.LeftWhenDeleted...))
	if err != nil || !slices.Contains(present, shared) {
		t.Errorf("the check after the removal found %v, %v; want %s among them", present, err, shared)
	}
}

// The commands the removal texts give name the runtime this computer uses, read the
// way the app tells Podman from Docker everywhere else (isPodman).
func TestTheRemovalCommandsNameTheRuntimeInUse(t *testing.T) {
	app := newAppUnderTest(t)
	if cli := app.ContainerCLI("traffmonetizer"); cli != "docker" {
		t.Errorf("on Docker the command is %q, want docker", cli)
	}
	app.Docker.SetPodman(true)
	if cli := app.ContainerCLI("traffmonetizer"); cli != "podman" {
		t.Errorf("on Podman the command is %q, want podman", cli)
	}
}

// A daemon that does not answer /version cannot say whether it is Podman, so the
// app says it cannot tell ("") instead of guessing docker, and asks again later.
func TestTheRemovalCommandsAreUnknownWhenTheDaemonDoesNotSay(t *testing.T) {
	app := newAppUnderTest(t)
	app.Docker.SetPodman(true)
	app.Docker.FailVersion(true)
	if cli := app.ContainerCLI("traffmonetizer"); cli != "" {
		t.Errorf("with no /version answer the command is %q, want \"\" (cannot tell)", cli)
	}
	app.Docker.FailVersion(false)
	if cli := app.ContainerCLI("traffmonetizer"); cli != "podman" {
		t.Errorf("control: once Podman answers again the command is %q, want podman", cli)
	}
}

// Docker answers 404 to an inspect of a volume whose driver plugin is missing, and
// the volume and its data are still there. The check after a removal must not
// count it as gone: it fails, and the banner says the app could not check.
func TestAVolumeWhoseDriverIsMissingIsNeverCountedAsGone(t *testing.T) {
	app := newAppUnderTest(t)
	deployTraffmonetizer(t, app, 1)
	if err := app.RemoveService("traffmonetizer", false, false, ""); err != nil {
		t.Fatalf("RemoveService: %v", err)
	}
	if present, err := app.VolumesOnComputer("traffmonetizer", []string{tmVolume, "never-made"}); err != nil || !slices.Equal(present, []string{tmVolume}) {
		t.Fatalf("control: the check found %v, %v; want only %s", present, err, tmVolume)
	}
	app.Docker.SetVolumeDriverMissing(tmVolume)
	if present, err := app.VolumesOnComputer("traffmonetizer", []string{tmVolume}); err == nil {
		t.Errorf("a volume whose driver is missing read as %v with no error; the banner would say its data was deleted", present)
	}
}

// RemoveServiceReport performs removal, post-removal volume verification, CLI detection,
// and engine identification on one bound engine connection under one service lock.
func TestRemoveServiceReportBindsVolumeCheckAndEngineIdentity(t *testing.T) {
	t.Run("keep data reports present volume and engine", func(t *testing.T) {
		app := newAppUnderTest(t)
		deployTraffmonetizer(t, app, 1)
		plan, err := app.PlanServiceRemoval("traffmonetizer")
		if err != nil {
			t.Fatalf("PlanServiceRemoval: %v", err)
		}
		res, err := app.RemoveServiceReport("traffmonetizer", false, false, plan.Fingerprint, plan.LeftWhenKept, true)
		if err != nil {
			t.Fatalf("RemoveServiceReport: %v", err)
		}
		if !res.Checked || !slices.Equal(res.VolumesPresent, []string{tmVolume}) {
			t.Fatalf("VolumesPresent = %v (checked=%v), want [%s]", res.VolumesPresent, res.Checked, tmVolume)
		}
		if res.CLI != "docker" || res.Engine == "" {
			t.Fatalf("CLI=%q Engine=%q, want docker and non-empty engine", res.CLI, res.Engine)
		}
	})

	t.Run("delete data reports verified absence", func(t *testing.T) {
		app := newAppUnderTest(t)
		deployTraffmonetizer(t, app, 1)
		plan, err := app.PlanServiceRemoval("traffmonetizer")
		if err != nil {
			t.Fatalf("PlanServiceRemoval: %v", err)
		}
		res, err := app.RemoveServiceReport("traffmonetizer", true, false, plan.Fingerprint, plan.LeftWhenKept, true)
		if err != nil {
			t.Fatalf("RemoveServiceReport: %v", err)
		}
		if !res.Checked || len(res.VolumesPresent) != 0 || res.Engine == "" {
			t.Fatalf("delete report = %+v, want Checked=true, empty VolumesPresent, non-empty Engine", res)
		}
	})

	t.Run("routed removal reports engine and CLI", func(t *testing.T) {
		app := newAppUnderTest(t)
		id := proxiedRecord(t, app, true)
		seedProxiedCopy(app, id, anonymousVolume(20), anonymousVolume(21))
		plan, err := app.PlanServiceRemoval("traffmonetizer")
		if err != nil {
			t.Fatalf("PlanServiceRemoval: %v", err)
		}
		res, err := app.RemoveServiceReport("traffmonetizer", false, false, plan.Fingerprint, nil, true)
		if err != nil {
			t.Fatalf("RemoveServiceReport (routed): %v", err)
		}
		if res.CLI != "docker" || res.Engine == "" {
			t.Fatalf("routed report = %+v, want docker and non-empty Engine", res)
		}
	})

	t.Run("stale fingerprint refuses removal", func(t *testing.T) {
		app := newAppUnderTest(t)
		deployTraffmonetizer(t, app, 1)
		if _, err := app.RemoveServiceReport("traffmonetizer", false, false, "stale-fp", []string{tmVolume}, true); err == nil {
			t.Fatal("RemoveServiceReport with stale fingerprint succeeded, want error")
		}
	})
}
