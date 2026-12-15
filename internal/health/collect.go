package health

import (
	"context"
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
	// restart watch last read about the runs of the service's first copy; nil when
	// it has read nothing. Run counts only while its ContainerID is this one: facts
	// about a container a redeploy replaced say nothing about the new one.
	ContainerID string
	Run         *RunFacts
}

// RunFacts is what the restart watch (internal/services runtime_restarts.go) read
// about a container's runs: the runtime's word for it at that read, when its current
// run began (zero when unknown), and when the watch saw each restart the runtime made
// on its own, oldest first.
type RunFacts struct {
	ContainerID string
	Status      string
	StartedAt   time.Time
	Restarts    []time.Time
}

// crashLoopWindow is how long a restarted container must stay up before it counts as
// recovered: until then a restart policy at work and a container that exits at once
// look the same. The same two minutes as the runtime's refusedRunProvenAfter.
const crashLoopWindow = 2 * time.Minute

// loopWindow and minLoopRestarts: a loop is at least two restarts in ten minutes. One
// restart is a hiccup a container recovers from; Docker's own back-off waits up to a
// minute between the starts of a container that keeps exiting, so a real loop makes
// ten in that time.
const (
	loopWindow      = 10 * time.Minute
	minLoopRestarts = 2
)

// Looping says the runtime keeps starting dep's container again: it says
// "restarting" now, or the watch saw it restarted at least minLoopRestarts times in
// loopWindow and its current run is younger than crashLoopWindow. A time in the
// future (a clock that moved) proves nothing and counts as no evidence.
func Looping(dep Deployed, now time.Time) bool {
	if dep.ContainerState == containerRestarting {
		return true
	}
	run := dep.Run
	if dep.ContainerState != containerRunning || run == nil || run.ContainerID == "" || run.ContainerID != dep.ContainerID {
		return false
	}
	if run.Status == containerRestarting {
		return true
	}
	if run.Status != containerRunning || run.StartedAt.IsZero() {
		return false
	}
	if up := now.Sub(run.StartedAt); up < 0 || up >= crashLoopWindow {
		return false
	}
	recent := 0
	for _, at := range run.Restarts {
		if ago := now.Sub(at); ago >= 0 && ago < loopWindow {
			recent++
		}
	}
	return recent >= minLoopRestarts
}

// lastErrorLines is how much of the last run's log is searched for its last error: a
// Go panic prints its message above a stack trace of a few dozen lines.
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
	if len(deployed) == 0 {
		return nil
	}
	// Wall time, as the owner's Stop is recorded, taken before any state below is
	// read: a Stop after it wins over a restart a windowed check asks for.
	listedAt := time.Now()
	inputs := make([]Input, 0, len(deployed))
	for _, dep := range deployed {
		if dep.Slug == "" {
			continue
		}
		in := Input{
			Slug:           dep.Slug,
			ContainerState: dep.ContainerState,
			Native:         dep.Runtime == NativeRuntime,
		}
		in.Looping = Looping(dep, listedAt)
		if services != nil && !in.Native {
			if svc, ok := services.Get(dep.Slug); ok {
				in.Signals = svc.Docker.HealthSignals
			}
		}
		inputs = append(inputs, in)
	}

	reader, canWindow := logs.(WindowReader)
	runs, canRun := logs.(RunLogReader)
	var wg sync.WaitGroup
	for i := range inputs {
		in := &inputs[i]
		windowed, _ := windowedOnly(in.Signals)
		if len(windowed) > 0 {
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
		if canRun && !in.Native && in.Looping {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if out, ok := readLogs(ctx, runs.LastRunLogs, in.Slug, lastErrorLines); ok {
					in.LastExit = classifyExit(out)
				}
			}()
		}
		if len(in.Signals) == 0 || logs == nil || !isUp(in.ContainerState) {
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
