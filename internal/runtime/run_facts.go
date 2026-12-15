package runtime

import (
	"context"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// RunFacts is what the runtime remembers about the runs of one managed container,
// which the container list's one-word state does not say: a container whose app
// exits at once is "running" for a second per restart.
type RunFacts struct {
	Slug        string
	ContainerID string
	// Instance is which copy of its service it is: 1 for the first.
	Instance int
	// Status is the runtime's word for it: "running" or "restarting".
	Status string
	// Created is when the container was made.
	Created time.Time
	// RestartCount is how often the restart policy started it again after it
	// stopped on its own. A start by hand sets it back to 0.
	RestartCount int
	// StartedAt is when its current (or, while restarting, its last) run began, and
	// FinishedAt when its last run ended; zero when it never happened.
	StartedAt  time.Time
	FinishedAt time.Time
	// ExitCode is how its last run ended. Docker sets it back to 0 when a run
	// begins (moby daemon/container/state.go setRunning), so it says something only
	// while Status is "restarting": then it is the code of the run that just ended.
	ExitCode int
}

// runFactsClient is the slice of the Docker client RunFacts needs.
type runFactsClient interface {
	inspectClient
	ContainerList(ctx context.Context, options client.ContainerListOptions) (client.ContainerListResult, error)
}

// RunFacts reads the run facts of every managed earner that is up (running or
// restarting). It costs one container list and one inspect per such container, no
// stats. A container the list returned but whose inspect failed is left out, never
// reported with zeros: the caller keeps what it knew of it, since a count of 0 read
// from a failed inspect would make the next good read look like ten new restarts.
// A failed list fails the whole read.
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
	var out []RunFacts
	for _, c := range list.Items {
		// Checked again so a runtime that ignores a filter cannot hand back someone
		// else's container. A proxied copy and its tunnel have policy "no" and a
		// guard of their own; a container a deploy set aside is not the service.
		if (c.State != container.StateRunning && c.State != container.StateRestarting) ||
			!IsDesktopContainer(c.Labels) || c.Labels[LabelService] == "" || IsProxied(c.Labels) {
			continue
		}
		name := strings.TrimPrefix(firstName(c.Names), "/")
		if _, setAside := setAsideBase(name, c.Labels); setAside || strings.HasSuffix(name, setAsideSuffix) {
			continue
		}
		got, err := cli.ContainerInspect(ctx, c.ID, client.ContainerInspectOptions{})
		if err != nil {
			if cerrdefs.IsNotFound(err) || ctx.Err() == nil {
				continue // removed since the list, or unreadable now: unknown, not zero
			}
			return nil, ctx.Err()
		}
		st := got.Container.State
		if st == nil {
			continue
		}
		facts := RunFacts{
			Slug:         c.Labels[LabelService],
			ContainerID:  c.ID,
			Instance:     instanceOf(c.Labels),
			Status:       string(st.Status),
			RestartCount: got.Container.RestartCount,
			ExitCode:     st.ExitCode,
		}
		if c.Created > 0 {
			facts.Created = time.Unix(c.Created, 0)
		}
		if t, ok := dockerTime(st.StartedAt); ok {
			facts.StartedAt = t
		}
		if t, ok := dockerTime(st.FinishedAt); ok {
			facts.FinishedAt = t
		}
		out = append(out, facts)
	}
	return out, nil
}
