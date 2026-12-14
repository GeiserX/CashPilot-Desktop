package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// listOnlyFence answers the two calls startWaiting makes; any other call of
// fenceAPI is a bug and panics on the nil interface.
type listOnlyFence struct {
	fenceAPI
	items   []container.Summary
	listErr error
	started []string
}

func (f *listOnlyFence) ContainerList(context.Context, client.ContainerListOptions) (client.ContainerListResult, error) {
	return client.ContainerListResult{Items: f.items}, f.listErr
}

func (f *listOnlyFence) ContainerStart(_ context.Context, id string, _ client.ContainerStartOptions) (client.ContainerStartResult, error) {
	f.started = append(f.started, id)
	return client.ContainerStartResult{}, nil
}

func gatedSummary() container.Summary {
	c := container.Summary{
		ID: "myst", Names: []string{"/cashpilot-mysterium"}, State: container.StateExited,
		Labels: map[string]string{LabelManaged: "true", LabelService: "mysterium", LabelFenceGated: "true"},
	}
	c.HostConfig.NetworkMode = FenceNetwork
	c.NetworkSettings = &container.NetworkSettingsSummary{Networks: map[string]*network.EndpointSettings{FenceNetwork: {NetworkID: "fencenet"}}}
	return c
}

// startWaiting reads the stop record and the node again under the lock, and
// starts the node only if it still waits for the fence.
func TestStartWaitingRereadsUnderTheLock(t *testing.T) {
	p := NewDockerProvider()
	stoppedFile := filepath.Join(t.TempDir(), "stopped")
	p.SetGatedStoppedFile(stoppedFile)
	f := &p.fence
	h, release, err := f.slugs.get().TryLock("mysterium")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx := context.Background()

	cli := &listOnlyFence{}
	if err := f.startWaiting(ctx, h, cli, "mysterium", "myst"); !errors.Is(err, errNotWaiting) {
		t.Fatalf("a node that is gone = %v", err)
	}
	cli.listErr = errors.New("daemon down")
	if err := f.startWaiting(ctx, h, cli, "mysterium", "myst"); err == nil || errors.Is(err, errNotWaiting) {
		t.Fatalf("a failed list = %v, want its error", err)
	}
	cli.listErr = nil
	cli.items = []container.Summary{gatedSummary()}
	if err := os.WriteFile(stoppedFile, []byte("cashpilot-mysterium\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.startWaiting(ctx, h, cli, "mysterium", "myst"); !errors.Is(err, errNotWaiting) {
		t.Fatalf("a node the user stopped = %v", err)
	}
	if err := os.Remove(stoppedFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stoppedFile, 0o700); err != nil { // a stop record that cannot be read
		t.Fatal(err)
	}
	if err := f.startWaiting(ctx, h, cli, "mysterium", "myst"); err == nil || errors.Is(err, errNotWaiting) {
		t.Fatalf("an unreadable stop record = %v, want its error", err)
	}
	if len(cli.started) != 0 {
		t.Fatalf("started %v", cli.started)
	}
	if err := os.Remove(stoppedFile); err != nil {
		t.Fatal(err)
	}
	if err := f.startWaiting(ctx, h, cli, "mysterium", "myst"); err != nil || len(cli.started) != 1 {
		t.Fatalf("a node that waits = %v, started %v", err, cli.started)
	}
}
