package runtime

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/volume"
	"github.com/moby/moby/client"
)

// fakeStateDaemon stands in for Docker: a container with mounts, archives per
// path, and a record of every pause, unpause and read.
type fakeStateDaemon struct {
	inspectCalls, pauseOnInspect int
	running                      bool
	paused                       bool
	managed                      bool
	mounts                       []container.MountPoint
	volumes                      map[string]string // name -> CreatedAt
	archives                     map[string][]byte // path -> archive bytes
	unpauseErr                   error
	pauseErr                     error
	calls                        []string
	copyBounded, cleanupBounded  bool
	afterCopy                    func()
	// ids is every container ID a pause, unpause or copy named; volumeBudget is
	// how long the last volume lookup could wait.
	ids          []string
	volumeBudget time.Duration
}

func (f *fakeStateDaemon) ContainerInspect(_ context.Context, _ string, _ client.ContainerInspectOptions) (client.ContainerInspectResult, error) {
	f.inspectCalls++
	if f.inspectCalls == f.pauseOnInspect {
		f.paused = true
	}
	labels := map[string]string{}
	if f.managed {
		labels[LabelManaged] = "true"
		labels[LabelRuntime] = desktopRuntime
	}
	return client.ContainerInspectResult{Container: container.InspectResponse{
		ID:     "c0ffee",
		State:  &container.State{Running: f.running, Paused: f.paused},
		Config: &container.Config{Labels: labels},
		Mounts: f.mounts,
	}}, nil
}

func (f *fakeStateDaemon) VolumeInspect(ctx context.Context, name string, _ client.VolumeInspectOptions) (client.VolumeInspectResult, error) {
	if deadline, ok := ctx.Deadline(); ok {
		f.volumeBudget = time.Until(deadline)
	}
	created, ok := f.volumes[name]
	if !ok {
		return client.VolumeInspectResult{}, errors.New("no such volume")
	}
	return client.VolumeInspectResult{Volume: volume.Volume{Name: name, CreatedAt: created}}, nil
}

func (f *fakeStateDaemon) ContainerPause(_ context.Context, id string, _ client.ContainerPauseOptions) (client.ContainerPauseResult, error) {
	f.calls = append(f.calls, "pause")
	f.ids = append(f.ids, id)
	if f.pauseOnInspect == 0 {
		f.paused = true
	}
	return client.ContainerPauseResult{}, f.pauseErr
}

func (f *fakeStateDaemon) ContainerUnpause(ctx context.Context, id string, _ client.ContainerUnpauseOptions) (client.ContainerUnpauseResult, error) {
	f.calls = append(f.calls, "unpause")
	f.ids = append(f.ids, id)
	_, f.cleanupBounded = ctx.Deadline()
	if ctx.Err() != nil {
		return client.ContainerUnpauseResult{}, ctx.Err()
	}
	if f.unpauseErr == nil {
		f.paused = false
	}
	return client.ContainerUnpauseResult{}, f.unpauseErr
}

func (f *fakeStateDaemon) CopyFromContainer(ctx context.Context, id string, opts client.CopyFromContainerOptions) (client.CopyFromContainerResult, error) {
	f.calls = append(f.calls, "read "+opts.SourcePath)
	f.ids = append(f.ids, id)
	_, f.copyBounded = ctx.Deadline()
	if f.afterCopy != nil {
		defer f.afterCopy()
	}
	data, ok := f.archives[opts.SourcePath]
	if !ok {
		return client.CopyFromContainerResult{}, errors.New("no such path")
	}
	return client.CopyFromContainerResult{Content: io.NopCloser(bytes.NewReader(data))}, nil
}

func newFakeDaemon() *fakeStateDaemon {
	return &fakeStateDaemon{
		running: true,
		managed: true,
		archives: map[string][]byte{
			"/app/identity":           []byte("identity-archive"),
			"/var/lib/mysterium-node": []byte("keystore-archive"),
			"/var/lib/storage":        []byte("terabytes"),
		},
	}
}

// Only the critical targets are read, in order, between a pause and an unpause.
func TestReadStatePausesAndReadsOnlyTheTargets(t *testing.T) {
	d := newFakeDaemon()
	payload, read, _, err := readState(context.Background(), d, "mysterium", "cashpilot-mysterium",
		[]string{"/var/lib/mysterium-node/", "/app/identity"}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if string(payload) != "identity-archivekeystore-archive" {
		t.Errorf("payload = %q", payload)
	}
	if strings.Join(read, ",") != "/app/identity,/var/lib/mysterium-node" {
		t.Errorf("read = %v", read)
	}
	want := "pause,read /app/identity,read /var/lib/mysterium-node,unpause"
	if got := strings.Join(d.calls, ","); got != want {
		t.Errorf("calls = %s, want %s", got, want)
	}
}

func TestReadStateLeavesAStoppedContainerAlone(t *testing.T) {
	d := newFakeDaemon()
	d.running = false
	if _, _, _, err := readState(context.Background(), d, "s", "n", []string{"/app/identity"}, 1<<20); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(d.calls, ","); got != "read /app/identity" {
		t.Errorf("calls = %s: a stopped container must not be paused or unpaused", got)
	}
}

// A storage folder is refused, and the node is unpaused even so.
func TestReadStateRefusesTooMuchAndStillUnpauses(t *testing.T) {
	d := newFakeDaemon()
	_, _, _, err := readState(context.Background(), d, "storj", "n", []string{"/var/lib/storage"}, 4)
	if err == nil || !strings.Contains(err.Error(), "too big to export") {
		t.Fatalf("err = %v, want the size refusal", err)
	}
	if d.calls[len(d.calls)-1] != "unpause" {
		t.Errorf("calls = %v: the node was left paused", d.calls)
	}
}

// A good read next to a node that stays paused must not report success.
func TestReadStateReportsAFailedUnpause(t *testing.T) {
	d := newFakeDaemon()
	d.unpauseErr = errors.New("daemon hiccup")
	payload, _, stateID, err := readState(context.Background(), d, "s", "cashpilot-s", []string{"/app/identity"}, 1<<20)
	if err == nil || !strings.Contains(err.Error(), "docker unpause cashpilot-s") {
		t.Fatalf("err = %v, want the unpause failure", err)
	}
	if payload != nil || stateID != "" {
		t.Errorf("a payload or state (%q) was returned with the node left paused", stateID)
	}
}

func TestReadStateUnpausesWhenThePauseResponseIsLost(t *testing.T) {
	d := newFakeDaemon()
	d.pauseErr = errors.New("daemon did not return a response")
	_, _, _, err := readState(context.Background(), d, "s", "cashpilot-s", []string{"/app/identity"}, 1<<20)
	if !errors.Is(err, d.pauseErr) || d.paused {
		t.Fatalf("err = %v, paused = %t, calls = %v", err, d.paused, d.calls)
	}
}

func TestReadStateCatchesAPauseAfterTheFirstCleanupInspect(t *testing.T) {
	d := newFakeDaemon()
	d.pauseErr = errors.New("daemon did not return a response")
	d.pauseOnInspect = 3 // Initial inspect, unpaused cleanup inspect, then paused.
	_, _, _, err := readState(t.Context(), d, "s", "cashpilot-s", []string{"/app/identity"}, 1<<20)
	if !errors.Is(err, d.pauseErr) || d.inspectCalls < d.pauseOnInspect || d.paused {
		t.Fatalf("err = %v, inspections = %d, paused = %t, calls = %v", err, d.inspectCalls, d.paused, d.calls)
	}
}

func TestReadStateReportsBothFailures(t *testing.T) {
	d := newFakeDaemon()
	d.unpauseErr = errors.New("unpause failed")
	_, _, _, err := readState(context.Background(), d, "s", "cashpilot-s", []string{"/missing"}, 1<<20)
	if err == nil || !strings.Contains(err.Error(), "no such path") || !errors.Is(err, d.unpauseErr) {
		t.Fatalf("want both read and unpause failures, got %v", err)
	}
}

func TestReadStateBoundsTheCopyAndUnpausesAfterCancellation(t *testing.T) {
	d := newFakeDaemon()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d.afterCopy = cancel
	_, _, _, err := readState(ctx, d, "s", "cashpilot-s", []string{"/app/identity"}, 1<<20)
	if err != nil || d.paused || !d.copyBounded || !d.cleanupBounded {
		t.Fatalf("err = %v, paused = %t, copy deadline = %t, cleanup deadline = %t",
			err, d.paused, d.copyBounded, d.cleanupBounded)
	}
}

func TestReadStateHoldsTheContainerLockUntilTheArchiveIsRead(t *testing.T) {
	d := startHarnessDocker(t)
	p := NewDockerProvider()
	svc := catalog.Service{
		Slug:   "keeper",
		Docker: catalog.DockerConfig{Image: "example/keeper:1.0", Volumes: []string{"keeper-data:/data"}},
	}
	if _, err := p.Deploy(t.Context(), slughold.MintForTest(svc.Slug), DeploySpec{Slug: svc.Slug, Service: svc}, nil); err != nil {
		t.Fatal(err)
	}
	name := containerName(svc.Slug)
	d.SetState(name, "exited")
	d.PutVolumeFile("keeper-data", "identity", []byte("invented node state"))
	locked := make(chan bool, 1)
	d.BeforeCall("GET /containers/"+name+"/archive", func() {
		lock, ok := p.replacing.Load(name)
		if !ok {
			locked <- false
			return
		}
		mu := lock.(*sync.Mutex)
		if mu.TryLock() {
			mu.Unlock()
			locked <- false
			return
		}
		locked <- true
	})
	if _, _, _, err := p.ReadState(t.Context(), svc.Slug, []string{"/data/identity"}, 1<<20); err != nil {
		t.Fatal(err)
	}
	select {
	case held := <-locked:
		if !held {
			t.Fatal("a second read could enter while the first read is copying")
		}
	default:
		t.Fatal("the daemon did not read the archive")
	}
}

func TestReadStateCancellationDoesNotWaitForAReplacement(t *testing.T) {
	p := NewDockerProvider()
	unlock := p.lockReplacing(containerName("keeper"))
	defer unlock()
	t.Setenv("DOCKER_HOST", "not a docker host")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan error, 1)
	go func() {
		_, _, _, err := p.ReadState(ctx, "keeper", []string{"/data"}, 1<<20)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want cancellation, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("a canceled backup still waited to acquire the container lock")
	}
}

func TestReadStateRefusesAContainerItDidNotCreate(t *testing.T) {
	d := newFakeDaemon()
	d.managed = false
	if _, _, _, err := readState(context.Background(), d, "s", "n", []string{"/app/identity"}, 1<<20); err == nil {
		t.Fatal("read state from a container CashPilot does not manage")
	}
	if len(d.calls) != 0 {
		t.Errorf("calls = %v", d.calls)
	}
}

func TestStateFingerprintFollowsTheVolume(t *testing.T) {
	d := newFakeDaemon()
	d.mounts = []container.MountPoint{{Type: mount.TypeVolume, Name: "myst-data", Destination: "/var/lib/mysterium-node"}}
	d.volumes = map[string]string{"myst-data": "2026-01-01T00:00:00Z"}
	ctx := context.Background()
	first, err := stateFingerprint(ctx, d, "n", []string{"/var/lib/mysterium-node/"})
	if err != nil || first == "" {
		t.Fatalf("fingerprint = %q, %v", first, err)
	}
	d.volumes["myst-data"] = "2026-09-09T00:00:00Z"
	again, _ := stateFingerprint(ctx, d, "n", []string{"/var/lib/mysterium-node"})
	if again == first {
		t.Error("a recreated volume kept the fingerprint")
	}
	delete(d.volumes, "myst-data")
	if got, err := stateFingerprint(ctx, d, "n", []string{"/var/lib/mysterium-node"}); err == nil || got != "" {
		t.Errorf("an unreadable volume gave %q, %v; want unknown", got, err)
	}
}

// The read names the state it copied: the fingerprint of the container it
// inspected, and every pause, copy and unpause goes to that container's ID, not
// to the name, which another container can take over in between.
func TestReadStateNamesTheContainerItRead(t *testing.T) {
	d := newFakeDaemon()
	d.mounts = []container.MountPoint{{Type: mount.TypeVolume, Name: "myst-data", Destination: "/var/lib/mysterium-node"}}
	d.volumes = map[string]string{"myst-data": "2026-01-01T00:00:00Z"}
	targets := []string{"/var/lib/mysterium-node"}
	want, err := stateFingerprint(context.Background(), d, "n", targets)
	if err != nil || want == "" {
		t.Fatalf("fingerprint = %q, %v", want, err)
	}
	// The name then points at a container on a recreated volume; the read still
	// names the volume it inspected.
	d.afterCopy = func() { d.volumes["myst-data"] = "2026-09-09T00:00:00Z" }
	_, _, got, err := readState(context.Background(), d, "s", "cashpilot-s", targets, 1<<20)
	if err != nil || got != want {
		t.Fatalf("state = %q, %v; want %q", got, err, want)
	}
	if now, _ := stateFingerprint(context.Background(), d, "n", targets); now == got {
		t.Fatal("control: the recreated volume kept the fingerprint")
	}
	for _, id := range d.ids {
		if id != "c0ffee" {
			t.Fatalf("calls %v went to %v, want only the inspected ID", d.calls, d.ids)
		}
	}
	if len(d.ids) != 3 {
		t.Fatalf("ids = %v, want pause, read and unpause", d.ids)
	}
	if d.volumeBudget <= 0 || d.volumeBudget > stateFingerprintTimeout {
		t.Errorf("volume lookup could wait %v, want at most %v", d.volumeBudget, stateFingerprintTimeout)
	}
}

// A state that cannot be fingerprinted is unknown, and the read still goes ahead.
func TestReadStateWithAnUnknownState(t *testing.T) {
	d := newFakeDaemon()
	d.mounts = []container.MountPoint{{Type: mount.TypeVolume, Name: "gone", Destination: "/app/identity"}}
	payload, _, stateID, err := readState(context.Background(), d, "s", "cashpilot-s", []string{"/app/identity"}, 1<<20)
	if err != nil || string(payload) != "identity-archive" || stateID != "" {
		t.Fatalf("payload %q, state %q, err %v", payload, stateID, err)
	}
}
