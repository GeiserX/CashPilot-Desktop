package main

import (
	"context"
	"fmt"
	goruntime "runtime"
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
func deployLooping(t *testing.T, app *appUnderTest) string {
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
	printRun(app, name, refusedLogin)
	for range 2 {
		app.Docker.ExitOnItsOwn(name, 2)
		app.Docker.RunAgain(name)
		printRun(app, name, refusedLogin)
	}
	return name
}

// The flow the dashboard was wrong in: deploy URnetwork with a login the provider
// refuses, then look at the dashboard without pressing Refresh. The deploy card says
// "Deployed." and the dashboard reads the stored state, so it showed "running", health
// 100 and nothing under Needs attention while the container was started again and
// again. The window reads the state again on its own timer (frontend/src/main.ts);
// that read must then say the service is failing and why, in words written for it,
// in both of the states a loop is seen in: up for its second, and restarting between
// runs.
func TestACrashLoopAfterADeployReachesTheDashboardWithoutARefresh(t *testing.T) {
	app := newAppUnderTest(t)
	dashboard := func() health.Report {
		// What the window's read is handed: the stored rows, never refreshed here.
		state, err := app.GetAppState()
		if err != nil {
			t.Fatalf("GetAppState: %v", err)
		}
		return state.ProducerStates["urnetwork"]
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
	if got := dashboard(); got.State.NotEarning() || loopShown(got) {
		t.Fatalf("a container that has not restarted is not looping; got %s", verdictText(got))
	}

	for range 2 {
		app.Docker.ExitOnItsOwn(name, 2)
		app.Docker.RunAgain(name)
		printRun(app, name, refusedLogin)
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
// so two of them, or ten reads of one, give the same answer and count nothing twice.
func TestTwoProcessesWatchingOneStoreNeverCountARestartTwice(t *testing.T) {
	app := newAppUnderTest(t)
	helper := otherProcess(app)
	before := app.store.HealthScores(7)["urnetwork"]
	name := deployLooping(t, app)
	for range 10 {
		app.producerStates(app.store.ListDeployments())
		helper.producerStates(app.store.ListDeployments())
	}

	if c, _ := app.Docker.Container(name); c.RestartCount != 2 {
		t.Fatalf("the runtime restarted it twice; the fake says %d", c.RestartCount)
	}
	after := app.store.HealthScores(7)["urnetwork"]
	if after.Restarts != before.Restarts || after.Crashes != before.Crashes {
		t.Errorf("a read must write no restart or crash: before %d/%d, after %d/%d (the runtime made 2 restarts)",
			before.Restarts, before.Crashes, after.Restarts, after.Crashes)
	}
	rows := app.store.ListDeployments()
	for who, a := range map[string]*App{"window": app.App, "helper": helper} {
		if got := a.producerStates(rows)["urnetwork"]; !loopShown(got) {
			t.Errorf("%s: both processes must see the same loop; got %s", who, verdictText(got))
		}
	}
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
	if got := app.producerStates(app.store.ListDeployments())["urnetwork"]; !loopShown(got) {
		t.Errorf("a loop that began while the app was closed must show at once; got %s", verdictText(got))
	}
	// The control: the same count, but up for an hour, is a recovered container.
	other := newAppUnderTest(t)
	seedFirstCopy(t, other, "urnetwork", harness.Container{
		Image: "bringyour/community-provider:g4-latest", State: "running", RestartCount: 4,
		StartedAt: time.Now().Add(-time.Hour), FinishedAt: time.Now().Add(-time.Hour - time.Second),
	})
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
	// Each step a moment after the one before, as a real run's lines and its
	// restarts are, so no line shares its time with the start of the next run.
	for _, step := range []func(){
		func() { printRun(app, name, refusedLogin) },
		func() { app.Docker.ExitOnItsOwn(name, 2) },
		func() { app.Docker.RunAgain(name) },
		func() { app.Docker.Print(name, "connected; sharing bandwidth") },
		func() { app.Docker.ExitOnItsOwn(name, 0) },
		func() { app.Docker.RunAgain(name) },
		func() { app.Docker.Print(name, "connecting") },
	} {
		time.Sleep(2 * time.Millisecond)
		step()
	}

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
// inspected, once per read, never every copy before the rest are dropped.
func TestAReadInspectsOnlyFirstCopies(t *testing.T) {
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
	app.deployedNow(context.Background(), app.store.ListDeployments())
	var inspects []string
	for _, call := range app.Docker.Calls() {
		if strings.HasPrefix(call, "GET /containers/") && strings.HasSuffix(call, "/json") && call != "GET /containers/json" {
			inspects = append(inspects, call)
		}
	}
	if len(inspects) != 1 || inspects[0] != "GET /containers/"+first+"/json" {
		t.Errorf("one read over 100 copies must inspect the first copy once; inspected %d: %v", len(inspects), inspects)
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
			// No answer for the row's own container, so its stale "restarting" is drawn
			// as unknown (TestAStaleRestartingRowIsUnknownWhileTheRuntimeGivesNoAnswer).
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
			want = ""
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

// A row says "restarting" because a refresh caught the container between two runs.
// When the runtime gives no answer for it (its list failed here), that word is no
// evidence of a loop now, and a recovered service must not keep being drawn as
// restarting: the row is drawn as unknown until a read answers. Any other word in
// the row is kept, as before. Nothing is written to the database.
func TestAStaleRestartingRowIsUnknownWhileTheRuntimeGivesNoAnswer(t *testing.T) {
	app := newAppUnderTest(t)
	seedFirstCopy(t, app, "urnetwork", harness.Container{Image: "bringyour/community-provider:g4-latest", State: "running", StartedAt: time.Now().Add(-10 * time.Minute)})
	seedFirstCopy(t, app, "honeygain", harness.Container{Image: "honeygain/client:1.0.0", State: "running", StartedAt: time.Now().Add(-time.Hour)})
	row, _, _ := app.store.GetDeployment("urnetwork")
	row.Status = "restarting"
	if err := app.store.UpsertDeployment(row); err != nil {
		t.Fatal(err)
	}
	drawn := func() map[string]string {
		state, err := app.GetAppState()
		if err != nil {
			t.Fatalf("GetAppState: %v", err)
		}
		out := map[string]string{}
		for _, dep := range state.Deployments {
			out[dep.Slug] = dep.Status
		}
		if got := state.ProducerStates["urnetwork"]; got.State.NotEarning() || got.Looping {
			t.Errorf("no answer from the runtime is no loop; got %s", verdictText(got))
		}
		return out
	}

	app.Docker.FailList(true)
	got := drawn()
	if got["urnetwork"] != "" {
		t.Errorf("a stale restarting row with no answer must be drawn as unknown; got %q", got["urnetwork"])
	}
	if got["honeygain"] != "running" {
		t.Errorf("the control: any other word in the row is kept; got %q", got["honeygain"])
	}
	if row, _, _ := app.store.GetDeployment("urnetwork"); row.Status != "restarting" {
		t.Errorf("nothing is written to the database; the row now says %q", row.Status)
	}

	app.Docker.FailList(false)
	if got := drawn(); got["urnetwork"] != "running" {
		t.Errorf("the next read that answers draws the runtime's word; got %q", got["urnetwork"])
	}
}

// The window reads the state again on a timer instead of a watch running here, so
// drawing the dashboard, for a loop included, and shutting down leave no goroutine of
// this process behind.
func TestDrawingALoopLeavesNoGoroutineRunning(t *testing.T) {
	app := newAppUnderTest(t)
	app.window = true
	seedFirstCopy(t, app, "urnetwork", harness.Container{Image: "bringyour/community-provider:g4-latest", State: "running", RestartCount: 3,
		StartedAt: time.Now().Add(-2 * time.Second), FinishedAt: time.Now().Add(-3 * time.Second)})
	printRun(app, "cashpilot-urnetwork", refusedLogin)
	// Warm up, so anything a first read starts once and keeps (an HTTP client's
	// pool) is in the baseline.
	if _, err := app.GetAppState(); err != nil {
		t.Fatalf("GetAppState: %v", err)
	}
	before := goruntime.NumGoroutine()
	for range 5 {
		state, err := app.GetAppState()
		if err != nil {
			t.Fatalf("GetAppState: %v", err)
		}
		if !loopShown(state.ProducerStates["urnetwork"]) {
			t.Fatalf("the read must show the loop; got %s", verdictText(state.ProducerStates["urnetwork"]))
		}
	}
	app.Shutdown(context.Background())
	deadline := time.Now().Add(5 * time.Second)
	for goruntime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if after := goruntime.NumGoroutine(); after > before {
		buf := make([]byte, 1<<20)
		t.Errorf("%d goroutines before five reads and a shutdown, %d after:\n%s", before, after, buf[:goruntime.Stack(buf, true)])
	}
}
