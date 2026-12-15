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
// earning-not-checked with nothing wrong. The runtime's own restart count and the start
// of the current run say otherwise, and the reason is what the last run printed.
func TestCollectCallsARunningCrashLoopFailingWithItsLastError(t *testing.T) {
	now := time.Now()
	logs := &fakeRunLogs{lastRun: urnetworkRun}
	got := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{{
		Slug: "urnetwork", ContainerState: "running", Runtime: "docker",
		Restarts: 9, StartedAt: now.Add(-2 * time.Second),
	}})["urnetwork"]
	if got.State != StateFailing {
		t.Fatalf("a container restarted 9 times and up for 2 s must be failing, got %q (%s)", got.State, reasonText(got))
	}
	text := reasonText(got)
	if !strings.Contains(text, i18n.T("go.health.restarting")) {
		t.Errorf("the reason must say it keeps restarting, got %q", text)
	}
	if !strings.Contains(text, "panic: Invalid user or password. [recovered, repanicked]") {
		t.Errorf("the reason must carry the error the last run printed, got %q", text)
	}
	for _, frame := range []string{"errors.go", "(*Client).Error", "goroutine"} {
		if strings.Contains(text, frame) {
			t.Errorf("a stack frame is not an error line, got %q", text)
		}
	}
}

// The "restarting" state itself gets the last error too.
func TestCollectGivesARestartingContainerItsLastError(t *testing.T) {
	logs := &fakeRunLogs{lastRun: "level=error msg=\"429 Too Many Requests\"\n"}
	got := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{{
		Slug: "urnetwork", ContainerState: "restarting", Runtime: "docker", Restarts: 3,
	}})["urnetwork"]
	if got.State != StateFailing || !strings.Contains(reasonText(got), `level=error msg="429 Too Many Requests"`) {
		t.Errorf("got %+v", got)
	}
}

// The controls: a container that was restarted but has now stayed up past the window
// recovered, and one never restarted is judged as before. Neither costs a log read.
func TestCollectDoesNotCallARecoveredOrNeverRestartedContainerALoop(t *testing.T) {
	now := time.Now()
	logs := &fakeRunLogs{lastRun: urnetworkRun}
	got := Collect(context.Background(), logs, fakeCatalog{}, []Deployed{
		{Slug: "recovered", ContainerState: "running", Runtime: "docker", Restarts: 4, StartedAt: now.Add(-10 * time.Minute)},
		{Slug: "fresh", ContainerState: "running", Runtime: "docker", StartedAt: now.Add(-2 * time.Second)},
	})
	for _, slug := range []string{"recovered", "fresh"} {
		if got[slug].State != StateNotChecked {
			t.Errorf("%s: got %+v, want not-checked", slug, got[slug])
		}
	}
	if len(logs.runs) != 0 {
		t.Errorf("no loop, no last-run read; read %v", logs.runs)
	}
}

func TestLastErrorLinePicksTheLastErrorNotAFrame(t *testing.T) {
	cases := map[string]string{
		urnetworkRun: "panic: Invalid user or password. [recovered, repanicked]",
		"starting\nFATAL: could not open /data/key\nbye\n": "FATAL: could not open /data/key",
		"Error: first\nError: second\n":                    "Error: second",
		"all good\nshutting down\n":                        "",
		"":                                                 "",
	}
	for in, want := range cases {
		if got := lastErrorLine(in); got != want {
			t.Errorf("lastErrorLine(%q) = %q, want %q", in, got, want)
		}
	}
	long := "error: " + strings.Repeat("x", 1000)
	if got := lastErrorLine(long); len([]rune(got)) > maxErrorLineRunes+1 {
		t.Errorf("a long line must be cut, got %d runes", len([]rune(got)))
	}
}
