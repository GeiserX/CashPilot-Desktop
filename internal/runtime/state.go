package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/statebackup"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

const (
	stateReadTimeout        = 2 * time.Minute
	stateCleanupTimeout     = 15 * time.Second
	statePollInterval       = 100 * time.Millisecond
	stateFingerprintTimeout = 5 * time.Second
)

// StateProvider is a runtime that can fingerprint and read a service's
// irreplaceable state. Only Docker can: the native runtime keeps no volumes the
// catalog marks critical.
type StateProvider interface {
	// StateFingerprint is statebackup.Fingerprint for the service's container.
	StateFingerprint(ctx context.Context, slug string, targets []string) (string, error)
	// ReadState returns Docker's archive of each target, one after another, the
	// targets read, and the fingerprint of the container the archive came from
	// ("" when it could not be told). The container is paused while it reads.
	ReadState(ctx context.Context, slug string, targets []string, limit int64) (payload []byte, read []string, stateID string, err error)
}

// stateClient is the part of the Docker client the state reads need, so a test can
// stand in for the daemon.
type stateClient interface {
	inspectClient
	VolumeInspect(ctx context.Context, volumeID string, options client.VolumeInspectOptions) (client.VolumeInspectResult, error)
	ContainerPause(ctx context.Context, containerID string, options client.ContainerPauseOptions) (client.ContainerPauseResult, error)
	ContainerUnpause(ctx context.Context, containerID string, options client.ContainerUnpauseOptions) (client.ContainerUnpauseResult, error)
	CopyFromContainer(ctx context.Context, containerID string, options client.CopyFromContainerOptions) (client.CopyFromContainerResult, error)
}

func (p *DockerProvider) StateFingerprint(ctx context.Context, slug string, targets []string) (string, error) {
	cli, err := dockerClient()
	if err != nil {
		return "", err
	}
	defer cli.Close()
	return stateFingerprint(ctx, cli, containerName(slug), targets)
}

func (p *DockerProvider) ReadState(ctx context.Context, slug string, targets []string, limit int64) ([]byte, []string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, stateReadTimeout)
	defer cancel()
	name := containerName(slug)
	lock := p.replacementLock(name)
	if err := lockForStateRead(ctx, lock); err != nil {
		return nil, nil, "", err
	}
	defer lock.Unlock()
	cli, err := dockerClient()
	if err != nil {
		return nil, nil, "", err
	}
	defer cli.Close()
	return readState(ctx, cli, slug, name, targets, limit)
}

// A replacement can wait on Docker longer than this read's caller can wait.
func lockForStateRead(ctx context.Context, lock *sync.Mutex) error {
	ticker := time.NewTicker(statePollInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if lock.TryLock() {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return ctx.Err()
}

func stateFingerprint(ctx context.Context, cli stateClient, name string, targets []string) (string, error) {
	if len(targets) == 0 {
		return "", nil
	}
	inspect, err := cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil {
		return "", err
	}
	return containerFingerprint(ctx, cli, inspect.Container, targets)
}

// containerFingerprint is statebackup.Fingerprint for one inspected container.
func containerFingerprint(ctx context.Context, cli stateClient, ctr container.InspectResponse, targets []string) (string, error) {
	mounts := map[string]statebackup.MountFact{}
	for _, m := range ctr.Mounts {
		mounts[normaliseMountTarget(m.Destination)] = statebackup.MountFact{
			Mounted: true, Type: string(m.Type), Name: m.Name, Source: m.Source,
		}
	}
	facts := map[string]statebackup.MountFact{}
	for _, t := range targets {
		t = normaliseMountTarget(t)
		f := mounts[t]
		if f.Mounted && f.Type == string(mount.TypeVolume) {
			vol, err := cli.VolumeInspect(ctx, f.Name, client.VolumeInspectOptions{})
			if err != nil {
				// Unknown, not a change: the caller falls back to the time limit.
				return "", err
			}
			f.Created = vol.Volume.CreatedAt
		}
		facts[t] = f
	}
	return statebackup.Fingerprint(facts, ctr.ID), nil
}

// readState reads only the given targets, never the whole container, with the
// container paused if it was running. A keystore copied while it is being written
// makes a backup that opens fine and restores a corrupt node, and that only shows
// on the day it is needed. Pause rather than stop, so a node keeps its uptime.
func readState(ctx context.Context, cli stateClient, slug, name string, targets []string, limit int64) (payload []byte, read []string, stateID string, err error) {
	if len(targets) == 0 {
		return nil, nil, "", errors.New(i18n.T("go.runtime.state.noCritical", "slug", slug))
	}
	ctx, cancel := context.WithTimeout(ctx, stateReadTimeout)
	defer cancel()
	inspect, err := cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil {
		return nil, nil, "", err
	}
	ctr := inspect.Container
	if err := desktopOwned(name, ctr); err != nil {
		return nil, nil, "", err
	}
	// Fingerprint this container, the one every pause and copy below names by ID,
	// so an export confirms the state its archive holds even when the name points
	// at another container before or after the read. A volume cannot be removed
	// while a container mounts it, so a copy from ctr.ID reads the volume
	// inspected here. Unknown is "", never an error: the read still goes ahead.
	stateID = readStateID(ctx, cli, ctr, targets)
	running := ctr.State != nil && ctr.State.Running && !ctr.State.Paused
	if running {
		_, pauseErr := cli.ContainerPause(ctx, ctr.ID, client.ContainerPauseOptions{})
		defer func() {
			if cleanupErr := unpauseAfterStateRead(ctx, cli, ctr.ID, pauseErr); cleanupErr != nil {
				log.Printf("CRITICAL: %s may still be paused (backup cleanup failed: %v); check: docker unpause %s", name, cleanupErr, name)
				payload, read, stateID = nil, nil, ""
				if err != nil {
					err = errors.Join(err, fmt.Errorf("docker unpause %s: %w", name, cleanupErr))
				} else {
					err = wrapText(i18n.T("go.runtime.state.unpauseFailed", "name", name, "error", cleanupErr), cleanupErr)
				}
			}
		}()
		if pauseErr != nil {
			return nil, nil, "", fmt.Errorf("%s: %w", i18n.T("go.runtime.state.pauseFailed", "name", name), pauseErr)
		}
	}

	sorted := make([]string, 0, len(targets))
	for _, t := range targets {
		sorted = append(sorted, normaliseMountTarget(t))
	}
	sort.Strings(sorted)
	var out []byte
	for _, target := range sorted {
		res, err := cli.CopyFromContainer(ctx, ctr.ID, client.CopyFromContainerOptions{SourcePath: target})
		if err != nil {
			return nil, nil, "", fmt.Errorf("%s: %w", i18n.T("go.runtime.state.readFailed", "target", target), err)
		}
		chunk, err := io.ReadAll(io.LimitReader(res.Content, limit-int64(len(out))+1))
		_ = res.Content.Close()
		if err != nil {
			return nil, nil, "", fmt.Errorf("%s: %w", i18n.T("go.runtime.state.readFailed", "target", target), err)
		}
		out = append(out, chunk...)
		if int64(len(out)) > limit {
			return nil, nil, "", errors.New(i18n.T("go.runtime.state.tooLarge", "slug", slug, "mb", limit>>20, "target", target))
		}
		read = append(read, target)
	}
	return out, read, stateID, nil
}

func readStateID(ctx context.Context, cli stateClient, ctr container.InspectResponse, targets []string) string {
	probe, cancel := context.WithTimeout(ctx, stateFingerprintTimeout)
	defer cancel()
	id, err := containerFingerprint(probe, cli, ctr, targets)
	if err != nil {
		return ""
	}
	return id
}

func unpauseAfterStateRead(ctx context.Context, cli stateClient, id string, pauseErr error) error {
	// The pause may have reached Docker before the connection failed. Inspect
	// that same container to avoid leaving it paused or acting on a replacement.
	if cerrdefs.IsNotFound(pauseErr) || cerrdefs.IsConflict(pauseErr) {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	if pauseErr != nil {
		paused, err := waitForStatePause(ctx, cli, id)
		if err != nil || !paused {
			return err
		}
	}
	cleanup, cancel := context.WithTimeout(ctx, stateCleanupTimeout)
	defer cancel()
	_, err := cli.ContainerUnpause(cleanup, id, client.ContainerUnpauseOptions{})
	return err
}

// Docker can finish a pause after the client has lost the response. An early
// inspect that still sees a running container cannot settle that outcome.
func waitForStatePause(ctx context.Context, cli stateClient, id string) (bool, error) {
	probe, cancel := context.WithTimeout(ctx, stateCleanupTimeout)
	defer cancel()
	ticker := time.NewTicker(statePollInterval)
	defer ticker.Stop()
	for probe.Err() == nil {
		got, err := cli.ContainerInspect(probe, id, client.ContainerInspectOptions{})
		if cerrdefs.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if got.Container.State != nil && got.Container.State.Paused {
			return true, nil
		}
		select {
		case <-probe.Done():
		case <-ticker.C:
		}
	}
	return false, probe.Err()
}

// ErrNoStateRuntime is returned when the service runs somewhere that cannot read
// container state.
var ErrNoStateRuntime = errors.New("this service's runtime cannot export its state")
