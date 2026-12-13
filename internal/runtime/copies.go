package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

// LabelInstance says which copy of a service a container is, when the service runs
// more than once on this machine. The first copy has no such label and keeps the name
// it always had (cashpilot-<slug>); copy N is cashpilot-<slug>-N and carries "N". The
// web worker uses the same label, so either side can read the other's containers.
const LabelInstance = "cashpilot.instance"

// CopyProvider is a runtime that can run copies 2..N of a service next to the first.
// Only Docker has them: a copy is another container from the same image, and the
// native runtime runs one process per service. The first copy is still driven
// through Provider, exactly as before, so a single-copy service never touches this.
type CopyProvider interface {
	// Copies lists the copy numbers above 1 that exist for slug, in order.
	Copies(ctx context.Context, slug string) ([]int, error)
	StopCopy(ctx context.Context, slug string, n, stopTimeoutSeconds int) error
	StartCopy(ctx context.Context, slug string, n int) error
	LogsCopy(ctx context.Context, slug string, n, lines int) (string, error)
	// RemoveCopy removes copy n and, of the volumes, only those named in volumes that
	// copy n itself mounts: a volume_per_copy entry's own <name>-n
	// (catalog.OwnCopyVolumes). Copies of other entries have no volumes, and nil
	// keeps every volume.
	RemoveCopy(ctx context.Context, slug string, n, stopTimeoutSeconds int, volumes []string) error
}

// copyName is the container name of copy n of slug: the first copy's name for n <= 1.
func copyName(slug string, n int) string {
	if n <= 1 {
		return containerName(slug)
	}
	return fmt.Sprintf("%s-%d", containerName(slug), n)
}

// instanceOf reads which copy a container is from its labels; 1 when unlabelled.
func instanceOf(labels map[string]string) int {
	n, err := strconv.Atoi(labels[LabelInstance])
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// copyEnv gives copy n its own device names. The env values the catalog derives from
// {hostname} are the names a provider counts devices by, so two copies under one name
// would be one device; copy n gets "-n" on each of them (cashpilot-box-2). Nothing
// else differs between copies, except the per_device ids: copy n gets its own value
// of each (renameDeviceIDs), or it is refused, since one id is one device.
func copyEnv(svc catalog.Service, env map[string]string, n int) (map[string]string, error) {
	if n <= 1 {
		return env, nil
	}
	for _, item := range svc.Docker.Env {
		if strings.Contains(item.Default, "{hostname}") && env[item.Key] != "" {
			env[item.Key] = fmt.Sprintf("%s-%d", env[item.Key], n)
		}
	}
	if err := renameDeviceIDs(svc, env, fmt.Sprint(n)); err != nil {
		return nil, err
	}
	return env, nil
}

// managedCopy returns the name of copy n of slug after checking the container really
// is that copy: managed by CashPilot, of this service, with this copy number. A
// container that only happens to have the name is refused like a missing one.
func managedCopy(ctx context.Context, cli inspectClient, slug string, n int) (string, error) {
	name, _, err := managedCopyMounts(ctx, cli, slug, n)
	return name, err
}

// managedCopyMounts is managedCopy that also returns the copy's mounts from the same
// inspect, so a removal reads which volumes are its own without asking again.
func managedCopyMounts(ctx context.Context, cli inspectClient, slug string, n int) (string, []container.MountPoint, error) {
	return managedCopyMountsAt(ctx, cli, copyName(slug, n), slug, n)
}

// managedCopyMountsAt is managedCopyMounts of the container ref names: copy n's
// name, or the ID of the container a list gave for it.
func managedCopyMountsAt(ctx context.Context, cli inspectClient, ref, slug string, n int) (string, []container.MountPoint, error) {
	if n <= 1 {
		return "", nil, errors.New(i18n.T("go.runtime.copies.firstIsService", "slug", slug))
	}
	name := copyName(slug, n)
	inspect, err := cli.ContainerInspect(ctx, ref, client.ContainerInspectOptions{})
	if err != nil {
		return "", nil, err
	}
	cfg := inspect.Container.Config
	if cfg == nil || !IsDesktopContainer(cfg.Labels) || cfg.Labels[LabelService] != slug || instanceOf(cfg.Labels) != n || IsProxied(cfg.Labels) {
		return "", nil, errors.New(i18n.T("go.runtime.copies.notCopy", "name", name, "n", n, "slug", slug))
	}
	return name, inspect.Container.Mounts, nil
}

func (p *DockerProvider) Copies(ctx context.Context, slug string) ([]int, error) {
	cli, err := dockerClient()
	if err != nil {
		return nil, err
	}
	defer cli.Close()
	return copiesWith(ctx, cli, slug)
}

// copiesWith is Copies on cli.
func copiesWith(ctx context.Context, cli *client.Client, slug string) ([]int, error) {
	ids, err := copyIDsWith(ctx, cli, slug)
	if err != nil {
		return nil, err
	}
	var copies []int
	for _, c := range ids {
		copies = append(copies, c.N)
	}
	return copies, nil
}

// CopyID is copy N of a service, the ID of the container that is it, and
// the generation of the deploy that made it (LabelGeneration), "" when an
// older Desktop made it.
type CopyID struct {
	N          int
	ID         string
	Generation string
}

// CopyIDs is Copies with the ID of each copy's container, so a removal can
// take those containers and never a copy another process makes later under
// the same name (RemoveCopyByID).
func (p *DockerProvider) CopyIDs(ctx context.Context, slug string) ([]CopyID, error) {
	cli, err := dockerClient()
	if err != nil {
		return nil, err
	}
	defer cli.Close()
	return copyIDsWith(ctx, cli, slug)
}

// copyIDsWith is CopyIDs on cli, in copy order.
func copyIDsWith(ctx context.Context, cli *client.Client, slug string) ([]CopyID, error) {
	list, err := cli.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: make(client.Filters).Add("label", LabelManaged+"=true", LabelRuntime+"="+desktopRuntime, LabelService+"="+slug),
	})
	if err != nil {
		return nil, err
	}
	var copies []CopyID
	for _, c := range withoutSetAside(list.Items) {
		// The daemon filtered by label already; checked again so a runtime that
		// ignores a filter cannot hand back another service's copies, or the
		// web worker's containers of the same service.
		if n := instanceOf(c.Labels); n > 1 && IsDesktopContainer(c.Labels) && c.Labels[LabelService] == slug && !IsProxied(c.Labels) {
			copies = append(copies, CopyID{N: n, ID: c.ID, Generation: c.Labels[LabelGeneration]})
		}
	}
	sort.SliceStable(copies, func(i, j int) bool { return copies[i].N < copies[j].N })
	return copies, nil
}

func (p *DockerProvider) StopCopy(ctx context.Context, slug string, n, stopTimeoutSeconds int) error {
	cli, err := dockerClient()
	if err != nil {
		return err
	}
	defer cli.Close()
	name, err := managedCopy(ctx, cli, slug, n)
	if err != nil {
		return err
	}
	timeout := stopTimeoutForContainer(ctx, cli, name, stopTimeoutSeconds)
	_, err = cli.ContainerStop(ctx, name, client.ContainerStopOptions{Timeout: &timeout})
	return err
}

func (p *DockerProvider) StartCopy(ctx context.Context, slug string, n int) error {
	cli, err := dockerClient()
	if err != nil {
		return err
	}
	defer cli.Close()
	name, err := managedCopy(ctx, cli, slug, n)
	if err != nil {
		return err
	}
	_, err = cli.ContainerStart(ctx, name, client.ContainerStartOptions{})
	return err
}

func (p *DockerProvider) LogsCopy(ctx context.Context, slug string, n, lines int) (string, error) {
	cli, err := dockerClient()
	if err != nil {
		return "", err
	}
	defer cli.Close()
	name, err := managedCopy(ctx, cli, slug, n)
	if err != nil {
		return "", err
	}
	if lines <= 0 {
		lines = 200
	}
	reader, err := cli.ContainerLogs(ctx, name, client.ContainerLogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Tail:       fmt.Sprintf("%d", lines),
		Timestamps: true,
	})
	if err != nil {
		return "", err
	}
	defer reader.Close()
	raw, err := io.ReadAll(io.LimitReader(reader, maxLogBytes))
	if err != nil {
		return "", err
	}
	return stripDockerLogHeaders(raw), nil
}

// RestartCopy restarts copy n of slug in place, as Restart does the first copy, for
// a health signal a restart clears.
func (p *DockerProvider) RestartCopy(ctx context.Context, slug string, n, stopTimeoutSeconds int) error {
	cli, err := dockerClient()
	if err != nil {
		return err
	}
	defer cli.Close()
	name, err := managedCopy(ctx, cli, slug, n)
	if err != nil {
		return err
	}
	timeout := stopTimeoutForContainer(ctx, cli, name, stopTimeoutSeconds)
	return p.startGuarded(ctx, cli, name, func() error {
		_, err := cli.ContainerRestart(ctx, name, client.ContainerRestartOptions{Timeout: &timeout})
		return err
	})
}

// CopyLogsMatching is LogsMatching for copy n of slug.
func (p *DockerProvider) CopyLogsMatching(ctx context.Context, slug string, n int, since time.Duration, match *regexp.Regexp, lines int) (string, error) {
	cli, err := dockerClient()
	if err != nil {
		return "", err
	}
	name, err := managedCopy(ctx, cli, slug, n)
	cli.Close()
	if err != nil {
		return "", err
	}
	return logsMatching(ctx, name, since, match, lines)
}

func (p *DockerProvider) RemoveCopy(ctx context.Context, slug string, n, stopTimeoutSeconds int, volumes []string) error {
	cli, err := dockerClient()
	if err != nil {
		return err
	}
	defer cli.Close()
	return p.removeCopyWith(ctx, cli, slug, n, stopTimeoutSeconds, volumes)
}

// RemoveCopyByID is RemoveCopy of the one container id, which a list gave as
// copy n of slug (CopyIDs): it is checked to be that copy, stopped and
// removed, with those of volumes it mounts. Whatever holds copy n's name now
// is left alone, and so is a container set aside under it. A container of
// that ID that is gone is no failure, before its stop or after: there is
// nothing left to take. Its volumes still go then.
func (p *DockerProvider) RemoveCopyByID(ctx context.Context, slug string, n int, id string, stopTimeoutSeconds int, volumes []string) error {
	cli, err := dockerClient()
	if err != nil {
		return err
	}
	defer cli.Close()
	return p.removeCopyByIDWith(ctx, cli, slug, n, id, stopTimeoutSeconds, volumes)
}

// removeCopyByIDWith is RemoveCopyByID on cli.
func (p *DockerProvider) removeCopyByIDWith(ctx context.Context, cli *client.Client, slug string, n int, id string, stopTimeoutSeconds int, volumes []string) error {
	// Not while a deploy of the same copy runs, as RemoveCopy.
	defer p.lockReplacing(copyName(slug, n))()
	name, mounts, err := managedCopyMountsAt(ctx, cli, id, slug, n)
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	own := ownCopyVolumes(mounts, volumes)
	timeout := stopTimeoutForContainer(ctx, cli, id, stopTimeoutSeconds)
	_, _ = cli.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: &timeout})
	// The stop can take the copy's whole grace period, and the container can
	// go in it, by its own --rm or another removal.
	if _, err := cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return err
	}
	return removeCopyVolumes(ctx, cli, name, own)
}

// removeCopyWith is RemoveCopy on cli.
func (p *DockerProvider) removeCopyWith(ctx context.Context, cli *client.Client, slug string, n, stopTimeoutSeconds int, volumes []string) error {
	// Not while a deploy of the same copy runs, as Remove.
	defer p.lockReplacing(copyName(slug, n))()
	name, mounts, err := managedCopyMounts(ctx, cli, slug, n)
	if cerrdefs.IsNotFound(err) {
		// A roll-back that could not rename the copy back leaves only it, set aside.
		// Its own volumes go with it, as they go with the copy.
		if left, ok, aerr := onlySetAside(ctx, cli, copyName(slug, n), slug, n); aerr != nil {
			return aerr
		} else if ok {
			own := ownCopyVolumes(left.Mounts, volumes)
			if err := removeSetAside(ctx, cli, copyName(slug, n), false); err != nil {
				return err
			}
			return removeCopyVolumes(ctx, cli, copyName(slug, n), own)
		}
	}
	if err != nil {
		return err
	}
	own := ownCopyVolumes(mounts, volumes)
	// Stopped first with its grace period, as every other removal here is.
	timeout := stopTimeoutForContainer(ctx, cli, name, stopTimeoutSeconds)
	_, _ = cli.ContainerStop(ctx, name, client.ContainerStopOptions{Timeout: &timeout})
	// Its set-aside leftover first, as Remove does, so a failure here can be retried.
	if err := removeSetAside(ctx, cli, name, false); err != nil {
		return err
	}
	if _, err := cli.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true}); err != nil {
		return err
	}
	return removeCopyVolumes(ctx, cli, name, own)
}

// removeCopyVolumes deletes the volumes of copy name, which is already gone. A
// volume Docker refuses to delete stays on disk and is reported as a
// *VolumesLeftError, which the caller tells apart from a copy that did not go: a
// retry would find no copy to take it with. A volume that is already gone is no
// failure.
func removeCopyVolumes(ctx context.Context, cli *client.Client, name string, own []string) error {
	var left *VolumesLeftError
	for _, volume := range own {
		if _, err := cli.VolumeRemove(ctx, volume, client.VolumeRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
			log.Printf("runtime: could not remove volume %s of %s: %v", volume, name, err)
			if left == nil {
				left = &VolumesLeftError{}
			}
			left.Volumes = append(left.Volumes, volume)
			left.Errs = append(left.Errs, err)
		}
	}
	if left != nil {
		return left
	}
	return nil
}

// VolumesLeftError is a copy that was removed while one or more of its own volumes
// stayed on disk because Docker refused to delete them.
type VolumesLeftError struct {
	Volumes []string
	Errs    []error
}

func (e *VolumesLeftError) Error() string {
	parts := make([]string, len(e.Volumes))
	for i, volume := range e.Volumes {
		parts[i] = fmt.Sprintf("%s: %v", i18n.T("go.runtime.deploy.volumeDeleteFailed", "volume", volume), e.Errs[i])
	}
	return strings.Join(parts, "; ")
}

func (e *VolumesLeftError) Unwrap() []error { return e.Errs }

// ownCopyVolumes is the part of volumes the copy really mounts as named volumes,
// read from its inspect. Only those go with it: a name the caller passed that the
// copy does not mount (copy 1's volume, another copy's) is never removed.
func ownCopyVolumes(mounts []container.MountPoint, volumes []string) []string {
	if len(volumes) == 0 {
		return nil
	}
	var own []string
	for _, m := range mounts {
		if m.Type == mount.TypeVolume && m.Name != "" && slices.Contains(volumes, m.Name) {
			own = append(own, m.Name)
		}
	}
	return own
}
