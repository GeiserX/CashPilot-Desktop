package runtime

import (
	"context"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/moby/moby/client"
)

// Bound is the Docker provider on one client: the steps of a service's
// removal, sent only on cli. The sweep's removal through the services gives
// it a session's client (OpenEngine), so every request of the removal rides
// the one connection the engine was checked on, the Background-context
// removal of a proxied copy's gate included. Its methods are the provider's
// own bodies, split off the client those build, and never build a client of
// their own (TestOneDockerConstructor).
type Bound struct {
	p           *DockerProvider
	cli         *client.Client
	engineLabel string
}

// On is p bound to cli. It shares p's LAN fence and its replacement locks,
// so a deploy and a bound removal of one container still wait for each
// other.
func (p *DockerProvider) On(cli *client.Client) Bound {
	return Bound{p: p, cli: cli, engineLabel: engineLabelFor(cli)}
}

// OpenBound opens one client on the currently resolved engine and returns a
// Bound handle tied to that connection, plus its close function.
func (p *DockerProvider) OpenBound() (Bound, func(), error) {
	cli, err := dockerClient()
	if err != nil {
		return Bound{}, nil, err
	}
	return p.On(cli), func() { _ = cli.Close() }, nil
}

// EngineLabel identifies the container engine this Bound handle is connected to.
func (b Bound) EngineLabel() string { return b.engineLabel }

// VolumesOnComputer checks which of names exist on the bound engine connection.
func (b Bound) VolumesOnComputer(ctx context.Context, names []string) ([]string, error) {
	return volumesOnComputerWith(ctx, b.cli, names)
}

// ContainerCLI returns "docker", "podman", or "" for the bound engine connection.
func (b Bound) ContainerCLI(ctx context.Context) string {
	return containerCLIWith(ctx, b.cli)
}

// PlanRemoval is DockerProvider.PlanRemoval on the bound client.
func (b Bound) PlanRemoval(ctx context.Context, slug string, critical map[string]string) (RemovalPlan, error) {
	return b.p.planRemovalWith(ctx, b.cli, slug, critical)
}

// Remove is DockerProvider.Remove on the bound client.
func (b Bound) Remove(ctx context.Context, h slughold.HeldSlug, slug string, opts RemoveOptions) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	defer b.p.recountOn(ctx, b.cli)
	return b.p.removeWith(ctx, b.cli, slug, opts)
}

// Copies is DockerProvider.Copies on the bound client.
func (b Bound) Copies(ctx context.Context, slug string) ([]int, error) {
	return copiesWith(ctx, b.cli, slug)
}

// RemoveCopy is DockerProvider.RemoveCopy on the bound client.
func (b Bound) RemoveCopy(ctx context.Context, h slughold.HeldSlug, slug string, n, stopTimeoutSeconds int, volumes []string) error {
	if err := slughold.Verify(h, slug); err != nil {
		return err
	}
	defer b.p.recountOn(ctx, b.cli)
	return b.p.removeCopyWith(ctx, b.cli, slug, n, stopTimeoutSeconds, volumes)
}

// RemoveAllProxied is DockerProvider.RemoveAllProxied on the bound client.
func (b Bound) RemoveAllProxied(ctx context.Context, h slughold.HeldSlug, slug string) ([]string, error) {
	if err := slughold.Verify(h, slug); err != nil {
		return nil, err
	}
	return removeAllProxied(ctx, liveTunnelDocker{cli: b.cli, fence: &b.p.fence}, slug)
}
