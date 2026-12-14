package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// countDeployments swaps the window's deployment:changed announcement for a counter.
func countDeployments(t *testing.T) *int {
	t.Helper()
	n := 0
	old := announceDeployments
	announceDeployments = func(*App) { n++ }
	t.Cleanup(func() { announceDeployments = old })
	return &n
}

// Removing the last copy of a service from a worker tells the window, so the
// service's provider links follow at once.
func TestARemoteRemovalAnnouncesDeployments(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	device, err := app.store.UpsertFleetDevice(store.FleetDevice{Name: "garage", Kind: "worker", Status: "online", Services: []string{"honeygain"}})
	if err != nil {
		t.Fatal(err)
	}
	n := countDeployments(t)
	app.afterRemoteRemove(device.ID, "honeygain")
	if *n != 1 {
		t.Fatalf("after a remote removal: want 1 deployment:changed, got %d", *n)
	}
}

// Removing a worker takes its copies with it: the window is told.
func TestRemovingAFleetDeviceAnnouncesDeployments(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	device, err := app.store.UpsertFleetDevice(store.FleetDevice{Name: "garage", Kind: "worker", Status: "online", Services: []string{"honeygain"}})
	if err != nil {
		t.Fatal(err)
	}
	n := countDeployments(t)
	if _, err := app.RemoveFleetDevice(device.ID); err != nil {
		t.Fatal(err)
	}
	if *n != 1 {
		t.Fatalf("after removing the worker: want 1 deployment:changed, got %d", *n)
	}
	// A failed removal changed nothing and says nothing.
	if _, err := app.RemoveFleetDevice(0); err == nil {
		t.Fatal("removing this computer must fail")
	}
	if *n != 1 {
		t.Fatalf("after a refused removal: want still 1, got %d", *n)
	}
}

// A heartbeat tells the window only when the device is new, comes back online or
// reports other services; a repeat says nothing, so the window does not read the
// state again on every heartbeat.
func TestAHeartbeatAnnouncesOnlyAChange(t *testing.T) {
	app := newFleetTestApp(t, "secret-token")
	n := countDeployments(t)
	beat := func(services string) {
		t.Helper()
		payload := `{"name":"worker-7","url":"http://192.168.1.5:8081","system_info":{"os":"linux","arch":"amd64"},"containers":[` + services + `]}`
		req := httptest.NewRequest(http.MethodPost, "/api/workers/heartbeat", strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer secret-token")
		w := httptest.NewRecorder()
		app.handleWorkerHeartbeat(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("heartbeat: want 200, got %d (%s)", w.Code, w.Body.String())
		}
	}
	storj := `{"slug":"storj","status":"running"}`
	both := storj + `,{"slug":"honeygain","status":"running"}`
	bothReordered := `{"slug":"honeygain","status":"running"},` + storj

	steps := []struct {
		name     string
		services string
		want     int
	}{
		{"a new device", storj, 1},
		{"the same services again", storj, 1},
		{"a service added", both, 2},
		{"the same services in another order", bothReordered, 2},
		{"a service removed", storj, 3},
		{"the same again", storj, 3},
	}
	for _, step := range steps {
		beat(step.services)
		if *n != step.want {
			t.Fatalf("%s: want %d deployment:changed in total, got %d", step.name, step.want, *n)
		}
	}

	// Offline (the sweep), then a heartbeat: back online is a change.
	devices := app.store.ListFleetDevices()
	if len(devices) != 1 {
		t.Fatalf("want one device, got %d", len(devices))
	}
	offline := devices[0]
	offline.Status = "offline"
	if _, err := app.store.UpsertFleetDevice(offline); err != nil {
		t.Fatal(err)
	}
	beat(storj)
	if *n != 4 {
		t.Fatalf("back online: want 4 deployment:changed in total, got %d", *n)
	}
}

// The collection cycle's sweep tells the window when it flips a device offline or
// reaps one, and says nothing when it changed nothing.
func TestTheFleetSweepAnnouncesOnlyAChange(t *testing.T) {
	app := newFleetTestApp(t, "unused")
	n := countDeployments(t)
	app.sweepFleet()
	if *n != 0 {
		t.Fatalf("an empty fleet: want no deployment:changed, got %d", *n)
	}
	silent := time.Now().UTC().Add(-(fleetOfflineAfter + time.Minute)).Format(time.RFC3339)
	if _, err := app.store.UpsertFleetDevice(store.FleetDevice{Name: "garage", Kind: "worker", Status: "online", Services: []string{"honeygain"}, LastSeen: silent}); err != nil {
		t.Fatal(err)
	}
	app.sweepFleet()
	if *n != 1 {
		t.Fatalf("a silent worker flipped offline: want 1 deployment:changed, got %d", *n)
	}
	app.sweepFleet()
	if *n != 1 {
		t.Fatalf("nothing left to flip: want still 1, got %d", *n)
	}
	dead := time.Now().UTC().Add(-(fleetReapAfter + time.Minute)).Format(time.RFC3339)
	if _, err := app.store.UpsertFleetDevice(store.FleetDevice{Name: "garage", Kind: "worker", Status: "offline", Services: []string{"honeygain"}, LastSeen: dead}); err != nil {
		t.Fatal(err)
	}
	app.sweepFleet()
	if *n != 2 {
		t.Fatalf("a dead worker reaped: want 2 deployment:changed, got %d", *n)
	}
	if devices := app.store.ListFleetDevices(); len(devices) != 0 {
		t.Fatalf("the dead worker is reaped: got %d devices", len(devices))
	}
}

// A worker stored online but silent past its threshold already counts as offline in
// the window (eligibility), before the sweep flips its row. Its next heartbeat,
// with the same services, brings them back into use, so it is announced once.
func TestAStaleOnlineWorkerHeartbeatAnnouncesOnce(t *testing.T) {
	app := newFleetTestApp(t, "secret-token")
	silent := time.Now().UTC().Add(-(fleetOfflineAfter + time.Minute)).Format(time.RFC3339)
	if _, err := app.store.UpsertFleetDevice(store.FleetDevice{Name: "worker-7", Kind: "worker", Status: "online", Services: []string{"storj"}, LastSeen: silent}); err != nil {
		t.Fatal(err)
	}
	n := countDeployments(t)
	beat := func() {
		t.Helper()
		payload := `{"name":"worker-7","url":"http://192.168.1.5:8081","system_info":{"os":"linux","arch":"amd64"},"containers":[{"slug":"storj","status":"running"}]}`
		req := httptest.NewRequest(http.MethodPost, "/api/workers/heartbeat", strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer secret-token")
		w := httptest.NewRecorder()
		app.handleWorkerHeartbeat(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("heartbeat: want 200, got %d (%s)", w.Code, w.Body.String())
		}
	}
	beat()
	if *n != 1 {
		t.Fatalf("a stale-online worker's heartbeat: want 1 deployment:changed, got %d", *n)
	}
	beat()
	if *n != 1 {
		t.Fatalf("a fresh repeat: want still 1, got %d", *n)
	}
}

// Adding by hand a worker that is already there and online rewrites it offline:
// its services stop counting as in use, so the window is told. Adding a new device,
// or re-adding one that is offline, changes nothing in use and says nothing.
func TestAddingByHandOverAnOnlineWorkerAnnounces(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := app.store.UpsertFleetDevice(store.FleetDevice{Name: "garage", Kind: "worker", Status: "online", Services: []string{"honeygain"}, LastSeen: now}); err != nil {
		t.Fatal(err)
	}
	n := countDeployments(t)
	add := func(name string) {
		t.Helper()
		if _, err := app.AddFleetDevice(map[string]string{"name": name, "kind": "worker", "services": "honeygain"}); err != nil {
			t.Fatal(err)
		}
	}
	add("attic")
	if *n != 0 {
		t.Fatalf("a new device added offline: want no deployment:changed, got %d", *n)
	}
	add("garage")
	if *n != 1 {
		t.Fatalf("re-adding an online worker by hand: want 1 deployment:changed, got %d", *n)
	}
	add("garage")
	if *n != 1 {
		t.Fatalf("re-adding it again, already offline: want still 1, got %d", *n)
	}
	// A worker stored online but silent past its threshold already counts as offline
	// in the window, so rewriting it offline by hand changes nothing in use.
	silent := time.Now().UTC().Add(-(fleetOfflineAfter + time.Minute)).Format(time.RFC3339)
	if _, err := app.store.UpsertFleetDevice(store.FleetDevice{Name: "loft", Kind: "worker", Status: "online", Services: []string{"honeygain"}, LastSeen: silent}); err != nil {
		t.Fatal(err)
	}
	add("loft")
	if *n != 1 {
		t.Fatalf("re-adding a stale-online worker by hand: want still 1, got %d", *n)
	}
}
