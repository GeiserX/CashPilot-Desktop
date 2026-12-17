package services

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/proxies"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
)

// MaxInstances is the most copies of one service this machine will run. A ceiling
// against a typo, not a recommendation: on one connection most providers pay for
// one. The web app uses the same number.
const MaxInstances = 10

// ScalingLimit is how many copies of a service this machine may run, and why not
// more. Reason is "" when more than one is allowed.
type ScalingLimit struct {
	Max    int    `json:"max"`
	Reason string `json:"reason"`
}

// ScalingLimit decides the Instances box for svc. One copy where the provider allows
// one device per IP (a second copy behind the same address earns nothing), where the
// service has volumes or published ports (copies would share the volumes or host
// directories and fight over the ports; a volume_per_copy entry gives each copy its own volume,
// so its volumes do not count), where it reads a USB receiver (serial_devices), where
// a typed device id (DeviceLink) names the device, since every copy would carry the same one, and where it runs as a native program
// here, which this app starts once. Otherwise MaxInstances. The reasons are the web app's wording.
func (m *Manager) ScalingLimit(svc catalog.Service) ScalingLimit {
	name := svc.Name
	if name == "" {
		name = svc.Slug
	}
	if perIP := svc.Requirements.DevicesPerIP; perIP != nil && *perIP == 1 {
		return ScalingLimit{1, name + " allows one device per IP address, so a second copy on one machine earns nothing."}
	}
	if svc.Docker.GPU != nil {
		return ScalingLimit{1, name + " uses this computer's GPU, which two copies would share."}
	}
	if svc.Docker.SerialDevices {
		// One receiver: two copies would split its byte stream between them.
		return ScalingLimit{1, name + " reads this computer's USB receiver, whose data two copies would split between them."}
	}
	// docker.volume_per_copy gives each copy its own named volume, so the copies
	// share nothing (catalog.CopyVolumeName).
	if len(svc.Docker.Volumes) > 0 && !svc.Docker.PerCopyVolumes() {
		// Name what is shared: a custom service, and many catalog entries, mount only
		// a named volume, and their card says "no host folders". The web app says
		// "a volume or host directory" for both.
		where := "a named volume"
		for _, mapping := range svc.Docker.Volumes {
			if proxies.HostFolder(strings.SplitN(mapping, ":", 2)[0]) {
				where = "a host directory"
				break
			}
		}
		return ScalingLimit{1, name + " keeps data in " + where + ", which two copies would share."}
	}
	if svc.Docker.PublishesPorts() {
		return ScalingLimit{1, name + " publishes a port on the host, which two copies cannot share."}
	}
	if link := svc.DeviceLink; link != nil && link.IDEnv != "" {
		// Copies get the same env, so they would all report one device id.
		label := link.IDEnv
		for _, item := range svc.Docker.Env {
			if item.Key == link.IDEnv && item.Label != "" {
				label = item.Label
			}
		}
		return ScalingLimit{1, name + " knows each device by its " + label + ", which two copies would share."}
	}
	if m.kindForService(svc) == nativeRuntimeKind {
		return ScalingLimit{1, name + " runs here as a program rather than a container, and CashPilotClub runs it once."}
	}
	return ScalingLimit{MaxInstances, ""}
}

// ScalingLimits is ScalingLimit for every service in the catalog, by slug, for the
// deploy form.
func (m *Manager) ScalingLimits(services []catalog.Service) map[string]ScalingLimit {
	out := make(map[string]ScalingLimit, len(services))
	for _, svc := range services {
		out[svc.Slug] = m.ScalingLimit(svc)
	}
	return out
}

// Copies returns copies 2..N of every service, by slug, as last seen.
func (m *Manager) Copies() map[string][]runtime.ContainerInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string][]runtime.ContainerInfo, len(m.copies))
	for slug, copies := range m.copies {
		out[slug] = append([]runtime.ContainerInfo(nil), copies...)
	}
	return out
}

func (m *Manager) setCopies(slug string, copies []runtime.ContainerInfo) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.copies == nil {
		m.copies = make(map[string][]runtime.ContainerInfo)
	}
	if len(copies) == 0 {
		delete(m.copies, slug)
		return
	}
	m.copies[slug] = copies
}

// copier is the runtime that holds slug's copies 2..N, refusing a copy number that
// cannot exist. Copy 1 is the service itself and goes through Stop/Start/Logs.
func (m *Manager) copier(slug string, n int) (runtime.CopyProvider, error) {
	if n < 2 || n > MaxInstances {
		return nil, errors.New(i18n.T("go.services.copyRange", "max", MaxInstances))
	}
	copier, ok := m.providerForSlug(slug).(runtime.CopyProvider)
	if !ok {
		return nil, errors.New(i18n.T("go.services.runsOnce", "slug", slug))
	}
	return copier, nil
}

// StopCopy stops copy n of slug.
func (m *Manager) StopCopy(ctx context.Context, slug string, n int) error {
	if _, err := m.copier(slug, n); err != nil {
		return err
	}
	// As Stop: under the lock an automatic restart of this copy takes, and recorded
	// once the service's lock is taken, so a restart asked for before it does not
	// undo it, and a stop the lock refuses holds no restart back.
	key := copyStopKey(slug, n)
	releaseStops, err := m.stops.lock(ctx, key)
	if err != nil {
		return err
	}
	defer releaseStops()
	h, releaseLock, lockErr := m.lockSlug(ctx, slug)
	if lockErr != nil {
		return lockErr
	}
	defer releaseLock()
	m.stops.record(key)
	return m.stopCopy(ctx, h, slug, n)
}

// stopCopy is StopCopy under slug's lock.
func (m *Manager) stopCopy(ctx context.Context, h HeldSlug, slug string, n int) error {
	if err := m.held(h, slug); err != nil {
		return err
	}
	copier, err := m.copier(slug, n)
	if err != nil {
		return err
	}
	if err := copier.StopCopy(ctx, h, slug, n, m.stopTimeout(slug)); err != nil {
		m.store.RecordEvent(slug, "stop_error", fmt.Sprintf("copy %d: %v", n, err))
		return err
	}
	m.store.RecordEvent(slug, "stopped", fmt.Sprintf("copy %d", n))
	return nil
}

// StartCopy starts copy n of slug.
func (m *Manager) StartCopy(ctx context.Context, slug string, n int) error {
	if _, err := m.copier(slug, n); err != nil {
		return err
	}
	h, releaseLock, lockErr := m.lockSlug(ctx, slug)
	if lockErr != nil {
		return lockErr
	}
	defer releaseLock()
	return m.startCopy(ctx, h, slug, n)
}

// startCopy is StartCopy under slug's lock.
func (m *Manager) startCopy(ctx context.Context, h HeldSlug, slug string, n int) error {
	if err := m.held(h, slug); err != nil {
		return err
	}
	copier, err := m.copier(slug, n)
	if err != nil {
		return err
	}
	if err := m.startAllowed(slug); err != nil {
		m.store.RecordEvent(slug, "start_error", fmt.Sprintf("copy %d: %v", n, err))
		return err
	}
	if err := copier.StartCopy(ctx, h, slug, n); err != nil {
		m.store.RecordEvent(slug, "start_error", fmt.Sprintf("copy %d: %v", n, err))
		return err
	}
	m.store.RecordEvent(slug, "started", fmt.Sprintf("copy %d", n))
	return nil
}

// RestartCopy stops copy n of slug and starts it again under one hold of the
// service's lock. A stop from another process waits until the copy is up
// again and then stops it, so a restart never undoes a stop that came
// between its two steps.
func (m *Manager) RestartCopy(ctx context.Context, slug string, n int) error {
	if _, err := m.copier(slug, n); err != nil {
		return err
	}
	// As StopCopy: the stop is the owner's, so a health check that read the
	// copy before it does not restart the copy a second time.
	key := copyStopKey(slug, n)
	releaseStops, err := m.stops.lock(ctx, key)
	if err != nil {
		return err
	}
	defer releaseStops()
	h, releaseLock, lockErr := m.lockSlug(ctx, slug)
	if lockErr != nil {
		return lockErr
	}
	defer releaseLock()
	m.stops.record(key)
	if err := m.stopCopy(ctx, h, slug, n); err != nil {
		return err
	}
	return m.startCopy(ctx, h, slug, n)
}

func (m *Manager) LogsCopy(ctx context.Context, slug string, n, lines int) (string, error) {
	copier, err := m.copier(slug, n)
	if err != nil {
		return "", err
	}
	return copier.LogsCopy(ctx, slug, n, lines)
}
