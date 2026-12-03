package main

// The LAN miners in Settings: what reaches Fleet, the heartbeat and the stored
// report of a worker. Every address and user is invented.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/config"
	"github.com/GeiserX/CashPilot-Desktop/internal/miners"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

func fakeMinerRead(rate float64) func(context.Context, []miners.Target) miners.Snapshot {
	return func(_ context.Context, targets []miners.Target) miners.Snapshot {
		at := "2026-11-25T12:00:00+00:00"
		devices := []miners.Device{}
		for _, t := range targets {
			r := rate
			devices = append(devices, miners.Device{Target: t.URL, Protocol: t.Protocol, OK: true, ReadAt: at, HashrateGHS: &r})
		}
		return miners.Snapshot{ReadAt: &at, Errors: []string{}, Devices: devices}
	}
}

func TestMinersSettingIsSavedCheckedAndRead(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	app.minerRead.read = fakeMinerRead(1000)

	// A malformed entry is refused, and named by position: it can hold a password.
	_, err := app.SaveSettings(map[string]string{"miners": "axeos://10.0.0.4, axeos://name:" + "fixture-secret" + "@10.0.0.5"})
	if err == nil || strings.Contains(err.Error(), "fixture-secret") || !strings.Contains(err.Error(), "2") {
		t.Fatalf("malformed entry: %v", err)
	}
	if _, err := app.SaveSettings(map[string]string{"miners": "axeos://8.8.8.8"}); err == nil || !strings.Contains(err.Error(), "8.8.8.8") {
		t.Fatalf("public address: %v", err)
	}
	if app.cfg.Config().Miners != "" {
		t.Fatalf("a refused list was saved: %q", app.cfg.Config().Miners)
	}

	if _, err := app.SaveSettings(map[string]string{"miners": " axeos://10.0.0.4 "}); err != nil {
		t.Fatal(err)
	}
	state, _ := app.GetSettingsState()
	var row string
	for _, e := range state.Environment {
		if e.Key == "CASHPILOT_MINERS" {
			row = e.Value
		}
	}
	if row != "axeos://10.0.0.4" {
		t.Fatalf("settings row = %q", row)
	}

	// Before the first read of a list, Fleet shows it waiting, with no device.
	app.readMinersPlaceholderOnly(t)
	app.readMiners(context.Background())
	snap := app.minerSnapshot()
	if snap == nil || len(snap.Devices) != 1 || snap.Devices[0].Target != "axeos://10.0.0.4" {
		t.Fatalf("snapshot = %+v", snap)
	}

	// The heartbeat sends it with its feature.
	p := app.upstreamPayload()
	body, _ := json.Marshal(p.SystemInfo)
	if !strings.Contains(string(body), `"features":["miner_read"]`) || !strings.Contains(string(body), `"target":"axeos://10.0.0.4"`) {
		t.Fatalf("heartbeat system_info = %s", body)
	}

	// Clearing the list stops the reading and the heartbeat says nothing of miners.
	if _, err := app.SaveSettings(map[string]string{"miners": ""}); err != nil {
		t.Fatal(err)
	}
	app.readMiners(context.Background())
	if app.minerSnapshot() != nil {
		t.Fatalf("cleared list still shows %+v", app.minerSnapshot())
	}
	body, _ = json.Marshal(app.upstreamPayload().SystemInfo)
	if strings.Contains(string(body), `"miners"`) || strings.Contains(string(body), "miner_read") {
		t.Fatalf("heartbeat still mentions miners: %s", body)
	}
}

// readMinersPlaceholderOnly checks the waiting snapshot a new list shows before
// its first read finishes: its errors, no device and no read time.
func (a *App) readMinersPlaceholderOnly(t *testing.T) {
	t.Helper()
	read := a.minerRead.read
	a.minerRead.read = func(context.Context, []miners.Target) miners.Snapshot {
		snap := a.minerSnapshot()
		if snap == nil || snap.ReadAt != nil || len(snap.Devices) != 0 {
			t.Errorf("during the first read Fleet shows %+v", snap)
		}
		return read(context.Background(), nil)
	}
	a.readMiners(context.Background())
	a.minerRead.read = read
}

func TestAReadingOfAnOlderListNeverReplacesANewerOne(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	if _, err := app.SaveSettings(map[string]string{"miners": "axeos://10.0.0.4"}); err != nil {
		t.Fatal(err)
	}
	app.minerRead.read = func(ctx context.Context, targets []miners.Target) miners.Snapshot {
		// The list changes while the old one is being read.
		if _, err := app.SaveSettings(map[string]string{"miners": "axeos://10.0.0.9"}); err != nil {
			t.Fatal(err)
		}
		return fakeMinerRead(1)(ctx, targets)
	}
	app.readMiners(context.Background())
	if snap := app.minerSnapshot(); snap != nil && len(snap.Devices) != 0 {
		t.Fatalf("the old list's reading was shown: %+v", snap.Devices)
	}
}

func TestAWorkerHeartbeatKeepsOnlyThePublicMinerFields(t *testing.T) {
	app := newFleetTestApp(t, "secret-token")
	payload := `{"name":"garage-pi","client_id":"garage-pi","containers":[],"system_info":{"os":"Linux","arch":"arm64",` +
		`"features":["miner_read"],"miners":{"read_at":"2026-11-25T12:00:00+00:00","errors":["axeos://8.8.8.8: address not allowed"],` +
		`"devices":[{"target":"axeos://10.0.0.4","protocol":"axeos","ok":true,"read_at":"2026-11-25T12:00:00Z",` +
		`"hashrate_ghs":950,"watts":17.5,"ssid":"fixture-wifi","macAddr":"fixture"},` +
		`{"target":"axeos://8.8.8.8","protocol":"axeos","ok":true,"read_at":"2026-11-25T12:00:00Z","watts":10}]}}}`
	req := httptest.NewRequest(http.MethodPost, "/api/workers/heartbeat", strings.NewReader(payload))
	req.Header.Set("Authorization", "Bearer secret-token")
	w := httptest.NewRecorder()
	app.handleWorkerHeartbeat(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("heartbeat refused: %d %s", w.Code, w.Body.String())
	}
	reports, err := app.store.FleetReports()
	if err != nil || len(reports) != 1 {
		t.Fatalf("reports %v err %v", reports, err)
	}
	for _, r := range reports {
		raw, _ := json.Marshal(r.Miners)
		if r.Miners == nil || len(r.Miners.Devices) != 1 || r.Miners.Devices[0].Target != "axeos://10.0.0.4" {
			t.Fatalf("miners = %s", raw)
		}
		if strings.Contains(string(raw), "fixture") {
			t.Fatalf("a private field was stored: %s", raw)
		}
	}

	// A heartbeat whose miners is not an object stores none, and is still accepted.
	bad := strings.Replace(payload, `"miners":{`, `"miners":"x","other":{`, 1)
	req = httptest.NewRequest(http.MethodPost, "/api/workers/heartbeat", strings.NewReader(bad))
	req.Header.Set("Authorization", "Bearer secret-token")
	w = httptest.NewRecorder()
	app.handleWorkerHeartbeat(w, req)
	reports, _ = app.store.FleetReports()
	for _, r := range reports {
		if w.Code != http.StatusOK || r.Miners != nil {
			t.Fatalf("code %d miners %+v", w.Code, r.Miners)
		}
	}
}

func TestFleetStateShowsEachDevicesMiners(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	app.minerRead.read = fakeMinerRead(1000)
	if _, err := app.SaveSettings(map[string]string{"miners": "axeos://10.0.0.4"}); err != nil {
		t.Fatal(err)
	}
	app.readMiners(context.Background())
	worker, err := app.store.UpsertFleetDevice(store.FleetDevice{Name: "attic-nuc", Kind: "worker", Status: "online"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.UpsertFleetDevice(store.FleetDevice{Name: "old-phone", Kind: "mobile", Status: "online"}); err != nil {
		t.Fatal(err)
	}
	at := "2026-11-25T12:00:00+00:00"
	if err := app.store.SetFleetReport("worker", "attic-nuc", store.FleetReport{Miners: &miners.Snapshot{ReadAt: &at, Errors: []string{}, Devices: []miners.Device{}}}); err != nil {
		t.Fatal(err)
	}
	fleet, err := app.GetFleetState()
	if err != nil {
		t.Fatal(err)
	}
	if len(fleet.Miners) != 2 || fleet.Miners["0"] == nil || len(fleet.Miners["0"].Devices) != 1 {
		t.Fatalf("miners = %+v", fleet.Miners)
	}
	if snap := fleet.Miners[strconvID(worker.ID)]; snap == nil || snap.ReadAt == nil {
		t.Fatalf("worker miners = %+v", snap)
	}
}

func strconvID(id int64) string {
	b, _ := json.Marshal(id)
	return string(b)
}

func TestAListSavedRightAfterAReadStartsIsNotGivenThatRead(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	if _, err := app.SaveSettings(map[string]string{"miners": "axeos://10.0.0.4"}); err != nil {
		t.Fatal(err)
	}
	app.minerRead.read = fakeMinerRead(1)
	// The new list is saved after the read set the old one, before it reads.
	minerListSet = func() {
		minerListSet = nil
		if _, err := app.SaveSettings(map[string]string{"miners": "axeos://10.0.0.9"}); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { minerListSet = nil })
	app.readMiners(context.Background())
	if snap := app.minerSnapshot(); snap == nil || len(snap.Devices) != 0 {
		t.Fatalf("the old list's reading was shown as the new list's: %+v", snap)
	}
}

func TestAReadNeverPutsBackAListThatWasClearedWhileItStarted(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	if _, err := app.SaveSettings(map[string]string{"miners": "axeos://10.0.0.4"}); err != nil {
		t.Fatal(err)
	}
	app.minerRead.read = fakeMinerRead(1)
	// The list is cleared after the read copied it from the config. The save may
	// have to wait for the read to install its copy; it must still win.
	saved := make(chan error, 1)
	minerConfigRead = func() {
		minerConfigRead = nil
		go func() {
			_, err := app.SaveSettings(map[string]string{"miners": ""})
			saved <- err
		}()
		select {
		case err := <-saved:
			saved <- err
		case <-time.After(300 * time.Millisecond):
		}
	}
	t.Cleanup(func() { minerConfigRead = nil })
	app.readMiners(context.Background())
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	if snap := app.minerSnapshot(); snap != nil {
		t.Fatalf("a cleared list shows a reading: %+v", snap)
	}
	if got := app.cfg.Config().Miners; got != "" {
		t.Fatalf("saved list %q", got)
	}
}

func TestASaveAlwaysShowsTheListTheConfigHolds(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	if _, err := app.SaveSettings(map[string]string{"miners": "axeos://10.0.0.4"}); err != nil {
		t.Fatal(err)
	}
	// Two saves overlapped: the config ended on the first list, the reader on the
	// second one's.
	app.minerRead.mu.Lock()
	app.minerRead.rev++
	app.minerRead.list = "axeos://10.0.0.9"
	app.minerRead.snap = startList("axeos://10.0.0.9", time.Now())
	app.minerRead.mu.Unlock()
	if _, err := app.SaveSettings(map[string]string{"miners": "axeos://10.0.0.4"}); err != nil {
		t.Fatal(err)
	}
	app.minerRead.mu.Lock()
	list := app.minerRead.list
	app.minerRead.mu.Unlock()
	if list != "axeos://10.0.0.4" {
		t.Fatalf("Fleet shows list %q, the config holds axeos://10.0.0.4", list)
	}
}

func TestFleetStateSaysMinersAreUnknownWhenTheReportsCannotBeRead(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	app.minerRead.read = fakeMinerRead(1000)
	if _, err := app.SaveSettings(map[string]string{"miners": "axeos://10.0.0.4"}); err != nil {
		t.Fatal(err)
	}
	app.readMiners(context.Background())
	if err := app.store.Close(); err != nil {
		t.Fatal(err)
	}
	state, err := app.GetFleetState()
	if err != nil {
		t.Fatalf("GetFleetState failed outright: %v", err)
	}
	if state.Miners != nil {
		t.Fatalf("unreadable reports gave miners %v; the window would draw them gone", state.Miners)
	}
}

func TestAReadOfAListThatCameBackNeverShows(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	if _, err := app.SaveSettings(map[string]string{"miners": "axeos://10.0.0.4"}); err != nil {
		t.Fatal(err)
	}
	app.minerRead.read = func(ctx context.Context, targets []miners.Target) miners.Snapshot {
		// A, then B, then A again while A's first read runs.
		for _, list := range []string{"axeos://10.0.0.9", "axeos://10.0.0.4"} {
			if _, err := app.SaveSettings(map[string]string{"miners": list}); err != nil {
				t.Fatal(err)
			}
		}
		return fakeMinerRead(1)(ctx, targets)
	}
	app.readMiners(context.Background())
	if snap := app.minerSnapshot(); snap == nil || len(snap.Devices) != 0 {
		t.Fatalf("a read that started before two changes was shown: %+v", snap)
	}
}

func TestASaveWithoutTheListKeepsTheOneAnotherProcessSaved(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	other, err := config.NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Update(func(cur *config.AppConfig) { cur.Miners = "axeos://10.0.0.4" }); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SaveSettings(map[string]string{"timezone": "Europe/Madrid"}); err != nil {
		t.Fatal(err)
	}
	if got := app.cfg.Config().Miners; got != "axeos://10.0.0.4" {
		t.Fatalf("the other process's list became %q", got)
	}
}

func TestAListOfOnlyRefusedEntriesIsReadAndTheFirstHeartbeatSaysSo(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	if err := app.cfg.Update(func(cur *config.AppConfig) { cur.Miners = "axeos://8.8.8.8" }); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.minerRead.read = fakeMinerRead(1)
	app.startMinerReader(ctx)
	// Before the loop's first turn, the heartbeat already names the list.
	snap := app.minerSnapshot()
	if snap == nil || snap.ReadAt == nil || len(snap.Errors) != 1 {
		t.Fatalf("snapshot = %+v", snap)
	}
	body, _ := json.Marshal(app.upstreamPayload().SystemInfo)
	if !strings.Contains(string(body), "miner_read") {
		t.Fatalf("heartbeat = %s", body)
	}
}
