package health

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
)

// LogReader reads a deployed service's recent log tail. It is the one-method slice of
// the services manager this package needs, so the collection can be tested without a
// container runtime.
type LogReader interface {
	Logs(ctx context.Context, slug string, lines int) (string, error)
}

// RunLogReader reads the log of a service's last finished run only, or "" when it has
// none worth judging (see runtime.DockerProvider.LastRunLogs). A refusal is judged
// only through it: a plain tail can hold an earlier run's refusal after the account
// came back, and calling that run disabled hides Start until the service is removed.
type RunLogReader interface {
	LastRunLogs(ctx context.Context, slug string, lines int) (string, error)
}

// ServiceLookup finds a catalog entry by slug: *catalog.Catalog, narrowed.
type ServiceLookup interface {
	Get(slug string) (catalog.Service, bool)
}

// NativeRuntime is the runtime kind for a service supervised as a process on the
// user's own machine (internal/runtime.NativeRuntimeKind). It is repeated here rather
// than imported so this package stays a leaf with no runtime dependency.
const NativeRuntime = "native"

// Deployed is one deployed service as the caller sees it, before any judgement.
type Deployed struct {
	Slug string
	// ContainerState is the runtime's word for it; empty means it could not be asked.
	ContainerState string
	// Runtime is which backend is running it: "docker", "podman" or NativeRuntime.
	Runtime string
	// ContainerID is the container the deployment row names, and Run what the
	// runtime says right now about the service's first copy (nil when it could not be
	// read). Run counts only while its ContainerID is this one: facts about another
	// container say nothing about the one the row names.
	ContainerID string
	Run         *RunFacts
}

// RunFacts is what the runtime says right now about a service's first copy
// (internal/services Manager.RunFacts): its word for the container, how often its
// restart policy started it again, when its current (or, while restarting, its last)
// run began and its last run ended, and when this was read. It is one read, never a
// history kept here.
type RunFacts struct {
	ContainerID  string
	Status       string
	RestartCount int
	StartedAt    time.Time
	FinishedAt   time.Time
	ReadAt       time.Time
}

// crashLoopWindow is how long a restarted container must stay up before it counts as
// recovered: until then a restart policy at work and a container that exits at once
// look the same. The same two minutes as the runtime's refusedRunProvenAfter. A start
// up to this far in the future also counts as young: the runtime's clock (a Linux VM
// on macOS and Windows) can run a little ahead of this one.
const crashLoopWindow = 2 * time.Minute

// minLoopRestarts is how many restarts the runtime must have made before a young run
// counts as a loop: one restart is a hiccup a container recovers from.
const minLoopRestarts = 2

// current returns the runtime's facts when they are about the container the row
// names, else nil.
func (dep Deployed) current() *RunFacts {
	if dep.Run == nil || !SameContainer(dep.Run.ContainerID, dep.ContainerID) {
		return nil
	}
	return dep.Run
}

// SameContainer says a and b name one container: equal, or one the short form of
// the other (Docker's 12-character IDs).
func SameContainer(a, b string) bool {
	if len(a) < 12 || len(b) < 12 {
		return a != "" && a == b
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// Looping says the runtime keeps starting dep's container again. It is a pure
// function of what the runtime says right now about the container the row names:
// its restart policy started it again at least minLoopRestarts times, and it is
// either "restarting" or running a run younger than crashLoopWindow. Docker and
// Podman both report the restart count and the run's start, so the rule holds on
// Podman, whose API never says "restarting". Nothing is counted here, so nothing can
// be counted twice, and a deployment row's older word never decides it.
func Looping(dep Deployed, now time.Time) bool {
	run := dep.current()
	if run == nil || run.RestartCount < minLoopRestarts {
		return false
	}
	switch run.Status {
	case containerRestarting:
		return true
	case containerRunning:
		if run.StartedAt.IsZero() {
			return false
		}
		up := now.Sub(run.StartedAt)
		return up > -crashLoopWindow && up < crashLoopWindow
	}
	return false
}

// runWindow is the one run whose log may explain a loop: while restarting, the run
// that just ended (from its start to its end); while running, the current run so far.
// The run before a running one cannot be told apart from earlier runs (the runtime
// keeps only the current start), so it is never read, and false means no window.
func runWindow(run RunFacts, now time.Time) (since, until time.Time, ok bool) {
	if run.StartedAt.IsZero() {
		return time.Time{}, time.Time{}, false
	}
	switch run.Status {
	case containerRestarting:
		if run.FinishedAt.IsZero() || run.FinishedAt.Before(run.StartedAt) {
			return time.Time{}, time.Time{}, false
		}
		return run.StartedAt, run.FinishedAt, true
	case containerRunning:
		until = run.ReadAt
		if until.IsZero() {
			until = now
		}
		if until.Before(run.StartedAt) {
			return time.Time{}, time.Time{}, false
		}
		return run.StartedAt, until, true
	}
	return time.Time{}, time.Time{}, false
}

// RunWindowReader reads what one container printed between two times: one run's log,
// never a tail that may hold an earlier run's words.
type RunWindowReader interface {
	RunWindowLogs(ctx context.Context, slug, containerID string, since, until time.Time, lines int) (string, error)
}

// lastErrorLines is how much of one run's log is searched for its last error: a Go
// panic prints its message above a stack trace of a few dozen lines.
const lastErrorLines = 200

// logLines is how much log tail to match against. Enough to catch a signal that
// repeats (the ones in the catalog were all seen repeating for hours or days), small
// enough that reading it is not noticeable.
const logLines = 200

// logTimeout bounds one log read. The verdict is a nice-to-have on a dashboard
// refresh, so a wedged container runtime must cost a missing badge, never a frozen
// window.
const logTimeout = 3 * time.Second

// Collect returns the producer verdict for every deployed service, keyed by slug.
//
// Logs are read ONLY for a service whose catalog entry declares signals to match them
// against, and only while its container is up, except the last run's log of a
// container whose entry declares an account_disabled signal, read through a
// RunLogReader — reading a log tail nobody has a
// pattern for would be a container-runtime round trip per service per refresh, spent
// to learn nothing. A natively supervised process is skipped for a second reason: the
// catalog's signals sit under its docker: stanza and explain themselves in terms of a
// container, so matching them there produces advice the user cannot act on.
//
// The log reads run at the same time, each under its own logTimeout, so the whole
// collection costs one timeout at most rather than one per service: ten deployed
// services on a wedged runtime used to hold a dashboard refresh for thirty seconds.
func Collect(ctx context.Context, logs LogReader, services ServiceLookup, deployed []Deployed) map[string]Report {
	return collectReports(ctx, logs, services, deployed, false)
}

// Loops is, for each service whose first copy is looping now, what its loop's reasons
// would say explains it (Report.Why, "" for nothing yet), worked out as Collect works
// it out but only for the looping services, and with only the reads that explain a
// loop: the last run's refusal and the one run's error. It reads no other service's
// logs and runs no windowed check, so the restart watch can ask it every pass and
// compare it with what the window last drew (LoopsOf).
func Loops(ctx context.Context, logs LogReader, services ServiceLookup, deployed []Deployed) map[string]string {
	return LoopsOf(collectReports(ctx, logs, services, deployed, true))
}

// LoopsOf is the loops a set of verdicts shows, in the form Loops returns.
func LoopsOf(reports map[string]Report) map[string]string {
	out := map[string]string{}
	for slug, r := range reports {
		if r.Looping {
			out[slug] = r.Why
		}
	}
	return out
}

// collectReports is Collect, or with loopsOnly the part of it Loops needs.
func collectReports(ctx context.Context, logs LogReader, services ServiceLookup, deployed []Deployed, loopsOnly bool) map[string]Report {
	if len(deployed) == 0 {
		return nil
	}
	// Wall time, as the owner's Stop is recorded, taken before any state below is
	// read: a Stop after it wins over a restart a windowed check asks for.
	listedAt := time.Now()
	inputs := make([]Input, 0, len(deployed))
	// facts[i] is the runtime's word now about inputs[i]'s container, or nil.
	facts := make([]*RunFacts, 0, len(deployed))
	for _, dep := range deployed {
		if dep.Slug == "" {
			continue
		}
		in := Input{
			Slug:           dep.Slug,
			ContainerState: dep.ContainerState,
			Native:         dep.Runtime == NativeRuntime,
		}
		run := dep.current()
		if run != nil {
			// The runtime's word now beats the row's, which a refresh wrote earlier.
			in.ContainerState, in.RunKnown = run.Status, true
			in.Looping = Looping(dep, listedAt)
		}
		if loopsOnly && !in.Looping {
			continue
		}
		if services != nil && !in.Native {
			if svc, ok := services.Get(dep.Slug); ok {
				in.Signals = svc.Docker.HealthSignals
			}
		}
		inputs = append(inputs, in)
		facts = append(facts, run)
	}

	reader, canWindow := logs.(WindowReader)
	runs, canRun := logs.(RunLogReader)
	windowRuns, canWindowRun := logs.(RunWindowReader)
	var wg sync.WaitGroup
	for i := range inputs {
		in := &inputs[i]
		windowed, _ := windowedOnly(in.Signals)
		if len(windowed) > 0 && !loopsOnly {
			if !isUp(in.ContainerState) {
				windows.forget(in.Slug)
			} else if canWindow {
				in.WindowHits = windows.hits(reader, in.Slug, windowed, listedAt)
			}
		}
		if canRun && !in.Native && declaresRefusal(in.Signals) && mayBeRefused(in.ContainerState) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if out, ok := readLogs(ctx, runs.LastRunLogs, in.Slug, refusalLines); ok {
					in.Refusal = MatchRefusal(out, in.Signals)
				}
			}()
		}
		if run := facts[i]; canWindowRun && !in.Native && in.Looping && run != nil {
			if since, until, ok := runWindow(*run, listedAt); ok {
				id := run.ContainerID
				read := func(ctx context.Context, slug string, lines int) (string, error) {
					return windowRuns.RunWindowLogs(ctx, slug, id, since, until, lines)
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					if out, ok := readLogs(ctx, read, in.Slug, lastErrorLines); ok {
						in.LastExit, in.LastRunEnded = classifyExit(out), run.Status == containerRestarting
					}
				}()
			}
		}
		if loopsOnly || len(in.Signals) == 0 || logs == nil || !isUp(in.ContainerState) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			in.Logs, in.LogsRead = readLogs(ctx, logs.Logs, in.Slug, logLines)
		}()
	}
	wg.Wait()

	out := make(map[string]Report, len(inputs))
	for _, in := range inputs {
		out[in.Slug] = Assess(in)
	}
	return out
}

// refusalLines is how much of the last run's log is read to find a refusal: its last
// words, which is where a client says the provider refused it.
const refusalLines = 20

// mayBeRefused reports whether the container is in a state the last-run read judges:
// stopped, restarting, or running (the reader itself answers nothing for a copy up
// long enough to count as accepted).
func mayBeRefused(state string) bool {
	return state == containerRunning || state == containerRestarting || state == "exited" || state == "dead"
}

// isUp reports whether the container is in a state whose logs are worth reading.
func isUp(state string) bool {
	return state == containerRunning || state == containerRestarting
}

// readLogs returns the log tail and whether the read succeeded. A failure is reported
// as "not read" rather than as empty logs, so the verdict can say we could not look
// instead of implying we looked and found nothing.
func readLogs(ctx context.Context, read func(context.Context, string, int) (string, error), slug string, lines int) (string, bool) {
	if ctx == nil {
		// The app's context is nil until Startup has run, and a dashboard refresh
		// that raced it used to panic here rather than simply skip the log read.
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, logTimeout)
	defer cancel()
	out, err := read(ctx, slug, lines)
	if err != nil {
		return "", false
	}
	return out, true
}
