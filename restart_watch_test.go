package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/health"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// loopShown says the dashboard calls the service failing because it keeps restarting.
func loopShown(r health.Report) bool {
	return r.State == health.StateFailing && strings.Contains(strings.Join(r.Reasons, " | "), i18n.T("go.health.restarting"))
}

// refusedLogin is what URnetwork prints, in one run, when the provider refuses its
// login: Go panics with the provider's message above a stack trace.
var refusedLogin = []string{"connecting", "panic: Invalid user or password. [recovered, repanicked]", "", "goroutine 1 [running]:"}

func printRun(app *appUnderTest, name string, lines []string) {
	for _, line := range lines {
		app.Docker.Print(name, line)
	}
}

// deployLooping deploys URnetwork with a login the provider refuses and lets the
// restart policy start it again twice, the app printing the refusal in every run.
// The watch passes between steps, as its timer would.
func deployLooping(t *testing.T, app *appUnderTest, watchers ...*App) string {
	t.Helper()
	deployed, err := app.DeployService("urnetwork", map[string]string{
		"UR_USER_AUTH": "someone@example.test", "UR_PASSWORD": "wrong-" + t.Name(),
	}, nil, nil)
	if err != nil {
		t.Fatalf("DeployService: %v", err)
	}
	name := deployed.Name
	if name == "" {
		name = "cashpilot-urnetwork"
	}
	ctx := context.Background()
	watch := func() {
		for _, w := range watchers {
			w.watchRestarts(ctx)
		}
	}
	printRun(app, name, refusedLogin)
	watch()
	for range 2 {
		app.Docker.ExitOnItsOwn(name, 2)
		watch()
		app.Docker.RunAgain(name)
		printRun(app, name, refusedLogin)
		watch()
	}
	return name
}

// The flow the dashboard was wrong in: deploy URnetwork with a login the provider
// refuses, then look at the dashboard without pressing Refresh. The deploy card says
// "Deployed." and the dashboard reads the stored state, so it showed "running", health
// 100 and nothing under Needs attention while the container was started again and
// again. The watch tells the window; the window's next read must then say the
// service is failing and why, in words written for it, in both of the states a loop
// is seen in: up for its second, and restarting between runs.
func TestACrashLoopAfterADeployReachesTheDashboardWithoutARefresh(t *testing.T) {
	app := newAppUnderTest(t)
	ctx := context.Background()
	dashboard := func() health.Report {
		// What GetAppState hands the dashboard: the stored rows, never refreshed here.
		return app.producerStates(app.store.ListDeployments())["urnetwork"]
	}

	deployed, err := app.DeployService("urnetwork", map[string]string{
		"UR_USER_AUTH": "someone@example.test", "UR_PASSWORD": "wrong-" + t.Name(),
	}, nil, nil)
	if err != nil {
		t.Fatalf("DeployService: %v", err)
	}
	name := deployed.Name
	if name == "" {
		name = "cashpilot-urnetwork"
	}
	// The control: up and never restarted, it is not called a loop.
	printRun(app, name, refusedLogin)
	if app.watchRestarts(ctx) {
		t.Error("nothing loops yet: the window must not be told")
	}
	if got := dashboard(); got.State.NotEarning() || loopShown(got) {
		t.Fatalf("a container that has not restarted is not looping; got %s", verdictText(got))
	}

	told := false
	for range 2 {
		app.Docker.ExitOnItsOwn(name, 2)
		told = app.watchRestarts(ctx) || told
		app.Docker.RunAgain(name)
		printRun(app, name, refusedLogin)
		told = app.watchRestarts(ctx) || told
	}
	if !told {
		t.Error("the window must be told, or it keeps drawing the old state")
	}
	// The window redraws when told, and then shows the loop.
	if _, err := app.GetAppState(); err != nil {
		t.Fatalf("GetAppState: %v", err)
	}
	if app.watchRestarts(ctx) {
		t.Error("still looping, as the window shows: the window must not be told again")
	}

	check := func(when, explanation string) {
		got := dashboard()
		if !loopShown(got) {
			t.Fatalf("%s: a crash loop after a deploy must read as failing without a refresh; got %s", when, verdictText(got))
		}
		text := strings.Join(got.Reasons, " | ")
		if !strings.Contains(text, i18n.T("go.health.restarting")) || !strings.Contains(text, i18n.T(explanation)) {
			t.Errorf("%s: the reason must say it keeps restarting and that the login was refused (%s); got %q", when, explanation, text)
		}
		if strings.Contains(text, "Invalid user or password") {
			t.Errorf("%s: the container's own log line must not reach the dashboard; got %q", when, text)
		}
	}
	// Up for its second, the run has not ended: the refusal is what it printed while
	// running. Restarting, the run that ended was stopped by it.
	check("up for its second", "go.health.running.login")
	app.Docker.ExitOnItsOwn(name, 2)
	check("restarting between runs", "go.health.exit.login")

	if row, ok, _ := app.store.GetDeployment("urnetwork"); !ok || row.Status != "running" {
		t.Errorf("the row is the one the deploy wrote, never refreshed here; got %+v", row)
	}
}

// otherProcess is a second process on the same data: the headless helper beside the
// window. It shares the store and the runtime and has a manager of its own.
func otherProcess(app *appUnderTest) *App {
	provider := runtime.NewDockerProvider()
	return &App{
		ctx: app.ctx, cfg: app.cfg, store: app.store, catalog: app.catalog, runtime: provider,
		services: services.NewManager(provider, app.catalog, app.store),
	}
}

// The window and the helper both used to keep a restart checkpoint of their own and
// write an event per restart they saw, so one exit was counted once per process.
// Now neither writes anything: each works the status out from what the runtime says,
// so two of them, or ten passes of one, give the same answer and count nothing twice.
func TestTwoProcessesWatchingOneStoreNeverCountARestartTwice(t *testing.T) {
	app := newAppUnderTest(t)
	helper := otherProcess(app)
	before := app.store.HealthScores(7)["urnetwork"]
	name := deployLooping(t, app, app.App, helper)
	for range 10 {
		app.watchRestarts(context.Background())
		helper.watchRestarts(context.Background())
	}

	if c, _ := app.Docker.Container(name); c.RestartCount != 2 {
		t.Fatalf("the runtime restarted it twice; the fake says %d", c.RestartCount)
	}
	after := app.store.HealthScores(7)["urnetwork"]
	if after.Restarts != before.Restarts || after.Crashes != before.Crashes {
		t.Errorf("the watch must write no restart or crash: before %d/%d, after %d/%d (the runtime made 2 restarts)",
			before.Restarts, before.Crashes, after.Restarts, after.Crashes)
	}
	rows := app.store.ListDeployments()
	for who, a := range map[string]*App{"window": app.App, "helper": helper} {
		if got := a.producerStates(rows)["urnetwork"]; !loopShown(got) {
			t.Errorf("%s: both processes must see the same loop; got %s", who, verdictText(got))
		}
	}
}

// Only a window has anything to redraw, so the headless helper runs no watch.
func TestOnlyAProcessWithAWindowRunsTheRestartWatch(t *testing.T) {
	app := newAppUnderTest(t)
	app.window = false
	app.startRestartWatch(context.Background())
	if app.restartWatchStop != nil {
		app.stopRestartWatch()
		t.Fatal("the headless helper started a restart watch")
	}
	app.window = true
	app.startRestartWatch(context.Background())
	if app.restartWatchStop == nil {
		t.Fatal("the window must run the restart watch")
	}
	app.stopRestartWatch()
}

// seedFirstCopy puts a first copy the app made into the runtime and its row into the
// store, as a deploy would leave them.
func seedFirstCopy(t *testing.T, app *appUnderTest, slug string, c harness.Container) string {
	t.Helper()
	c.Name = "cashpilot-" + slug
	if c.Labels == nil {
		c.Labels = map[string]string{}
	}
	c.Labels[runtime.LabelManaged], c.Labels[runtime.LabelRuntime], c.Labels[runtime.LabelService] = "true", "existing-docker", slug
	id := app.Docker.Seed(c)
	if err := app.store.UpsertDeployment(store.Deployment{Slug: slug, ContainerID: id, Name: c.Name, Image: c.Image, Status: "running", Runtime: "existing-docker"}); err != nil {
		t.Fatal(err)
	}
	return id
}

// Podman's Docker-compatible API never says "restarting": between runs it says
// "exited" for an instant, then "running". It does report the restart count and the
// start of the current run, which is all the rule needs, so a Podman container that
// was looping before the app opened is a loop on the first look.
func TestAPodmanCrashLoopIsALoopWithoutEverSayingRestarting(t *testing.T) {
	app := newAppUnderTest(t)
	seedFirstCopy(t, app, "urnetwork", harness.Container{
		Image: "bringyour/community-provider:g4-latest", State: "running", RestartCount: 5,
		StartedAt: time.Now().Add(-3 * time.Second), FinishedAt: time.Now().Add(-4 * time.Second),
	})
	if !app.watchRestarts(context.Background()) {
		t.Error("a loop on the first look must tell the window")
	}
	got := app.producerStates(app.store.ListDeployments())["urnetwork"]
	if !loopShown(got) {
		t.Errorf("restarted 5 times and up for 3 s is a loop on Podman too; got %s", verdictText(got))
	}
}

// The app was closed while a container looped, and is opened again: the runtime's
// count and the young run say it loops on the first look, with no history of earlier
// looks needed, so nothing is lost by closing the app.
func TestAReopenedAppSeesAnOngoingLoopAtOnce(t *testing.T) {
	app := newAppUnderTest(t)
	seedFirstCopy(t, app, "urnetwork", harness.Container{
		Image: "bringyour/community-provider:g4-latest", State: "running", RestartCount: 4,
		StartedAt: time.Now().Add(-20 * time.Second), FinishedAt: time.Now().Add(-21 * time.Second),
	})
	app.watchRestarts(context.Background())
	if got := app.producerStates(app.store.ListDeployments())["urnetwork"]; !loopShown(got) {
		t.Errorf("a loop that began while the app was closed must show at once; got %s", verdictText(got))
	}
	// The control: the same count, but up for an hour, is a recovered container.
	other := newAppUnderTest(t)
	seedFirstCopy(t, other, "urnetwork", harness.Container{
		Image: "bringyour/community-provider:g4-latest", State: "running", RestartCount: 4,
		StartedAt: time.Now().Add(-time.Hour), FinishedAt: time.Now().Add(-time.Hour - time.Second),
	})
	other.watchRestarts(context.Background())
	if got := other.producerStates(other.store.ListDeployments())["urnetwork"]; loopShown(got) {
		t.Errorf("up for an hour is recovered; got %s", verdictText(got))
	}
}

// The explanation reads one run only. Here the first run was refused its login, the
// second ran fine for a while and stopped without an error line, and the third, now
// up for a second, has printed nothing wrong yet. Reading back from the third run's
// start without a lower bound finds the first run's refusal and blames it on a login
// that worked. The run before a running one cannot be told apart from older runs, so
// only the current run is read, and it explains nothing yet.
func TestALoopsExplanationNeverComesFromAnOlderRun(t *testing.T) {
	app := newAppUnderTest(t)
	ctx := context.Background()
	deployed, err := app.DeployService("urnetwork", map[string]string{
		"UR_USER_AUTH": "someone@example.test", "UR_PASSWORD": "fixed-" + t.Name(),
	}, nil, nil)
	if err != nil {
		t.Fatalf("DeployService: %v", err)
	}
	name := deployed.Name
	if name == "" {
		name = "cashpilot-urnetwork"
	}
	printRun(app, name, refusedLogin)
	app.watchRestarts(ctx)
	app.Docker.ExitOnItsOwn(name, 2)
	app.watchRestarts(ctx)
	app.Docker.RunAgain(name)
	app.Docker.Print(name, "connected; sharing bandwidth")
	app.watchRestarts(ctx)
	app.Docker.ExitOnItsOwn(name, 0)
	app.watchRestarts(ctx)
	app.Docker.RunAgain(name)
	app.Docker.Print(name, "connecting")
	app.watchRestarts(ctx)

	got := app.producerStates(app.store.ListDeployments())["urnetwork"]
	if got.State != health.StateFailing {
		t.Fatalf("restarted twice and up for a second is a loop; got %s", verdictText(got))
	}
	for _, key := range []string{"go.health.exit.login", "go.health.exit.rateLimited", "go.health.exit.network", "go.health.exit.other",
		"go.health.running.login", "go.health.running.rateLimited", "go.health.running.network", "go.health.running.other"} {
		if strings.Contains(strings.Join(got.Reasons, " | "), i18n.T(key)) {
			t.Errorf("the explanation %s comes from a run before the current one; got %s", key, verdictText(got))
		}
	}

	// The positive control: the same current run, once it prints the refusal, is
	// explained by it.
	printRun(app, name, refusedLogin)
	got = app.producerStates(app.store.ListDeployments())["urnetwork"]
	if !strings.Contains(strings.Join(got.Reasons, " | "), i18n.T("go.health.running.login")) {
		t.Errorf("the current run's own refusal must explain the loop; got %s", verdictText(got))
	}
}

// A hundred copies of one service are one service: only its first copy is
// inspected, once per pass, never every copy before the rest are dropped.
func TestTheWatchInspectsOnlyFirstCopies(t *testing.T) {
	app := newAppUnderTest(t)
	first := seedFirstCopy(t, app, "honeygain", harness.Container{Image: "honeygain/client:1.0.0", State: "running", StartedAt: time.Now().Add(-time.Hour)})
	for n := 2; n <= 100; n++ {
		app.Docker.Seed(harness.Container{
			Name: fmt.Sprintf("cashpilot-honeygain-%d", n), Image: "honeygain/client:1.0.0", State: "running",
			Labels: map[string]string{
				runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker",
				runtime.LabelService: "honeygain", runtime.LabelInstance: fmt.Sprint(n),
			},
		})
	}
	app.Docker.ResetCalls()
	app.watchRestarts(context.Background())
	var inspects []string
	for _, call := range app.Docker.Calls() {
		if strings.HasPrefix(call, "GET /containers/") && strings.HasSuffix(call, "/json") && call != "GET /containers/json" {
			inspects = append(inspects, call)
		}
	}
	if len(inspects) != 1 || inspects[0] != "GET /containers/"+first+"/json" {
		t.Errorf("one pass over 100 copies must inspect the first copy once; inspected %d: %v", len(inspects), inspects)
	}
}

// Two first copies of one service can be listed at once for an instant. The loop is
// judged from the one the deployment row names, whichever the runtime lists last.
func TestTheLoopIsJudgedFromTheContainerTheRowNames(t *testing.T) {
	for _, rowNamesLooper := range []bool{true, false} {
		app := newAppUnderTest(t)
		labels := func() map[string]string {
			return map[string]string{runtime.LabelManaged: "true", runtime.LabelRuntime: "existing-docker", runtime.LabelService: "urnetwork"}
		}
		looper := app.Docker.Seed(harness.Container{Name: "cashpilot-urnetwork-a", Image: "i:1", State: "running", RestartCount: 6,
			StartedAt: time.Now().Add(-2 * time.Second), Labels: labels()})
		steady := app.Docker.Seed(harness.Container{Name: "cashpilot-urnetwork-b", Image: "i:1", State: "running",
			StartedAt: time.Now().Add(-time.Hour), Labels: labels()})
		id := steady
		if rowNamesLooper {
			id = looper
		}
		if err := app.store.UpsertDeployment(store.Deployment{Slug: "urnetwork", ContainerID: id, Name: "cashpilot-urnetwork", Image: "i:1", Status: "running", Runtime: "existing-docker"}); err != nil {
			t.Fatal(err)
		}
		if got := app.producerStates(app.store.ListDeployments())["urnetwork"]; loopShown(got) != rowNamesLooper {
			t.Errorf("row names the looping container: %v; got %s", rowNamesLooper, verdictText(got))
		}
	}
}

// A refresh during a loop wrote "restarting" into the deployment row, and the
// container has run for ten minutes since. The dashboard draws the status it is
// handed, so it showed a recovered service as Degraded, "restarting", with a Start
// button. GetAppState hands it the runtime's word now for the container the row
// names, and writes nothing to the database.
func TestTheDashboardIsHandedTheRuntimesStatusNotAStaleRow(t *testing.T) {
	for _, rowNamesIt := range []bool{true, false} {
		app := newAppUnderTest(t)
		id := seedFirstCopy(t, app, "urnetwork", harness.Container{
			Image: "bringyour/community-provider:g4-latest", State: "running", RestartCount: 4,
			StartedAt: time.Now().Add(-10 * time.Minute), FinishedAt: time.Now().Add(-10*time.Minute - time.Second),
		})
		if !rowNamesIt {
			// The control: facts about another container say nothing about the row's.
			id = "0123456789ab0123456789ab"
		}
		if err := app.store.UpsertDeployment(store.Deployment{Slug: "urnetwork", ContainerID: id, Name: "cashpilot-urnetwork",
			Image: "bringyour/community-provider:g4-latest", Status: "restarting", Runtime: "existing-docker"}); err != nil {
			t.Fatal(err)
		}
		state, err := app.GetAppState()
		if err != nil {
			t.Fatalf("GetAppState: %v", err)
		}
		var shown string
		for _, dep := range state.Deployments {
			if dep.Slug == "urnetwork" {
				shown = dep.Status
			}
		}
		want := "running"
		if !rowNamesIt {
			want = "restarting"
		}
		if shown != want {
			t.Errorf("row names the container: %v; the dashboard is handed %q, want %q", rowNamesIt, shown, want)
		}
		if rowNamesIt && state.ProducerStates["urnetwork"].Looping {
			t.Errorf("up for ten minutes is recovered; got %s", verdictText(state.ProducerStates["urnetwork"]))
		}
		if row, ok, _ := app.store.GetDeployment("urnetwork"); !ok || row.Status != "restarting" {
			t.Errorf("the stored row must stay as it was; got %+v", row)
		}
	}
}

// The watch saw a loop and told the window, but the window's read landed in Podman's
// "exited" instant between runs and drew "Nothing needs you". The watch then compared
// its next pass with its own last one, saw the same loop, and never told the window
// again. It compares with what the window last drew, so it tells it until the window
// shows the loop, and then stops.
func TestTheWatchTellsTheWindowUntilItShowsTheLoop(t *testing.T) {
	app := newAppUnderTest(t)
	ctx := context.Background()
	seedFirstCopy(t, app, "urnetwork", harness.Container{
		Image: "bringyour/community-provider:g4-latest", State: "running", RestartCount: 3,
		StartedAt: time.Now().Add(-2 * time.Second), FinishedAt: time.Now().Add(-3 * time.Second),
	})
	if !app.watchRestarts(ctx) {
		t.Fatal("a loop on the first look must tell the window")
	}
	app.Docker.SetExited("cashpilot-urnetwork", 1)
	state, err := app.GetAppState()
	if err != nil {
		t.Fatalf("GetAppState: %v", err)
	}
	if state.ProducerStates["urnetwork"].Looping {
		t.Fatalf("the window's read in the exited instant draws no loop; got %s", verdictText(state.ProducerStates["urnetwork"]))
	}
	app.Docker.RunAgain("cashpilot-urnetwork")
	if !app.watchRestarts(ctx) {
		t.Error("the window drew no loop and the watch sees one: it must tell the window again")
	}
	if !app.watchRestarts(ctx) {
		t.Error("the window has not drawn it yet: the watch must keep telling it")
	}
	if state, err = app.GetAppState(); err != nil || !state.ProducerStates["urnetwork"].Looping {
		t.Fatalf("the redraw shows the loop; got %v %s", err, verdictText(state.ProducerStates["urnetwork"]))
	}
	if app.watchRestarts(ctx) {
		t.Error("the window shows the loop: nothing to tell")
	}
}

// The window drew a loop before its run printed anything, so with no explanation. The
// refusal the run printed next is a change to what the window should say, and the
// watch tells it; once drawn, it is not told again.
func TestTheWatchTellsTheWindowWhenALoopsExplanationAppears(t *testing.T) {
	app := newAppUnderTest(t)
	ctx := context.Background()
	seedFirstCopy(t, app, "urnetwork", harness.Container{
		Image: "bringyour/community-provider:g4-latest", State: "running", RestartCount: 3,
		StartedAt: time.Now().Add(-2 * time.Second), FinishedAt: time.Now().Add(-3 * time.Second),
	})
	app.Docker.Print("cashpilot-urnetwork", "connecting")
	app.watchRestarts(ctx)
	state, err := app.GetAppState()
	if err != nil {
		t.Fatalf("GetAppState: %v", err)
	}
	if got := state.ProducerStates["urnetwork"]; !loopShown(got) || strings.Contains(verdictText(got), i18n.T("go.health.running.login")) {
		t.Fatalf("drawn: a loop with no explanation yet; got %s", verdictText(got))
	}
	if app.watchRestarts(ctx) {
		t.Error("the control: nothing new, nothing to tell")
	}
	printRun(app, "cashpilot-urnetwork", refusedLogin)
	if !app.watchRestarts(ctx) {
		t.Error("the run printed a refusal the window does not show: the watch must tell it")
	}
	if state, err = app.GetAppState(); err != nil || !strings.Contains(verdictText(state.ProducerStates["urnetwork"]), i18n.T("go.health.running.login")) {
		t.Fatalf("the redraw explains the loop; got %v %s", err, verdictText(state.ProducerStates["urnetwork"]))
	}
	if app.watchRestarts(ctx) {
		t.Error("the window shows the explanation: nothing to tell")
	}
}
