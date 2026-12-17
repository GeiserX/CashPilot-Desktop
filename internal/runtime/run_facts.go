package runtime

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// RunFacts is what the runtime says right now about the first copy of one managed
// service, which the container list's one-word state does not say: a container whose
// app exits at once is "running" for a second per restart. Nothing here is kept
// between reads; each read is the runtime's answer at that moment.
type RunFacts struct {
	Slug        string
	ContainerID string
	// Status is the runtime's word for it: "running", "restarting", "exited" and so
	// on. Docker says "restarting" between the runs of a container its restart policy
	// starts again; Podman's Docker-compatible API never does.
	Status string
	// RestartCount is how often the restart policy started it again after it stopped
	// on its own, as the runtime counts it (Docker and Podman both report it). A start
	// by hand sets it back to 0. Zero for a container that is not up, which is not
	// inspected.
	RestartCount int
	// StartedAt is when its current run (or, while restarting, its last one) began,
	// and FinishedAt when its last run ended; zero when unknown or never.
	StartedAt  time.Time
	FinishedAt time.Time
	// ReadAt is a time bound captured immediately before inspecting this container,
	// never earlier than StartedAt for the inspected run.
	ReadAt time.Time
}

// runFactsConcurrency bounds the inspects one read runs at once, so a hundred
// services cost a few round trips in flight, never a hundred.
const runFactsConcurrency = 4

// runFactsClient is the slice of the Docker client RunFacts needs.
type runFactsClient interface {
	inspectClient
	ContainerList(ctx context.Context, options client.ContainerListOptions) (client.ContainerListResult, error)
}

// RunFacts reads the run facts of the first copy of every managed service. It costs
// one container list, and one inspect per first copy that is up (running or
// restarting), never one per copy. A first copy whose inspect failed is left out, so
// the caller falls back to what it knew rather than reading zero restarts. A failed
// list fails the whole read.
func (p *DockerProvider) RunFacts(ctx context.Context) ([]RunFacts, error) {
	cli, err := dockerClient()
	if err != nil {
		return nil, err
	}
	defer cli.Close()
	return runFacts(ctx, cli)
}

func runFacts(ctx context.Context, cli runFactsClient) ([]RunFacts, error) {
	list, err := cli.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: make(client.Filters).Add("label", LabelManaged+"=true", LabelRuntime+"="+desktopRuntime),
	})
	if err != nil {
		return nil, err
	}
	// First copies only, chosen from the list's labels BEFORE any inspect: copies 2
	// and up, a proxied copy and its tunnel, and a container a deploy set aside are
	// not the container a deployment row names. Checked again here so a runtime that
	// ignores a filter cannot hand back someone else's container.
	var primaries []container.Summary
	for _, c := range list.Items {
		if !IsDesktopContainer(c.Labels) || c.Labels[LabelService] == "" || IsProxied(c.Labels) || instanceOf(c.Labels) != 1 {
			continue
		}
		name := strings.TrimPrefix(firstName(c.Names), "/")
		if _, setAside := setAsideBase(name, c.Labels); setAside {
			continue
		}
		primaries = append(primaries, c)
	}

	out := make([]*RunFacts, len(primaries))
	sem := make(chan struct{}, runFactsConcurrency)
	var wg sync.WaitGroup
	for i, c := range primaries {
		facts := &RunFacts{Slug: c.Labels[LabelService], ContainerID: c.ID, Status: string(c.State)}
		if c.State != container.StateRunning && c.State != container.StateRestarting {
			// Not up: it cannot be looping, and its state is all the list needs to say.
			out[i] = facts
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			for attempt := 0; attempt < 3; attempt++ {
				if ctx.Err() != nil {
					return
				}
				bound := time.Now()
				got, err := cli.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
				if err != nil || got.Container.State == nil {
					return // removed since the list, or unreadable now: unknown, not zero
				}
				st := got.Container.State
				started, hasStart := dockerTime(st.StartedAt)
				if hasStart && started.After(bound) && attempt < 2 {
					// The container started a new run between bound and inspect: retry so
					// ReadAt belongs to the inspected run without overshooting into a later one.
					// If this still holds on the final attempt (daemon clock ahead of host),
					// keep the inspected facts with ReadAt=bound so runWindow skips the unsafe
					// running-log window without dropping status or restart facts.
					continue
				}
				facts.Status = string(st.Status)
				facts.RestartCount = got.Container.RestartCount
				facts.ReadAt = bound
				if hasStart {
					facts.StartedAt = started
				}
				if t, ok := dockerTime(st.FinishedAt); ok {
					facts.FinishedAt = t
				}
				out[i] = facts
				return
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var read []RunFacts
	for _, f := range out {
		if f != nil {
			read = append(read, *f)
		}
	}
	return read, nil
}

// RunWindowLogs returns the last lines one container printed between since and
// until, both required: the caller names one run's window, so no earlier run's words
// can be judged as this one's (internal/health reads a crash loop's explanation this
// way). It reads by container ID, so a container a redeploy replaced meanwhile is
// never read in its place.
func (p *DockerProvider) RunWindowLogs(ctx context.Context, containerID string, since, until time.Time, lines int) (string, error) {
	cli, err := dockerClient()
	if err != nil {
		return "", err
	}
	defer cli.Close()
	return runWindowLogs(ctx, cli, containerID, since, until, lines)
}

type windowLogsClient interface {
	ContainerLogs(ctx context.Context, containerID string, options client.ContainerLogsOptions) (client.ContainerLogsResult, error)
}

func runWindowLogs(ctx context.Context, cli windowLogsClient, containerID string, since, until time.Time, lines int) (string, error) {
	if containerID == "" || since.IsZero() || until.IsZero() || until.Before(since) {
		return "", fmt.Errorf("no run window to read")
	}
	// Do not pass Tail to Docker alongside Until: Docker's json-file driver applies
	// Tail before filtering by Until, so lines written after Until can displace the
	// recorded run's error. Select the time window first and keep the last lines locally.
	reader, err := cli.ContainerLogs(ctx, containerID, client.ContainerLogsOptions{
		ShowStdout: true, ShowStderr: true,
		Since: since.UTC().Format(time.RFC3339Nano), Until: until.UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		return "", err
	}
	defer reader.Close()
	raw, err := io.ReadAll(io.LimitReader(reader, maxLogBytes))
	if err != nil {
		return "", err
	}
	return tailLogLines(stripDockerLogHeaders(raw), lines), nil
}

func tailLogLines(text string, lines int) string {
	if lines <= 0 || text == "" {
		return text
	}
	trimmed := strings.TrimSuffix(text, "\n")
	parts := strings.Split(trimmed, "\n")
	if len(parts) <= lines {
		return text
	}
	out := strings.Join(parts[len(parts)-lines:], "\n")
	if strings.HasSuffix(text, "\n") {
		out += "\n"
	}
	return out
}
