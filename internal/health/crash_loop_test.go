package health

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
)

// urnetworkRun is the last run of a URnetwork container given a wrong password: the
// client panics on the refused login, Go prints its trace, and the restart policy
// starts it again about a second later.
const urnetworkRun = `2026-12-15T18:50:41Z connecting to the provider
panic: Invalid user or password. [recovered, repanicked]

goroutine 1 [running]:
main.main()
	/build/connect/errors.go:41 +0x1d
github.com/urnetwork/connect.(*Client).Error(...)
	/build/connect/client.go:212
exit status 2
`

// A container the restart policy keeps starting again is "running" for about a second
// per restart, and a refresh that lands in that second used to read it as up and
// earning-not-checked with nothing wrong. The restarts the watch saw and the start of
// the current run say otherwise, and the reason says what kind of error the last run
// printed, in words written here.
func TestCollectCallsARunningCrashLoopFailingWithItsLastErrorsKind(t *testing.T) {
	logs := &fakeRunLogs{lastRun: urnetworkRun}
	got := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{loopingDeployed("urnetwork")})["urnetwork"]
	if got.State != StateFailing {
		t.Fatalf("a container restarted 9 times and up for 2 s must be failing, got %q (%s)", got.State, reasonText(got))
	}
	text := reasonText(got)
	for _, key := range []string{"go.health.restarting", "go.health.exit.login"} {
		if !strings.Contains(text, i18n.T(key)) {
			t.Errorf("the reason must carry %s, got %q", key, text)
		}
	}
	for _, from := range []string{"Invalid user or password", "errors.go", "goroutine"} {
		if strings.Contains(text, from) {
			t.Errorf("nothing from the log may reach the reason, got %q", text)
		}
	}
}

// The "restarting" state itself gets the last error's kind too.
func TestCollectGivesARestartingContainerItsLastErrorsKind(t *testing.T) {
	logs := &fakeRunLogs{lastRun: "level=error msg=\"429 Too Many Requests\"\n"}
	got := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{{
		Slug: "urnetwork", ContainerState: "restarting", Runtime: "docker",
	}})["urnetwork"]
	if got.State != StateFailing || !strings.Contains(reasonText(got), i18n.T("go.health.exit.rateLimited")) {
		t.Errorf("got %+v", got)
	}
}

// The controls. Each is a container that is not looping, or whose facts prove nothing
// about the container deployed now, and each is judged as before without a log read:
// it recovered (up past the window); it was never restarted; it was restarted once,
// even a moment ago; its facts are about a container a redeploy replaced; its run
// starts in the future, or its restarts were seen in the future (a clock that moved);
// its restarts are older than the loop window; the watch has read nothing.
func TestCollectDoesNotCallAContainerThatIsNotLoopingALoop(t *testing.T) {
	now := time.Now()
	run := func(id string, startedAgo time.Duration, restartsAgo ...time.Duration) *RunFacts {
		r := &RunFacts{ContainerID: id, Status: "running", StartedAt: now.Add(-startedAgo)}
		for _, ago := range restartsAgo {
			r.Restarts = append(r.Restarts, now.Add(-ago))
		}
		return r
	}
	cases := map[string]*RunFacts{
		"recovered":        run("c1", 10*time.Minute, 11*time.Minute, 10*time.Minute),
		"never-restarted":  run("c1", 2*time.Second),
		"restarted-once":   run("c1", 2*time.Second, 2*time.Second),
		"replaced":         run("old", 2*time.Second, 30*time.Second, 2*time.Second),
		"future-start":     run("c1", -time.Minute, 30*time.Second, 2*time.Second),
		"future-restarts":  run("c1", 2*time.Second, -time.Minute, -2*time.Minute),
		"old-restarts":     run("c1", 2*time.Second, 20*time.Minute, 15*time.Minute),
		"nothing-read-yet": nil,
	}
	logs := &fakeRunLogs{lastRun: urnetworkRun}
	var deployed []Deployed
	for slug, facts := range cases {
		deployed = append(deployed, Deployed{Slug: slug, ContainerState: "running", Runtime: "docker", ContainerID: "c1", Run: facts})
	}
	got := Collect(context.Background(), logs, fakeCatalog{}, deployed)
	for slug := range cases {
		if got[slug].State != StateNotChecked {
			t.Errorf("%s: got %+v, want not-checked", slug, got[slug])
		}
	}
	if len(logs.runs) != 0 {
		t.Errorf("no loop, no last-run read; read %v", logs.runs)
	}
	// The positive control: the same facts with two recent restarts are a loop.
	looping := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{{Slug: "l", ContainerState: "running", Runtime: "docker", ContainerID: "c1", Run: run("c1", 2*time.Second, 40*time.Second, 2*time.Second)}})
	if looping["l"].State != StateFailing {
		t.Errorf("two restarts in the window and a young run is a loop, got %+v", looping["l"])
	}
	// The watch read "restarting" for this container: a loop, whatever the row says.
	between := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{{Slug: "b", ContainerState: "running", Runtime: "docker", ContainerID: "c1", Run: &RunFacts{ContainerID: "c1", Status: "restarting"}}})
	if between["b"].State != StateFailing {
		t.Errorf("a container the watch read as restarting is a loop, got %+v", between["b"])
	}
}

func TestClassifyExitReadsTheLastErrorNotAFrame(t *testing.T) {
	cases := map[string]ExitCause{
		urnetworkRun: ExitLogin,
		"starting\nFATAL: could not open /data/key\nbye\n":            ExitOther,
		"Error: unauthorized\nError: 429 too many requests\n":         ExitRateLimited,
		"error: dial tcp 10.0.0.1:443: connect: connection refused\n": ExitNetwork,
		"all good\nshutting down\n":                                   "",
		"":                                                            "",
		"\tat /src/errors.go:12 invalid password\n":                   "",
	}
	for in, want := range cases {
		if got := classifyExit(in); got != want {
			t.Errorf("classifyExit(%q) = %q, want %q", in, got, want)
		}
	}
}
