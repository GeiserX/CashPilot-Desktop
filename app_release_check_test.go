package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/config"
)

// githubStub stands in for GitHub's latest-release endpoint and records every
// request it gets.
type githubStub struct {
	mu          sync.Mutex
	requests    []*http.Request
	status      int
	tag         string
	assets      string
	beforeReply func()
}

func (g *githubStub) hits() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.requests)
}

// releaseCheckUnderTest points the check at a stub answering tag, with the
// clock at now and this build at version 2.3.0.
func releaseCheckUnderTest(t *testing.T, tag string) (*appUnderTest, *githubStub, *time.Time) {
	t.Helper()
	app := newAppUnderTest(t)
	stub := &githubStub{
		status: http.StatusOK,
		tag:    tag,
		assets: `[{"name":"CashPilot-Desktop-darwin-arm64.zip"}]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stub.mu.Lock()
		stub.requests = append(stub.requests, r.Clone(context.Background()))
		status, tag, assets := stub.status, stub.tag, stub.assets
		hook := stub.beforeReply
		stub.beforeReply = nil
		stub.mu.Unlock()
		if hook != nil {
			hook()
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"tag_name":"` + tag + `","html_url":"https://github.com/GeiserX/CashPilot/releases/tag/` + tag + `","assets":` + assets + `}`))
		}
	}))
	t.Cleanup(srv.Close)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	oldURL, oldHTTP, oldNow, oldVersion, oldAnnounce := releaseCheckURL, releaseHTTP, releaseNow, appVersion, announceRelease
	t.Cleanup(func() {
		releaseCheckURL, releaseHTTP, releaseNow, appVersion, announceRelease = oldURL, oldHTTP, oldNow, oldVersion, oldAnnounce
	})
	releaseCheckURL = srv.URL + "/repos/GeiserX/CashPilot/releases/latest"
	releaseHTTP = srv.Client()
	releaseNow = func() time.Time { return now }
	appVersion = "v2.3.0"
	announceRelease = func(*App) {}
	return app, stub, &now
}

func notice(t *testing.T, app *appUnderTest) *ReleaseNotice {
	t.Helper()
	state, err := app.GetAppState()
	if err != nil {
		t.Fatalf("GetAppState: %v", err)
	}
	return state.ReleaseNotice
}

func TestTwoChecksInOneDayAskGitHubOnce(t *testing.T) {
	app, stub, now := releaseCheckUnderTest(t, "v2.4.0")
	app.runReleaseCheck(context.Background())
	*now = now.Add(23 * time.Hour)
	app.runReleaseCheck(context.Background())
	if got := stub.hits(); got != 1 {
		t.Fatalf("%d hits, want 1", got)
	}
	*now = now.Add(time.Hour)
	app.runReleaseCheck(context.Background())
	if got := stub.hits(); got != 2 {
		t.Fatalf("a day later: %d hits, want 2", got)
	}
}

func TestTheRequestCarriesNothingAboutTheUser(t *testing.T) {
	app, stub, _ := releaseCheckUnderTest(t, "v2.4.0")
	app.runReleaseCheck(context.Background())
	if stub.hits() != 1 {
		t.Fatalf("%d hits, want 1", stub.hits())
	}
	r := stub.requests[0]
	if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.ContentLength > 0 {
		t.Fatalf("request %s %s carried a query or a body", r.Method, r.URL)
	}
	if ua := r.Header.Get("User-Agent"); ua != "CashPilotClub-Desktop" {
		t.Fatalf("User-Agent %q; want exactly CashPilotClub-Desktop", ua)
	}
	for name := range r.Header {
		switch name {
		case "User-Agent", "Accept", "Accept-Encoding":
		default:
			t.Errorf("header %s: %q sent", name, r.Header.Get(name))
		}
	}
}

func TestAFailedCheckStillCountsForTheDay(t *testing.T) {
	app, stub, now := releaseCheckUnderTest(t, "v2.4.0")
	stub.status = http.StatusForbidden
	app.runReleaseCheck(context.Background())
	*now = now.Add(time.Hour)
	stub.status = http.StatusOK
	app.runReleaseCheck(context.Background())
	if got := stub.hits(); got != 1 {
		t.Fatalf("%d hits after a refused request, want 1", got)
	}
	if n := notice(t, app); n != nil {
		t.Fatalf("a refused request showed %+v", n)
	}
}

func TestOffAsksNothing(t *testing.T) {
	app, stub, _ := releaseCheckUnderTest(t, "v2.4.0")
	if _, err := app.SaveSettings(map[string]string{"updateCheck": "false"}); err != nil {
		t.Fatal(err)
	}
	app.runReleaseCheck(context.Background())
	if got := stub.hits(); got != 0 {
		t.Fatalf("%d hits with the check off, want 0", got)
	}
}

func TestNoticeShowsOnlyWhenNewerAndNotDismissed(t *testing.T) {
	app, stub, now := releaseCheckUnderTest(t, "v2.4.0")
	app.runReleaseCheck(context.Background())
	n := notice(t, app)
	if n == nil || n.Version != "2.4.0" || n.URL != "https://github.com/GeiserX/CashPilot/releases/tag/v2.4.0" {
		t.Fatalf("notice %+v; want 2.4.0 with its release page", n)
	}
	if err := app.DismissReleaseNotice(n.Version); err != nil {
		t.Fatal(err)
	}
	if n := notice(t, app); n != nil {
		t.Fatalf("a dismissed notice came back: %+v", n)
	}
	stub.tag = "v2.5.0"
	*now = now.Add(25 * time.Hour)
	app.runReleaseCheck(context.Background())
	if n := notice(t, app); n == nil || n.Version != "2.5.0" {
		t.Fatalf("a newer release after a dismissal showed %+v; want 2.5.0", n)
	}
	appVersion = "v2.5.0"
	if n := notice(t, app); n != nil {
		t.Fatalf("the running version showed %+v", n)
	}
	appVersion = ""
	if n := notice(t, app); n != nil {
		t.Fatalf("a build that does not know its version showed %+v", n)
	}
}

func TestSaveSettingsUpdateCheckFalseHidesNotice(t *testing.T) {
	app, _, _ := releaseCheckUnderTest(t, "v2.4.0")
	app.runReleaseCheck(context.Background())
	if notice(t, app) == nil {
		t.Fatal("no notice before turning the check off")
	}
	state, err := app.SaveSettings(map[string]string{"updateCheck": "off"})
	if err != nil {
		t.Fatal(err)
	}
	if n := notice(t, app); n != nil {
		t.Fatalf("the check is off but %+v shows", n)
	}
	found := false
	for _, s := range state.Environment {
		if s.Key == "CASHPILOT_UPDATE_CHECK" {
			found = true
			if s.Value != "false" {
				t.Fatalf("CASHPILOT_UPDATE_CHECK = %q after off; want false", s.Value)
			}
		}
	}
	if !found {
		t.Fatal("Settings has no CASHPILOT_UPDATE_CHECK row")
	}
	if _, err := app.SaveSettings(map[string]string{"updateCheck": "true"}); err != nil {
		t.Fatal(err)
	}
	if notice(t, app) == nil {
		t.Fatal("turning the check back on did not bring the notice back")
	}
}

func TestTheDayIsSharedThroughTheConfigFile(t *testing.T) {
	app, stub, _ := releaseCheckUnderTest(t, "v2.4.0")
	app.runReleaseCheck(context.Background())
	// A second process: its own Manager over the same file.
	other, err := config.NewManager()
	if err != nil {
		t.Fatal(err)
	}
	second := &App{cfg: other}
	second.runReleaseCheck(context.Background())
	if got := stub.hits(); got != 1 {
		t.Fatalf("a second process asked again: %d hits, want 1", got)
	}
}

func TestASaveWithoutUpdateCheckKeepsTheOffAnotherProcessSaved(t *testing.T) {
	app := newPayloadTestApp(t, nil)
	other, err := config.NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Update(func(cur *config.AppConfig) { cur.UpdateCheckOff = true }); err != nil {
		t.Fatal(err)
	}
	if _, err := app.SaveSettings(map[string]string{"displayCurrency": "EUR"}); err != nil {
		t.Fatal(err)
	}
	if !app.cfg.Config().UpdateCheckOff {
		t.Fatal("a currency-only save turned the update check back on")
	}
}

func TestReleaseSaveRetriesWithoutRefetch(t *testing.T) {
	app, stub, now := releaseCheckUnderTest(t, "v2.4.0")
	events := 0
	announceRelease = func(a *App) {
		events++
		if releaseNotice(a.cfg.Config()) == nil {
			t.Error("announced an unsaved release")
		}
	}
	// The daily claim succeeds. Block just the result's atomic rename.
	path := filepath.Join(app.cfg.AppDir(), "config.json")
	stub.mu.Lock()
	stub.beforeReply = func() {
		if err := os.Rename(path, path+".claim"); err != nil {
			t.Error(err)
			return
		}
		if err := os.Mkdir(path, 0700); err != nil {
			t.Error(err)
		}
	}
	stub.mu.Unlock()
	ctx := context.Background()
	app.runReleaseCheck(ctx)
	if events != 0 || releaseNotice(app.cfg.Config()) != nil {
		t.Errorf("failed save published the release (%d events)", events)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".claim", path); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Hour)
	if app.runReleaseCheck(ctx) {
		t.Error("retry made a fresh request")
	}
	app.runReleaseCheck(ctx)
	disk, err := config.NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if n := releaseNotice(disk.Config()); n == nil || n.Version != "2.4.0" || events != 1 || stub.hits() != 1 {
		t.Fatalf("after retry: notice=%+v events=%d requests=%d", n, events, stub.hits())
	}
}

func TestServerOnlyReleaseShowsNoNotice(t *testing.T) {
	app, stub, now := releaseCheckUnderTest(t, "v3.7.0")
	stub.assets = `[{"name":"CashPilot-server-linux-amd64.tar.gz"}]`
	events := 0
	announceRelease = func(*App) { events++ }

	app.runReleaseCheck(context.Background())
	if n := notice(t, app); n != nil {
		t.Fatalf("server-only release showed notice %+v", n)
	}
	if events != 0 {
		t.Fatalf("server-only release fired %d announce events; want 0", events)
	}

	stub.mu.Lock()
	stub.tag = "v4.0.0"
	stub.assets = `[{"name":"CashPilot-Desktop-darwin-arm64.zip"}]`
	stub.mu.Unlock()
	*now = now.Add(25 * time.Hour)
	app.runReleaseCheck(context.Background())

	n := notice(t, app)
	if n == nil || n.Version != "4.0.0" || n.URL != "https://github.com/GeiserX/CashPilot/releases/tag/v4.0.0" {
		t.Fatalf("v4.0.0 with Desktop asset showed %+v; want 4.0.0 on GeiserX/CashPilot", n)
	}
	if events != 1 {
		t.Fatalf("v4.0.0 fired %d announce events; want 1", events)
	}
}

// A server-only release published after a Desktop one is unknown, not "nothing
// new": the Desktop release the user was told about stays on screen.
func TestServerOnlyReleaseKeepsTheDesktopNotice(t *testing.T) {
	app, stub, now := releaseCheckUnderTest(t, "v4.0.0")
	stub.assets = `[{"name":"CashPilot-Desktop-darwin-arm64.zip"}]`
	events := 0
	announceRelease = func(*App) { events++ }

	app.runReleaseCheck(context.Background())
	if n := notice(t, app); n == nil || n.Version != "4.0.0" {
		t.Fatalf("v4.0.0 with a Desktop asset showed %+v; want 4.0.0", n)
	}

	stub.mu.Lock()
	stub.tag = "v4.0.1"
	stub.assets = `[{"name":"CashPilot-server-linux-amd64.tar.gz"}]`
	stub.mu.Unlock()
	*now = now.Add(25 * time.Hour)
	app.runReleaseCheck(context.Background())

	n := notice(t, app)
	if n == nil || n.Version != "4.0.0" || n.URL != "https://github.com/GeiserX/CashPilot/releases/tag/v4.0.0" {
		t.Fatalf("server-only v4.0.1 after v4.0.0 showed %+v; want the 4.0.0 notice kept", n)
	}
	if events != 1 {
		t.Fatalf("server-only v4.0.1 fired %d announce events in total; want 1", events)
	}
}
