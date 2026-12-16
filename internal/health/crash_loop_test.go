package health

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
)

// urnetworkRun is one run of a URnetwork container given a wrong password: the client
// panics on the refused login, Go prints its trace, and the restart policy starts it
// again about a second later.
const urnetworkRun = `2026-12-15T18:50:41Z connecting to the provider
panic: Invalid user or password. [recovered, repanicked]

goroutine 1 [running]:
main.main()
	/build/connect/errors.go:41 +0x1d
github.com/urnetwork/connect.(*Client).Error(...)
	/build/connect/client.go:212
exit status 2
`

// timedLine is one log line and when it was printed.
type timedLine struct {
	at   time.Time
	text string
}

// fakeWindowLogs answers a run window: with lines, the ones printed inside it; else
// run, whatever the window. windows records each window asked for.
type fakeWindowLogs struct {
	fakeRunLogs
	run     string
	lines   []timedLine
	wmu     sync.Mutex
	windows [][2]time.Time
}

func (f *fakeWindowLogs) RunWindowLogs(_ context.Context, _, _ string, since, until time.Time, _ int) (string, error) {
	f.wmu.Lock()
	defer f.wmu.Unlock()
	f.windows = append(f.windows, [2]time.Time{since, until})
	if f.lines == nil {
		return f.run, nil
	}
	var out []string
	for _, l := range f.lines {
		if !l.at.Before(since) && !l.at.After(until) {
			out = append(out, l.text)
		}
	}
	return strings.Join(out, "\n"), nil
}

// A container the restart policy keeps starting again is "running" for about a second
// per restart, and a refresh that lands in that second used to read it as up and
// earning-not-checked with nothing wrong. The runtime's restart count and the start
// of the current run say otherwise, and the reason says what kind of error the run
// printed, in words written here.
func TestCollectCallsARunningCrashLoopFailingWithItsLastErrorsKind(t *testing.T) {
	logs := &fakeWindowLogs{run: urnetworkRun}
	got := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{loopingDeployed("urnetwork")})["urnetwork"]
	if got.State != StateFailing || !got.Looping {
		t.Fatalf("a container restarted 9 times and up for 2 s must be failing and looping, got %q (%s)", got.State, reasonText(got))
	}
	text := reasonText(got)
	for _, key := range []string{"go.health.restarting", "go.health.running.login"} {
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

// "restarting" with at least two restarts is a loop, and its explanation is the run
// that just ended: from its start to its end, both bounds given.
func TestCollectGivesARestartingContainerTheRunThatJustEnded(t *testing.T) {
	now := time.Now()
	logs := &fakeWindowLogs{run: "level=error msg=\"429 Too Many Requests\"\n"}
	started, finished := now.Add(-5*time.Second), now.Add(-4*time.Second)
	got := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{{
		Slug: "urnetwork", ContainerState: "running", Runtime: "docker", ContainerID: "c1",
		Run: &RunFacts{ContainerID: "c1", Status: "restarting", RestartCount: 3, StartedAt: started, FinishedAt: finished, ReadAt: now},
	}})["urnetwork"]
	if got.State != StateFailing || !strings.Contains(reasonText(got), i18n.T("go.health.exit.rateLimited")) {
		t.Errorf("got %+v", got)
	}
	if len(logs.windows) != 1 || !logs.windows[0][0].Equal(started) || !logs.windows[0][1].Equal(finished) {
		t.Errorf("the window read must be the ended run's start to its end, got %v", logs.windows)
	}
}

// The controls. Each is a container that is not looping now, or whose facts are not
// about the container the row names, and each is judged without a log read: it
// recovered (up past the window); it was never restarted; it was restarted once, a
// moment ago; it is restarting after its first exit; its facts are about another
// container; its run started far in the future; it is not up; the runtime could not
// be read.
func TestCollectDoesNotCallAContainerThatIsNotLoopingALoop(t *testing.T) {
	now := time.Now()
	run := func(id, status string, restarts int, startedAgo time.Duration) *RunFacts {
		return &RunFacts{ContainerID: id, Status: status, RestartCount: restarts, StartedAt: now.Add(-startedAgo), ReadAt: now}
	}
	cases := map[string]*RunFacts{
		"recovered":         run("c1", "running", 10, 10*time.Minute),
		"never-restarted":   run("c1", "running", 0, 2*time.Second),
		"restarted-once":    run("c1", "running", 1, 2*time.Second),
		"restarting-once":   run("c1", "restarting", 1, 2*time.Second),
		"replaced":          run("old", "running", 9, 2*time.Second),
		"far-future-start":  run("c1", "running", 9, -time.Hour),
		"exited":            run("c1", "exited", 9, 2*time.Second),
		"runtime-not-asked": nil,
	}
	logs := &fakeWindowLogs{run: urnetworkRun}
	var deployed []Deployed
	for slug, facts := range cases {
		deployed = append(deployed, Deployed{Slug: slug, ContainerState: "running", Runtime: "docker", ContainerID: "c1", Run: facts})
	}
	got := Collect(context.Background(), logs, fakeCatalog{}, deployed)
	for slug := range cases {
		if got[slug].State != StateNotChecked || got[slug].Looping {
			t.Errorf("%s: got %+v, want not-checked and not looping", slug, got[slug])
		}
	}
	if len(logs.windows) != 0 {
		t.Errorf("no loop, no log read; read %v", logs.windows)
	}
	// The positive controls: two restarts and a young run, and "restarting" after
	// the second exit, are loops; a start a few seconds ahead (a VM clock) still
	// counts as young.
	for name, facts := range map[string]*RunFacts{
		"young":       run("c1", "running", 2, 40*time.Second),
		"restarting":  run("c1", "restarting", 2, 3*time.Second),
		"clock-ahead": run("c1", "running", 2, -3*time.Second),
	} {
		looping := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{{Slug: "l", ContainerState: "running", Runtime: "docker", ContainerID: "c1", Run: facts}})
		if looping["l"].State != StateFailing || !looping["l"].Looping {
			t.Errorf("%s: a loop, got %+v", name, looping["l"])
		}
	}
	// A short ID in the row names the same container as the runtime's full one.
	full := "0123456789abcdef0123456789abcdef"
	short := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{{Slug: "s", ContainerState: "running", Runtime: "docker", ContainerID: full[:12], Run: run(full, "running", 3, time.Second)}})
	if !short["s"].Looping {
		t.Errorf("a short ID must match its full ID, got %+v", short["s"])
	}
}

// With no answer from the runtime, a row's "restarting" is still the only word there
// is, and it still counts, as before; but no single run can be read to explain it.
func TestARestartingRowCountsWhenTheRuntimeCouldNotBeAsked(t *testing.T) {
	logs := &fakeWindowLogs{run: urnetworkRun}
	got := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{{Slug: "u", ContainerState: "restarting", Runtime: "docker", ContainerID: "c1"}})["u"]
	if got.State != StateFailing || !strings.Contains(reasonText(got), i18n.T("go.health.restarting")) {
		t.Errorf("got %+v", got)
	}
	if got.Looping || len(logs.windows) != 0 || strings.Contains(reasonText(got), i18n.T("go.health.exit.login")) {
		t.Errorf("without the runtime's answer there is no run to read and no loop to list; got %+v, windows %v", got, logs.windows)
	}
}

// A running loop's explanation comes from its current run only: the run before it
// cannot be told apart from older ones, whose refusal may be long fixed. Here an old
// run was refused, a later run worked, and the current run has printed nothing wrong:
// no explanation. The current run's own refusal, once printed, explains it.
func TestARunningLoopsExplanationReadsOnlyTheCurrentRun(t *testing.T) {
	now := time.Now()
	started := now.Add(-3 * time.Second)
	logs := &fakeWindowLogs{lines: []timedLine{
		{now.Add(-10 * time.Minute), "panic: Invalid user or password."},
		{now.Add(-9 * time.Minute), "connected; sharing bandwidth"},
		{started, "connecting"},
	}}
	dep := Deployed{Slug: "u", ContainerState: "running", Runtime: "docker", ContainerID: "c1",
		Run: &RunFacts{ContainerID: "c1", Status: "running", RestartCount: 2, StartedAt: started, FinishedAt: now.Add(-4 * time.Second), ReadAt: now}}
	got := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{dep})["u"]
	if got.State != StateFailing || strings.Contains(reasonText(got), i18n.T("go.health.exit.login")) || strings.Contains(reasonText(got), i18n.T("go.health.running.login")) {
		t.Errorf("an older run's refusal must not explain the current loop; got %+v", got)
	}
	if len(logs.windows) != 1 || !logs.windows[0][0].Equal(started) || !logs.windows[0][1].Equal(now) {
		t.Errorf("the window must be the current run, its start to the read; got %v", logs.windows)
	}
	logs.lines = append(logs.lines, timedLine{now.Add(-time.Second), "panic: Invalid user or password."})
	got = Collect(context.Background(), logs, fakeCatalog{}, []Deployed{dep})["u"]
	if !strings.Contains(reasonText(got), i18n.T("go.health.running.login")) {
		t.Errorf("the current run's own refusal explains it; got %+v", got)
	}
}

// A running run has not ended, so nothing it printed can be the cause of its exit.
// Here the current run was refused a connection for a moment and then connected:
// saying "its last run stopped because it could not reach the provider's servers"
// would blame an exit that never happened. A running run's error is reported only as
// something it printed while running. The same lines in a run that ended keep the
// exit wording.
func TestARunningLoopsErrorIsNeverCalledTheCauseOfAnExit(t *testing.T) {
	now := time.Now()
	started := now.Add(-3 * time.Second)
	lines := []timedLine{
		{started.Add(100 * time.Millisecond), "error: dial tcp 10.0.0.1:443: connect: connection refused"},
		{started.Add(200 * time.Millisecond), "connected; sharing bandwidth"},
	}
	running := Deployed{Slug: "u", ContainerState: "running", Runtime: "docker", ContainerID: "c1",
		Run: &RunFacts{ContainerID: "c1", Status: "running", RestartCount: 2, StartedAt: started, FinishedAt: now.Add(-4 * time.Second), ReadAt: now}}
	got := Collect(context.Background(), &fakeWindowLogs{lines: lines}, fakeCatalog{}, []Deployed{running})["u"]
	text := reasonText(got)
	if strings.Contains(text, i18n.T("go.health.exit.network")) {
		t.Errorf("a run still running did not stop for any reason; got %q", text)
	}
	if !strings.Contains(text, i18n.T("go.health.running.network")) {
		t.Errorf("the running run's error must be reported as printed while running; got %q", text)
	}

	// The control: the same lines in the run that just ended explain its exit.
	ended := Deployed{Slug: "u", ContainerState: "running", Runtime: "docker", ContainerID: "c1",
		Run: &RunFacts{ContainerID: "c1", Status: "restarting", RestartCount: 2, StartedAt: started, FinishedAt: started.Add(time.Second), ReadAt: now}}
	got = Collect(context.Background(), &fakeWindowLogs{lines: lines}, fakeCatalog{}, []Deployed{ended})["u"]
	text = reasonText(got)
	if !strings.Contains(text, i18n.T("go.health.exit.network")) || strings.Contains(text, i18n.T("go.health.running.network")) {
		t.Errorf("the run that ended keeps the exit wording; got %q", text)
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

// Every cause has its written explanation for a run that ended and for the current
// run, no two alike, and no cause has none.
func TestEveryExitCauseHasItsOwnExplanation(t *testing.T) {
	seen := map[string]string{}
	for _, ended := range []bool{true, false} {
		for _, cause := range []ExitCause{ExitLogin, ExitRateLimited, ExitNetwork, ExitOther} {
			key := explanationKey(cause, ended)
			text := i18n.T(key)
			if key == "" || text == key {
				t.Errorf("%s (ended %v) has no written explanation: %q", cause, ended, key)
			}
			if other, dup := seen[text]; dup {
				t.Errorf("%s and %s share an explanation", key, other)
			}
			seen[text] = key
		}
		if explanationKey("", ended) != "" {
			t.Error("no cause, no explanation")
		}
	}
}
