package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/activity"
	"github.com/GeiserX/CashPilot-Desktop/internal/ipquality"
	"github.com/GeiserX/CashPilot-Desktop/internal/ipscore"
)

// knownFence is the fake fence with the Docker provider's cached egress read.
type knownFence struct {
	fakeFence
	known string
	asked int
}

func (f *knownFence) KnownEgressIP() string { return f.known }
func (f *knownFence) EgressIP(context.Context) string {
	f.asked++
	return f.known
}

// failTransport fails the test on any request: nothing may be downloaded.
type failTransport struct{ t *testing.T }

func (f failTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Errorf("a request went out: %s", r.URL)
	return nil, fmt.Errorf("no network in tests")
}

// ipqTestApp is an app with the engine wired in, an invented network table and
// an invented Tor list, all on documentation addresses.
func ipqTestApp(t *testing.T) (*App, *knownFence) {
	t.Helper()
	app := newRemovalTestApp(t, &deployCountingProvider{})
	var tsv strings.Builder
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(&tsv, "2001:db8:%x::\t2001:db8:%x::ffff\t64999\tZZ\tFILLER\n", i, i)
	}
	tsv.WriteString("203.0.113.0\t203.0.113.255\t64500\tDE\tEXAMPLE-BROADBAND\n")
	tsv.WriteString("192.0.2.0\t192.0.2.255\t64501\tNL\tExample Cloud Hosting\n")
	app.activity.geo = &activity.IPGeo{Dir: app.cfg.DataDir()}
	if _, err := app.activity.geo.Build(strings.NewReader(tsv.String())); err != nil {
		t.Fatal(err)
	}
	app.startIPQuality(context.Background())
	t.Cleanup(app.stopIPQuality)
	app.ipq.engine.Transport = failTransport{t}
	tor := ipquality.Lists[4]
	if tor.ID != "tor" {
		t.Fatalf("list 4 is %s", tor.ID)
	}
	tor.MinRows = 1
	if _, err := app.ipq.engine.Build(tor, []string{"192.0.2.66\n"}); err != nil {
		t.Fatal(err)
	}
	fence := &knownFence{}
	app.fence = fence
	return app, fence
}

func TestThisLineIsTheFencesCachedEgressScoredLocally(t *testing.T) {
	app, fence := ipqTestApp(t)
	if app.thisLine() != nil {
		t.Fatal("a line before any egress lookup found one")
	}
	fence.known = "203.0.113.7"
	line := app.thisLine()
	if line == nil || line.IP != "203.0.113.7" || line.Verdict != ipscore.Fair || line.State != ipscore.LocalOnly {
		t.Fatalf("home line: %+v", line)
	}
	if line.ASN == nil || line.ASN.Number != 64500 || line.ASN.Country != "DE" {
		t.Fatalf("the network table was not read: %+v", line.ASN)
	}
	fence.known = "192.0.2.66"
	if line := app.thisLine(); line.Verdict != ipscore.Poor || line.Reasons[0] != "tor_exit" || line.IPType != ipscore.Hosting {
		t.Fatalf("Tor exit: %+v", line)
	}
	if fence.asked != 0 {
		t.Fatalf("the line asked the echo service %d times; it must only read the cache", fence.asked)
	}

	state, err := app.GetFleetState()
	if err != nil || state.ThisLine == nil || state.ThisLine.IP != "192.0.2.66" {
		t.Fatalf("fleet state: %+v %v", state.ThisLine, err)
	}

	// A fence without the cached read gives no line.
	app.fence = &fakeFence{egress: "203.0.113.7"}
	if app.thisLine() != nil {
		t.Fatal("a line from a fence that cannot read its cache")
	}
	app.fence = nil
	if app.thisLine() != nil {
		t.Fatal("a line without a fence")
	}
}

func TestIPChecksSettingOffAndBack(t *testing.T) {
	app, fence := ipqTestApp(t)
	fence.known = "203.0.113.7"
	settings, err := app.GetSettingsState()
	if err != nil || settings.IPChecks.Mode != "local" || len(settings.IPChecks.Lists) != len(ipquality.Lists) || !settings.IPChecks.Networks.Present {
		t.Fatalf("default: %+v %v", settings.IPChecks, err)
	}
	present := 0
	for _, l := range settings.IPChecks.Lists {
		if l.Present {
			present++
		}
	}
	if present != 1 {
		t.Fatalf("%d lists present, want the Tor list only", present)
	}

	if _, err := app.SaveSettings(map[string]string{"ipChecks": "online"}); err == nil {
		t.Fatal("a mode Desktop does not have was saved")
	}
	settings, err = app.SaveSettings(map[string]string{"ipChecks": "off"})
	if err != nil || settings.IPChecks.Mode != "off" || app.cfg.Config().IPChecks != "off" {
		t.Fatalf("off: %+v %v", settings.IPChecks, err)
	}
	if line := app.thisLine(); line == nil || line.State != ipscore.Off || line.Score != nil {
		t.Fatalf("off still scores: %+v", line)
	}
	// Off downloads nothing (failTransport fails the test on any request).
	app.ipqCheck(context.Background())

	// A save that does not name the setting keeps it.
	if _, err := app.SaveSettings(map[string]string{"timezone": "UTC"}); err != nil || app.cfg.Config().IPChecks != "off" {
		t.Fatalf("an unrelated save changed IP checks: %q %v", app.cfg.Config().IPChecks, err)
	}
	kicked := 0
	old := ipqKick
	ipqKick = func(*App) { kicked++ }
	t.Cleanup(func() { ipqKick = old })
	if _, err := app.SaveSettings(map[string]string{"ipChecks": "local"}); err != nil || app.ipqMode() != "local" {
		t.Fatalf("back to local: %q %v", app.ipqMode(), err)
	}
	if kicked != 1 {
		t.Fatalf("turning checks back on started %d checks, want 1", kicked)
	}
	if _, err := app.SaveSettings(map[string]string{"ipChecks": "local"}); err != nil || kicked != 1 {
		t.Fatalf("saving local again started a check: %d %v", kicked, err)
	}
}

// blockingTransport holds each request until its context ends, and fails the
// test on a request made after the refresh was stopped.
type blockingTransport struct {
	t       *testing.T
	started chan struct{}
	mu      sync.Mutex
	open    int
	stopped bool
}

func (b *blockingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	b.mu.Lock()
	if b.stopped {
		b.t.Errorf("a request after the stop: %s", r.URL)
	}
	b.open++
	b.mu.Unlock()
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-r.Context().Done()
	b.mu.Lock()
	b.open--
	b.mu.Unlock()
	return nil, r.Context().Err()
}

// A check asked for by turning IP checks back on runs inside the refresh loop,
// so the stop at shutdown waits for it: no download is left running after it.
func TestAKickedCheckEndsBeforeTheStopReturns(t *testing.T) {
	old := ipqFirstCheck
	ipqFirstCheck = time.Hour
	t.Cleanup(func() { ipqFirstCheck = old })
	app := newRemovalTestApp(t, &deployCountingProvider{})
	app.startIPQuality(context.Background())
	t.Cleanup(app.stopIPQuality)
	tr := &blockingTransport{t: t, started: make(chan struct{}, 1)}
	app.ipq.engine.Transport = tr

	ipqKick(app)
	ipqKick(app) // a second kick while one waits is dropped, not queued forever
	select {
	case <-tr.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the kick started no check")
	}
	app.stopIPQuality()
	tr.mu.Lock()
	open := tr.open
	tr.stopped = true
	tr.mu.Unlock()
	if open != 0 {
		t.Fatalf("%d downloads still running after the stop", open)
	}
	// A kick after the stop starts nothing and does not block.
	ipqKick(app)
}

// Turning IP checks off during a check stops its downloads: the list in
// flight ends and no other list, nor the network table, starts after the save.
func TestTurningChecksOffStopsTheRunningCheck(t *testing.T) {
	old := ipqFirstCheck
	ipqFirstCheck = time.Hour
	t.Cleanup(func() { ipqFirstCheck = old })
	app := newRemovalTestApp(t, &deployCountingProvider{})
	app.startIPQuality(context.Background())
	t.Cleanup(app.stopIPQuality)
	tr := &blockingTransport{t: t, started: make(chan struct{}, 1)}
	app.ipq.engine.Transport = tr

	ipqKick(app)
	select {
	case <-tr.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the kick started no check")
	}
	if _, err := app.SaveSettings(map[string]string{"ipChecks": "off"}); err != nil {
		t.Fatal(err)
	}
	// The check ends on its own, without the stop at shutdown.
	ended := make(chan struct{})
	go func() {
		ipqRun.Lock()
		ipqRun.Unlock()
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the check kept running after IP checks were turned off")
	}
	tr.mu.Lock()
	open := tr.open
	tr.stopped = true
	tr.mu.Unlock()
	if open != 0 {
		t.Fatalf("%d downloads still running after IP checks were turned off", open)
	}
	// Off checks download nothing.
	app.ipqCheck(context.Background())
}
