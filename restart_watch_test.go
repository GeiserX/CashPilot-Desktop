package main

import (
	"context"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/health"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
)

// The flow the dashboard was wrong in: deploy URnetwork with a login the provider
// refuses, then look at the dashboard without pressing Refresh. The deploy card says
// "Deployed." and the dashboard reads the stored state, so it showed "running", health
// 100 and nothing under Needs attention while the container was started again and
// again. The restart watch runs on its own timer and tells the window; the window's
// next read of the stored state must then say the service is failing and why, in
// words written for it, with the restarts and crashes counted.
func TestACrashLoopAfterADeployReachesTheDashboardWithoutARefresh(t *testing.T) {
	app := newAppUnderTest(t)
	app.Docker.SetLogs("connecting\npanic: Invalid user or password. [recovered, repanicked]\n\ngoroutine 1 [running]:\n")
	deployed, err := app.DeployService("urnetwork", map[string]string{
		"UR_USER_AUTH": "someone@example.test", "UR_PASSWORD": "wrong-" + t.Name(),
	}, nil, nil)
	if err != nil {
		t.Fatalf("DeployService: %v", err)
	}
	ctx := context.Background()
	name := deployed.Name
	if name == "" {
		name = "cashpilot-urnetwork"
	}
	dashboard := func() health.Report {
		// What GetAppState hands the dashboard: the stored rows, never refreshed here.
		return app.producerStates(app.store.ListDeployments())["urnetwork"]
	}

	// The control: up and never restarted, it is not called a loop.
	app.watchRestarts(ctx)
	if got := dashboard(); got.State.NotEarning() {
		t.Fatalf("a container that has not restarted is not looping; got %s", verdictText(got))
	}

	// The provider refuses the login: it exits with 2, Docker starts it again, twice.
	told := false
	for range 2 {
		app.Docker.ExitOnItsOwn(name, 2)
		told = app.watchRestarts(ctx) || told
		app.Docker.RunAgain(name)
		told = app.watchRestarts(ctx) || told
	}
	if !told {
		t.Error("the window must be told, or it keeps drawing the old state")
	}

	got := dashboard()
	if got.State != health.StateFailing {
		t.Fatalf("a crash loop after a deploy must read as failing without a refresh; got %s", verdictText(got))
	}
	text := strings.Join(got.Reasons, " | ")
	if !strings.Contains(text, i18n.T("go.health.restarting")) || !strings.Contains(text, i18n.T("go.health.exit.login")) {
		t.Errorf("the reason must say it keeps restarting and that the login was refused; got %q", text)
	}
	if strings.Contains(text, "Invalid user or password") {
		t.Errorf("the container's own log line must not reach the dashboard; got %q", text)
	}
	if hs := app.store.HealthScores(7)["urnetwork"]; hs.Restarts != 2 || hs.Crashes != 2 {
		t.Errorf("two restarts, each after exit 2: got %d restarts, %d crashes", hs.Restarts, hs.Crashes)
	}
	if row, ok, _ := app.store.GetDeployment("urnetwork"); !ok || row.Status != "running" {
		t.Errorf("the row is the one the deploy wrote, never refreshed here; got %+v", row)
	}
}
