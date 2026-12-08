package linuxvm

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
	"github.com/GeiserX/CashPilot-Desktop/internal/workerapi"
)

// The store keeps its master key in the keychain; tests use go-keyring's
// in-memory mock.
func TestMain(m *testing.M) {
	keyring.MockInit()
	os.Exit(m.Run())
}

// guestID is a full 64-hex container id, built at run time.
func guestID(n int) string { return strings.Repeat(strconv.FormatInt(int64(n%16), 16), 64) }

// absent is a checked state read that finds no container.
func absent(string) (workerapi.DeployTargetState, error) {
	return workerapi.DeployTargetState{Checked: true, Container: workerapi.NoContainer}, nil
}

// present is a checked state read that finds container id.
func present(id string) func(string) (workerapi.DeployTargetState, error) {
	return func(string) (workerapi.DeployTargetState, error) {
		return workerapi.DeployTargetState{Checked: true, Exists: true, Container: id}, nil
	}
}

// placeLab is an engineLab whose VM is installed with its fence held, with a
// real store for the records, the real catalog, and saved settings for
// proxybase.
type placeLab struct {
	*engineLab
	st         *store.Store
	cat        *catalog.Catalog
	configured bool
	stored     map[string]string
	apps       []AppSpec
}

func newPlaceLab(t *testing.T) *placeLab {
	t.Helper()
	l := &placeLab{engineLab: newEngineLab(t), configured: true}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cat, err := catalog.LoadEmbedded(os.DirFS("../.."))
	if err != nil || len(cat.List()) == 0 {
		t.Fatalf("catalog: %v", err)
	}
	l.st, l.cat = st, cat
	// Built at run time: nothing here looks like a credential.
	l.stored = map[string]string{"ID": "tok-" + strconv.Itoa(4242)}
	l.apps = []AppSpec{{Slug: "proxybase", Name: "ProxyBase"}, {Slug: "repocket", Name: "Repocket"}}
	d := &l.e.d
	d.Placements = st
	d.Service = cat.Get
	d.Settings = func(slug string) (map[string]string, bool, error) { return l.stored, l.configured, nil }
	d.HostnamePrefix = func() string { return "Desk Top" }
	d.LocalHostname = func() string { return "my-laptop" }
	d.Apps = func() []AppSpec { return l.apps }
	l.worker.state = absent
	l.worker.list = nil
	// The fixture's proof saw one earner; no listing shows one.
	l.built()
	return l
}

func (l *placeLab) record(slug string) (store.SecureVMPlacement, bool) {
	l.t.Helper()
	rec, ok, err := l.st.GetSecureVMPlacement(slug)
	if err != nil {
		l.t.Fatal(err)
	}
	return rec, ok
}

func (l *placeLab) put(slug, state string) {
	l.t.Helper()
	if err := l.st.UpsertSecureVMPlacement(store.SecureVMPlacement{Slug: slug, State: state, InstallID: fixtureInstallID}); err != nil {
		l.t.Fatal(err)
	}
}

func (l *placeLab) place(slug string, where securevm.Placement) error {
	return l.e.Place(context.Background(), slug, where, nil)
}

// The control every placement test leans on: a held VM with saved settings
// and no host copy places the earner, and the record reads placed.
func TestPlaceIntoTheVM(t *testing.T) {
	l := newPlaceLab(t)
	id := guestID(10)
	l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
		return workerapi.DeployResult{Status: "deployed", ContainerID: id}, nil
	}
	if err := l.place("proxybase", securevm.VM); err != nil {
		t.Fatal(err)
	}
	rec, ok := l.record("proxybase")
	if !ok || rec.State != store.PlacementPlaced || rec.ContainerID != id || rec.InstallID != fixtureInstallID || rec.SentAt.IsZero() {
		t.Fatalf("record %+v, %v", rec, ok)
	}
	if len(l.argvs) != 0 {
		t.Fatalf("Place ran %q as root", l.argvs)
	}
	// A second Place of a placed earner sends nothing.
	if err := l.place("proxybase", securevm.VM); err != nil || len(l.worker.deploys) != 1 {
		t.Fatalf("a placed earner: %v after %d deploys", err, len(l.worker.deploys))
	}
}

// A first deploy that has not failed shows the short progress line. The
// advice to remove the whole VM belongs only on a stuck row's detail.
func TestPlaceProgressHasNoRemoveAdvice(t *testing.T) {
	l := newPlaceLab(t)
	l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
		return workerapi.DeployResult{Status: "deployed", ContainerID: guestID(3)}, nil
	}
	var steps []string
	if err := l.e.Place(context.Background(), "proxybase", securevm.VM, func(step string, _ float64) {
		steps = append(steps, step)
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(steps, i18n.T("go.linuxvm.app.placing")) {
		t.Fatalf("steps %q have no placing line", steps)
	}
	if slices.Contains(steps, i18n.T("go.linuxvm.app.placingStuck")) {
		t.Fatalf("a first deploy shows the stuck advice: %q", steps)
	}
	if i18n.T("go.linuxvm.app.placing") == i18n.T("go.linuxvm.app.placingStuck") {
		t.Fatal("the progress line and the stuck row say the same")
	}
}

// While a Place sends its deploy, the row of that earner says it is being
// put in the VM. The advice to remove the whole VM shows only on a deploying
// row no Place works on: another earner's while this one deploys, and this
// one's once its deploy returned MayStillRun. Try again's resend reads as in
// flight too.
func TestPlaceRowInFlightIsNotStuck(t *testing.T) {
	placing, stuck := i18n.T("go.linuxvm.app.placing"), i18n.T("go.linuxvm.app.placingStuck")
	l := newPlaceLab(t)
	l.put("repocket", store.PlacementDeploying)
	var inFlight []securevm.Status
	l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
		inFlight = append(inFlight, l.e.Status(context.Background()))
		return workerapi.DeployResult{}, &workerapi.Error{Status: 500, Message: "boom"}
	}
	var may securevm.MayStillRun
	if err := l.place("proxybase", securevm.VM); !errors.As(err, &may) {
		t.Fatalf("first deploy: %v, want MayStillRun", err)
	}
	if len(inFlight) != 1 {
		t.Fatalf("%d deploys", len(inFlight))
	}
	st := inFlight[0]
	if st.Busy != "place" {
		t.Fatalf("busy %q during the deploy", st.Busy)
	}
	if row := appRow(t, st, "proxybase"); row.Record != store.PlacementDeploying || row.Detail != placing {
		t.Fatalf("the row being placed: %+v", row)
	}
	if row := appRow(t, st, "repocket"); row.Detail != stuck {
		t.Fatalf("another deploying row during the deploy: %+v", row)
	}
	// MayStillRun left the record deploying, and no Place runs.
	st = l.status()
	if row := appRow(t, st, "proxybase"); st.Busy != "" || row.Record != store.PlacementDeploying || row.Detail != stuck {
		t.Fatalf("after MayStillRun: busy %q, row %+v", st.Busy, row)
	}
	// Try again's resend is in flight as well.
	l.put("repocket", store.PlacementPlaced)
	l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
		inFlight = append(inFlight, l.e.Status(context.Background()))
		return workerapi.DeployResult{Status: "deployed", ContainerID: guestID(3)}, nil
	}
	if err := l.place("proxybase", securevm.VM); err != nil {
		t.Fatalf("Try again: %v", err)
	}
	if len(inFlight) != 2 {
		t.Fatalf("Try again sent no deploy: %d", len(inFlight))
	}
	if row := appRow(t, inFlight[1], "proxybase"); row.Record != store.PlacementDeploying || row.Detail != placing {
		t.Fatalf("Try again's row: %+v", row)
	}
}

// The spec: the stored settings, {hostname} as the device name the worker's
// client_id gives, the amd64 image, a first deploy that replaces nothing,
// and the worker's deploy timeout.
func TestPlaceUsesClientIDDeviceNameAmd64(t *testing.T) {
	l := newPlaceLab(t)
	l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
		return workerapi.DeployResult{Status: "deployed", ContainerID: guestID(1)}, nil
	}
	if err := l.place("proxybase", securevm.VM); err != nil {
		t.Fatal(err)
	}
	if len(l.worker.deploys) != 1 {
		t.Fatalf("%d deploys", len(l.worker.deploys))
	}
	spec, svc := l.worker.deploys[0], mustService(t, l.cat, "proxybase")
	device := "cashpilot-" + workerapi.DeviceName("Desk Top", "c-1", 0)
	if spec.Env["NAME"] != device {
		t.Fatalf("device %q, want %q", spec.Env["NAME"], device)
	}
	if spec.Env["ID"] != l.stored["ID"] {
		t.Fatal("the stored settings are not in the spec")
	}
	if spec.Image != svc.Docker.Image || spec.ExpectedContainer != workerapi.NoContainer || spec.ReplaceExisting {
		t.Fatalf("image %q expected %q replace %v", spec.Image, spec.ExpectedContainer, spec.ReplaceExisting)
	}
	if l.worker.timeouts[0] != workerapi.DeployTimeout(svc.Docker.StopTimeout) {
		t.Fatalf("timeout %v", l.worker.timeouts[0])
	}
	// An earner with arm images: the guest gets the amd64 one. No allowlisted
	// earner has arm images today, so a copy of repocket gets two.
	rp := mustService(t, l.cat, "repocket")
	rp.Docker.ImageByArch = map[string]string{"arm64": "repocket/repocket:arm64v8", "arm": "repocket/repocket:arm32v7"}
	l.e.d.Service = func(slug string) (catalog.Service, bool) {
		if slug == "repocket" {
			return rp, true
		}
		return l.cat.Get(slug)
	}
	// Built at run time: a UUIDv4 shape of zeros, nothing like a real key.
	l.stored = map[string]string{"RP_EMAIL": "earner@example.com", "RP_API_KEY": strings.Repeat("0", 8) + "-0000-4000-8000-" + strings.Repeat("0", 12)}
	if err := l.place("repocket", securevm.VM); err != nil {
		t.Fatal(err)
	}
	if got := l.worker.deploys[1].Image; got != rp.Docker.Image || slices.Contains(mapValues(rp.Docker.ImageByArch), got) {
		t.Fatalf("repocket image %q, want the amd64 %q", got, rp.Docker.Image)
	}
}

// Traffmonetizer's terms keep it out of a VM (catalog guest.refused), so the
// VM never gets it, even with its settings saved.
func TestPlaceRefusesAnEarnerTheTermsKeepOut(t *testing.T) {
	l := newPlaceLab(t)
	tm := mustService(t, l.cat, "traffmonetizer")
	if tm.Guest == nil || tm.Guest.Refused != "terms" {
		t.Fatalf("traffmonetizer's guest block %+v, want refused: terms", tm.Guest)
	}
	l.stored = map[string]string{}
	for _, f := range tm.Docker.Env {
		l.stored[f.Key] = "v" + strconv.Itoa(len(f.Key))
	}
	if err := l.place("traffmonetizer", securevm.VM); err == nil {
		t.Fatal("the VM took traffmonetizer")
	}
	if len(l.worker.deploys) != 0 {
		t.Fatalf("%d deploys sent for traffmonetizer", len(l.worker.deploys))
	}
	if _, ok := l.record("traffmonetizer"); ok {
		t.Fatal("a placement record was written for traffmonetizer")
	}
}

func mapValues(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func mustService(t *testing.T, cat *catalog.Catalog, slug string) catalog.Service {
	t.Helper()
	svc, ok := cat.Get(slug)
	if !ok {
		t.Fatalf("no %s in the catalog", slug)
	}
	return svc
}

// A 500, a bare 403, an unknown outcome or a transport failure may come
// after the worker made the container: the record stays deploying and Place
// says the earner may still run. deploy_target_changed means a container
// for the slug exists now, so it keeps deploying too, for Try again to adopt.
func TestPlaceMayStillRun(t *testing.T) {
	for name, err := range map[string]error{
		"deploy_target_changed": &workerapi.Error{Status: 409, Code: "deploy_target_changed", Message: "the target changed"},
		"500":                   &workerapi.Error{Status: 500, Message: "boom"},
		"bare 403":              &workerapi.Error{Status: 403, Message: "the socket proxy refused the start"},
		"unknown":               &workerapi.Error{Status: 504, Unknown: true, Message: "timed out"},
		"transport":             errors.New("connection reset"),
		// A known code with an unknown outcome is still unknown.
		"unknown code": &workerapi.Error{Status: 409, Code: "deploy_target_changed", Unknown: true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newPlaceLab(t)
			l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) { return workerapi.DeployResult{}, err }
			perr := l.place("proxybase", securevm.VM)
			var may securevm.MayStillRun
			if !errors.As(perr, &may) || !errors.Is(perr, err) {
				t.Fatalf("Place = %v, want MayStillRun", perr)
			}
			if rec, ok := l.record("proxybase"); !ok || rec.State != store.PlacementDeploying {
				t.Fatalf("record %+v, %v; want deploying", rec, ok)
			}
		})
	}
}

// A structured refusal of the first deploy, before the worker created
// anything, or a 422 that comes before the handler runs, deletes the record.
func TestPlaceKnownRefusalDeletes(t *testing.T) {
	for name, err := range map[string]error{
		"critical_volume_mount": &workerapi.Error{Status: 409, Code: "critical_volume_mount"},
		"step_up_rejected":      &workerapi.Error{Status: 403, Code: "step_up_rejected"},
		"422":                   &workerapi.Error{Status: 422},
	} {
		t.Run(name, func(t *testing.T) {
			l := newPlaceLab(t)
			l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) { return workerapi.DeployResult{}, err }
			perr := l.place("proxybase", securevm.VM)
			var may securevm.MayStillRun
			if perr == nil || errors.As(perr, &may) || !errors.Is(perr, err) {
				t.Fatalf("Place = %v, want the refusal", perr)
			}
			if rec, ok := l.record("proxybase"); ok {
				t.Fatalf("the record stayed: %+v", rec)
			}
		})
	}
}

// Once a deploy returned MayStillRun, a retry's refusal answers the retry,
// not the earlier deploy, which can still create the container. The record
// stays deploying. Only a checked state read that shows the container moves
// it to placed, and that Try again sends nothing.
func TestPlaceRetryRefusalKeepsDeploying(t *testing.T) {
	for name, refusal := range map[string]error{
		"critical_volume_mount": &workerapi.Error{Status: 409, Code: "critical_volume_mount", Message: "a critical volume"},
		"step_up_rejected":      &workerapi.Error{Status: 403, Code: "step_up_rejected", Message: "step up"},
		"422":                   &workerapi.Error{Status: 422, Message: "bad request"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newPlaceLab(t)
			l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
				return workerapi.DeployResult{}, &workerapi.Error{Status: 500, Message: "boom"}
			}
			var may securevm.MayStillRun
			if err := l.place("proxybase", securevm.VM); !errors.As(err, &may) {
				t.Fatalf("first deploy: %v, want MayStillRun", err)
			}
			l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
				return workerapi.DeployResult{}, refusal
			}
			err := l.place("proxybase", securevm.VM)
			if !errors.As(err, &may) || !errors.Is(err, refusal) {
				t.Fatalf("Try again = %v, want MayStillRun with the refusal", err)
			}
			if rec, ok := l.record("proxybase"); !ok || rec.State != store.PlacementDeploying {
				t.Fatalf("a retry's refusal deleted the record: %+v, %v", rec, ok)
			}
			if len(l.worker.deploys) != 2 {
				t.Fatalf("%d deploys, want 2", len(l.worker.deploys))
			}
			// The earlier deploy finished after all.
			id := guestID(11)
			l.worker.state = present(id)
			if err := l.place("proxybase", securevm.VM); err != nil {
				t.Fatalf("Try again: %v", err)
			}
			if rec, _ := l.record("proxybase"); rec.State != store.PlacementPlaced || rec.ContainerID != id || len(l.worker.deploys) != 2 {
				t.Fatalf("record %+v after %d deploys", rec, len(l.worker.deploys))
			}
		})
	}
}

// Try again first reads the guest. When it shows the container, the record
// becomes placed and nothing is sent, even while the host-copy list cannot
// be read, the settings are not saved and the fence is not held: none of
// them matter to a record that only settles.
func TestTryAgainReadsTheGuestFirst(t *testing.T) {
	l := newPlaceLab(t)
	l.put("proxybase", store.PlacementDeploying)
	l.copyErr = errors.New("podman.sock answered 500")
	l.configured = false
	s := statusFixture(t)
	s.Proof = nil
	l.writeJSON(StatusFile, s)
	if st := l.status(); st.Fence == securevm.FenceHeld {
		t.Fatal("control: the fence reads held with no proof")
	}
	id := guestID(12)
	l.worker.state = present(id)
	if err := l.place("proxybase", securevm.VM); err != nil {
		t.Fatalf("Try again: %v", err)
	}
	if rec, _ := l.record("proxybase"); rec.State != store.PlacementPlaced || rec.ContainerID != id {
		t.Fatalf("record %+v", rec)
	}
	if len(l.worker.deploys) != 0 || !slices.Equal(l.worker.stateCalls, []string{"proxybase"}) {
		t.Fatalf("%d deploys, state reads %q", len(l.worker.deploys), l.worker.stateCalls)
	}
}

// A checked deploy answers only once its container runs. A read deadline on
// the deploy would fail this one.
func TestPlaceDeploySlowerThanReadTimeout(t *testing.T) {
	l := newPlaceLab(t)
	l.worker.deploy = func(ctx context.Context, _ string) (workerapi.DeployResult, error) {
		select {
		case <-ctx.Done():
			return workerapi.DeployResult{}, ctx.Err()
		case <-time.After(ReadTimeout + 500*time.Millisecond):
		}
		return workerapi.DeployResult{Status: "deployed", ContainerID: guestID(2)}, nil
	}
	if err := l.place("proxybase", securevm.VM); err != nil {
		t.Fatal(err)
	}
	if rec, _ := l.record("proxybase"); rec.State != store.PlacementPlaced {
		t.Fatalf("record %+v", rec)
	}
}

// A host copy of the earner, in any state, ours or not, refuses Place, and
// so does a list that cannot be read. Nothing is sent and nothing recorded.
func TestPlaceRefusesHostCopy(t *testing.T) {
	cases := map[string]struct {
		copies allow.Scan
		err    error
		want   string
	}{
		"ours, running": {copies: allow.Scan{Copies: []allow.HostCopy{{Name: "cashpilot-proxybase", Slug: "proxybase", State: "running", Ours: true}}},
			want: i18n.T("go.linuxvm.runsHere")},
		"ours, exited, a copy": {copies: allow.Scan{Copies: []allow.HostCopy{{Name: "cashpilot-proxybase-2", Slug: "proxybase", State: "exited", Ours: true}}},
			want: i18n.T("go.linuxvm.runsHere")},
		"compose labels, no runtime label": {copies: allow.Scan{Copies: []allow.HostCopy{{Engine: "unix:///run/podman/podman.sock", Name: "proxybase-1", Slug: "proxybase", State: "created"}}},
			want: i18n.T("go.linuxvm.runsHere")},
		"an unreadable list": {err: errors.New("podman.sock answered 500"),
			want: i18n.T("go.linuxvm.runsHereUnread", "error", "podman.sock answered 500")},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			l := newPlaceLab(t)
			l.copies, l.copyErr = c.copies, c.err
			if err := l.place("proxybase", securevm.VM); err == nil || err.Error() != c.want {
				t.Fatalf("Place = %v, want %q", err, c.want)
			}
			if len(l.worker.deploys) != 0 {
				t.Fatal("a deploy went out")
			}
			if _, ok := l.record("proxybase"); ok {
				t.Fatal("a record was written")
			}
		})
	}
	// The control: a host copy of another earner does not refuse this one.
	l := newPlaceLab(t)
	l.copies = allow.Scan{Copies: []allow.HostCopy{{Name: "cashpilot-repocket", Slug: "repocket", Ours: true}}, Skipped: []string{"/run/podman/podman.sock"}}
	l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
		return workerapi.DeployResult{Status: "deployed", ContainerID: guestID(3)}, nil
	}
	if err := l.place("proxybase", securevm.VM); err != nil {
		t.Fatalf("a copy of repocket refused proxybase: %v", err)
	}
}

func TestPlaceNeedsSavedSettings(t *testing.T) {
	l := newPlaceLab(t)
	l.configured = false
	if err := l.place("proxybase", securevm.VM); err == nil || err.Error() != i18n.T("go.linuxvm.saveSettings") {
		t.Fatalf("Place = %v", err)
	}
	if len(l.worker.deploys) != 0 {
		t.Fatal("a deploy went out")
	}
}

// Place needs the VM installed, the fence held and the network connected.
func TestPlaceNeedsHeldAndConnected(t *testing.T) {
	for name, set := range map[string]func(l *placeLab){
		"tap down": func(l *placeLab) {
			s := statusFixture(t)
			s.Tap = TapDown
			l.writeJSON(StatusFile, s)
		},
		"no proof": func(l *placeLab) {
			s := statusFixture(t)
			s.Proof = nil
			l.writeJSON(StatusFile, s)
		},
		"guest internet stale": func(l *placeLab) {
			s := statusFixture(t)
			s.GuestInternetUp = floatp(fixtureUptime - 200)
			l.writeJSON(StatusFile, s)
		},
		"docker not ready": func(l *placeLab) { l.worker.status.DockerAvailable = false },
		"not installed": func(l *placeLab) {
			if err := os.Remove(l.path(InstallFile)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newPlaceLab(t)
			set(l)
			err := l.place("proxybase", securevm.VM)
			if err == nil || !strings.HasPrefix(err.Error(), i18n.T("go.linuxvm.placeNeedsHeld")) {
				t.Fatalf("Place = %v", err)
			}
			if len(l.worker.deploys) != 0 || len(l.worker.stateCalls) != 0 {
				t.Fatalf("Place asked the worker: %d deploys, state %q", len(l.worker.deploys), l.worker.stateCalls)
			}
		})
	}
}

// Desktop never replaces a container it did not record. With a deploying
// record, the container the guest shows is that deploy's, and Try again
// records it with nothing sent.
func TestPlaceRefusesUnrecordedGuestContainer(t *testing.T) {
	l := newPlaceLab(t)
	id := guestID(12)
	l.worker.state = present(id)
	err := l.place("proxybase", securevm.VM)
	if err == nil || err.Error() != i18n.T("go.linuxvm.otherInVM", "id", id[:12]) {
		t.Fatalf("Place = %v", err)
	}
	if len(l.worker.deploys) != 0 {
		t.Fatal("a deploy went out")
	}
	if _, ok := l.record("proxybase"); ok {
		t.Fatal("a record was written")
	}
	l.put("proxybase", store.PlacementDeploying)
	if err := l.place("proxybase", securevm.VM); err != nil {
		t.Fatalf("Try again: %v", err)
	}
	if rec, _ := l.record("proxybase"); rec.State != store.PlacementPlaced || rec.ContainerID != id || len(l.worker.deploys) != 0 {
		t.Fatalf("Try again: record %+v after %d deploys", rec, len(l.worker.deploys))
	}
	// A worker that cannot check, or names no container, is too old, for a
	// first deploy and for Try again alike. Try again neither settles the
	// record nor resends on such a read.
	for name, st := range map[string]workerapi.DeployTargetState{
		"unchecked":    {},
		"no container": {Checked: true},
		// Only the checked route names a container; a state that names one
		// without the check is still too old to trust.
		"unchecked, naming none": {Container: workerapi.NoContainer},
		"unchecked, exists":      {Exists: true, Container: id},
	} {
		for _, retry := range []bool{false, true} {
			l := newPlaceLab(t)
			if retry {
				l.put("proxybase", store.PlacementDeploying)
			}
			l.worker.state = func(string) (workerapi.DeployTargetState, error) { return st, nil }
			if err := l.place("proxybase", securevm.VM); err == nil || err.Error() != i18n.T("go.linuxvm.workerTooOld") || len(l.worker.deploys) != 0 {
				t.Errorf("%s, retry %v: Place = %v after %d deploys", name, retry, err, len(l.worker.deploys))
			}
			rec, ok := l.record("proxybase")
			if retry && (!ok || rec.State != store.PlacementDeploying || rec.ContainerID != "") {
				t.Errorf("%s, retry: record %+v, %v; want deploying", name, rec, ok)
			}
			if !retry && ok {
				t.Errorf("%s: a record was written: %+v", name, rec)
			}
		}
	}
}

// Only the eight allowlisted earners go in; a removal under way refuses.
func TestPlaceRefusesOthersAndARemovalUnderWay(t *testing.T) {
	l := newPlaceLab(t)
	for _, slug := range []string{"honeygain", "urnetwork", "proxybase-xyz", ""} {
		if err := l.place(slug, securevm.VM); err == nil || err.Error() != i18n.T("go.linuxvm.notAllowed") {
			t.Errorf("%q: Place = %v", slug, err)
		}
	}
	l.put("proxybase", store.PlacementRemoving)
	if err := l.place("proxybase", securevm.VM); err == nil || err.Error() != i18n.T("go.linuxvm.beingRemoved") {
		t.Fatalf("Place = %v", err)
	}
	if len(l.worker.deploys)+len(l.worker.stateCalls) != 0 {
		t.Fatal("the worker was asked")
	}
}

// Out of the VM refuses while a deploy may still finish.
func TestPlaceHostRefusesDeploying(t *testing.T) {
	l := newPlaceLab(t)
	l.put("proxybase", store.PlacementDeploying)
	if err := l.place("proxybase", securevm.Host); err == nil || err.Error() != i18n.T("go.linuxvm.tryAgainFirst") {
		t.Fatalf("Place = %v", err)
	}
	if len(l.worker.removes) != 0 {
		t.Fatal("a DELETE went out")
	}
}

// A DELETE answered 200 with a proxied_error is not done: removing stays.
func TestRemoveKeepsOnProxiedError(t *testing.T) {
	l := newPlaceLab(t)
	l.put("proxybase", store.PlacementPlaced)
	l.worker.remove = func(string) (RemoveReply, error) {
		return RemoveReply{Status: 200, ProxiedError: "a deploy through proxy 2 ran during this removal"}, nil
	}
	err := l.place("proxybase", securevm.Host)
	if err == nil || err.Error() != i18n.T("go.linuxvm.removeIncomplete", "detail", "a deploy through proxy 2 ran during this removal") {
		t.Fatalf("Place = %v", err)
	}
	if rec, _ := l.record("proxybase"); rec.State != store.PlacementRemoving {
		t.Fatalf("record %+v", rec)
	}
	// Any other failure keeps it too.
	l.worker.remove = func(string) (RemoveReply, error) { return RemoveReply{Status: 500}, errors.New("answered 500") }
	if err := l.place("proxybase", securevm.Host); err == nil {
		t.Fatal("a 500 removed the record")
	}
	if rec, _ := l.record("proxybase"); rec.State != store.PlacementRemoving {
		t.Fatalf("record %+v", rec)
	}
}

// The worker answers 404 for any ValueError: a 404 while the state read
// still shows the container keeps removing. So does a done DELETE.
func TestRemove404WhileStateShowsKeeps(t *testing.T) {
	for name, reply := range map[string]func(string) (RemoveReply, error){
		"404":  func(string) (RemoveReply, error) { return RemoveReply{Status: 404}, errors.New("answered 404") },
		"done": func(string) (RemoveReply, error) { return RemoveReply{Status: 200, Removed: true}, nil },
	} {
		t.Run(name, func(t *testing.T) {
			l := newPlaceLab(t)
			l.put("proxybase", store.PlacementPlaced)
			l.worker.remove = reply
			l.worker.state = present(guestID(4))
			if err := l.place("proxybase", securevm.Host); err == nil {
				t.Fatal("Place took the earner out while the guest still shows it")
			}
			if rec, _ := l.record("proxybase"); rec.State != store.PlacementRemoving {
				t.Fatalf("record %+v", rec)
			}
			// An unchecked state read cannot say it is gone either.
			l.worker.state = func(string) (workerapi.DeployTargetState, error) { return workerapi.DeployTargetState{}, nil }
			if err := l.place("proxybase", securevm.Host); err == nil {
				t.Fatal("an unchecked read let the record go")
			}
			if _, ok := l.record("proxybase"); !ok {
				t.Fatal("the record went")
			}
		})
	}
}

// The record goes once a checked state read after the DELETE says absent:
// after a DELETE that is done, or a 404.
func TestRemoveDeletesWhenDoneAndAbsent(t *testing.T) {
	for name, reply := range map[string]func(string) (RemoveReply, error){
		"done": func(string) (RemoveReply, error) { return RemoveReply{Status: 200, Removed: true}, nil },
		"404":  func(string) (RemoveReply, error) { return RemoveReply{Status: 404}, errors.New("answered 404") },
	} {
		t.Run(name, func(t *testing.T) {
			l := newPlaceLab(t)
			l.put("proxybase", store.PlacementPlaced)
			l.worker.remove = reply
			if err := l.place("proxybase", securevm.Host); err != nil {
				t.Fatal(err)
			}
			if rec, ok := l.record("proxybase"); ok {
				t.Fatalf("the record stayed: %+v", rec)
			}
			if !slices.Equal(l.worker.removes, []string{"proxybase"}) {
				t.Fatalf("DELETEs %q", l.worker.removes)
			}
		})
	}
	// With no record and nothing in the guest, there is nothing to remove.
	l := newPlaceLab(t)
	if err := l.place("proxybase", securevm.Host); err != nil || len(l.worker.removes) != 0 {
		t.Fatalf("Place = %v after DELETEs %q", err, l.worker.removes)
	}
}

// An empty listing or one that fails never drops a record: the listing can
// be up to 600 s old.
func TestReconcileNeverDrops(t *testing.T) {
	for name, set := range map[string]func(l *placeLab){
		"empty":  func(l *placeLab) { l.worker.list = []Container{} },
		"failed": func(l *placeLab) { l.worker.listErr = errors.New("docker is down") },
	} {
		t.Run(name, func(t *testing.T) {
			l := newPlaceLab(t)
			l.put("proxybase", store.PlacementPlaced)
			l.put("repocket", store.PlacementDeploying)
			set(l)
			l.status()
			l.now = l.now.Add(WorkerFresh + time.Second)
			l.status()
			for slug, want := range map[string]string{"proxybase": store.PlacementPlaced, "repocket": store.PlacementDeploying} {
				if rec, ok := l.record(slug); !ok || rec.State != want {
					t.Fatalf("%s: record %+v, %v; want %s", slug, rec, ok, want)
				}
			}
		})
	}
}

// The listing alone never adds a record: it can show a container a removal
// just deleted. Only a live, checked state read that shows it does, and at
// most one such read runs per listing.
func TestReconcileAdoptsOnlyAfterLiveCheck(t *testing.T) {
	l := newPlaceLab(t)
	l.worker.list = []Container{{Slug: "proxybase", Name: "cashpilot-proxybase", ContainerID: "0123456789ab", Status: "running"},
		{Slug: "repocket", Name: "cashpilot-repocket", ContainerID: "0123456789ac", Status: "running"}}
	l.status()
	if len(l.worker.stateCalls) != 1 {
		t.Fatalf("state reads %q, want one per listing", l.worker.stateCalls)
	}
	if recs, _ := l.st.ListSecureVMPlacements(); len(recs) != 0 {
		t.Fatalf("the listing alone added %+v", recs)
	}
	id := guestID(5)
	// A read that is not checked proves nothing.
	l.worker.state = func(string) (workerapi.DeployTargetState, error) {
		return workerapi.DeployTargetState{Exists: true, Container: id}, nil
	}
	l.now = l.now.Add(WorkerFresh + time.Second)
	l.status()
	if recs, _ := l.st.ListSecureVMPlacements(); len(recs) != 0 || len(l.worker.stateCalls) != 2 {
		t.Fatalf("an unchecked read added %+v after %q", recs, l.worker.stateCalls)
	}
	l.worker.state = present(id)
	// A cached listing reconciles nothing.
	l.status()
	if len(l.worker.stateCalls) != 2 {
		t.Fatalf("a cached listing asked %q", l.worker.stateCalls)
	}
	l.now = l.now.Add(WorkerFresh + time.Second)
	l.status()
	first := l.worker.stateCalls[2]
	if rec, ok := l.record(first); !ok || rec.State != store.PlacementPlaced || rec.ContainerID != id || rec.InstallID != fixtureInstallID {
		t.Fatalf("record %+v, %v", rec, ok)
	}
	// A slug outside the allowlist is never adopted.
	l = newPlaceLab(t)
	l.worker.list = []Container{{Slug: "honeygain", Name: "cashpilot-honeygain", ContainerID: "0123456789ab"}}
	l.worker.state = present(guestID(6))
	l.status()
	if len(l.worker.stateCalls) != 0 {
		t.Fatalf("honeygain was looked up: %q", l.worker.stateCalls)
	}
}

// A deploying record the guest lists becomes placed only once a live,
// checked state read shows its container. The listing can be 600 s old and
// still show a container a removal deleted, so the listing alone changes
// nothing.
func TestReconcilePromotesDeploying(t *testing.T) {
	l := newPlaceLab(t)
	l.put("proxybase", store.PlacementDeploying)
	l.worker.list = []Container{{Slug: "proxybase", Name: "cashpilot-proxybase", ContainerID: "0123456789ab", Status: "running"}}
	// The guest says absent: the listing is older than the removal.
	l.status()
	if rec, _ := l.record("proxybase"); rec.State != store.PlacementDeploying {
		t.Fatalf("the listing alone promoted %+v", rec)
	}
	if !slices.Equal(l.worker.stateCalls, []string{"proxybase"}) {
		t.Fatalf("state reads %q, want one for proxybase", l.worker.stateCalls)
	}
	id := guestID(7)
	l.worker.state = present(id)
	l.now = l.now.Add(WorkerFresh + time.Second)
	st := l.status()
	if rec, _ := l.record("proxybase"); rec.State != store.PlacementPlaced || rec.ContainerID != id {
		t.Fatalf("record %+v", rec)
	}
	if row := appRow(t, st, "proxybase"); row.Placement != securevm.VM || row.Running != securevm.Yes {
		t.Fatalf("row %+v", row)
	}
}

// A deploy that failed before the worker made anything leaves a deploying
// record. When the proof saw no earner, the fence then reads unproven, as
// the held row asks. Try again still settles it: it resends once the state
// read says the guest has no container, or records the one the guest shows.
func TestTryAgainWhenTheProofSawNoEarner(t *testing.T) {
	setup := func(t *testing.T) *placeLab {
		l := newPlaceLab(t)
		s := statusFixture(t)
		s.Proof.Earners = intp(0)
		l.writeJSON(StatusFile, s)
		if st := l.status(); st.Fence != securevm.FenceHeld {
			t.Fatalf("control: fence %s (%s) with no earner", st.Fence, st.Reason)
		}
		l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
			return workerapi.DeployResult{}, &workerapi.Error{Status: 500, Message: "the pull failed"}
		}
		var may securevm.MayStillRun
		if err := l.place("proxybase", securevm.VM); !errors.As(err, &may) {
			t.Fatalf("Place = %v, want MayStillRun", err)
		}
		if st := l.status(); st.Fence != securevm.FenceUnproven {
			t.Fatalf("fence %s with a deploying record and a proof of no earner", st.Fence)
		}
		return l
	}
	t.Run("resend", func(t *testing.T) {
		l := setup(t)
		id := guestID(8)
		l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
			return workerapi.DeployResult{Status: "deployed", ContainerID: id}, nil
		}
		if err := l.place("proxybase", securevm.VM); err != nil {
			t.Fatalf("Try again: %v", err)
		}
		if rec, _ := l.record("proxybase"); rec.State != store.PlacementPlaced || rec.ContainerID != id || len(l.worker.deploys) != 2 {
			t.Fatalf("record %+v after %d deploys", rec, len(l.worker.deploys))
		}
		if spec := l.worker.deploys[1]; spec.ExpectedContainer != workerapi.NoContainer || spec.ReplaceExisting {
			t.Fatalf("the resend expected %q, replace %v", spec.ExpectedContainer, spec.ReplaceExisting)
		}
	})
	t.Run("settle", func(t *testing.T) {
		l := setup(t)
		id := guestID(9)
		l.worker.state = present(id)
		if err := l.place("proxybase", securevm.VM); err != nil {
			t.Fatalf("Try again: %v", err)
		}
		if rec, _ := l.record("proxybase"); rec.State != store.PlacementPlaced || rec.ContainerID != id || len(l.worker.deploys) != 1 {
			t.Fatalf("record %+v after %d deploys", rec, len(l.worker.deploys))
		}
	})
	// Two deploys failed in the guest, and the proof then saw no earner.
	// Try again on one also reads the other: the guest says absent for
	// both, so neither counts, and the resend goes out.
	t.Run("two deploying records", func(t *testing.T) {
		l := setup(t)
		l.put("repocket", store.PlacementDeploying)
		id := guestID(13)
		l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
			return workerapi.DeployResult{Status: "deployed", ContainerID: id}, nil
		}
		if err := l.place("proxybase", securevm.VM); err != nil {
			t.Fatalf("Try again: %v", err)
		}
		if len(l.worker.deploys) != 2 || l.worker.deploys[1].ExpectedContainer != workerapi.NoContainer {
			t.Fatalf("%d deploys", len(l.worker.deploys))
		}
		if rec, _ := l.record("repocket"); rec.State != store.PlacementDeploying {
			t.Fatalf("the other record changed: %+v", rec)
		}
	})
	// The guest shows the other record's container: it becomes placed and
	// still counts, so the proof that saw no earner refuses the resend.
	t.Run("another deploying record the guest shows", func(t *testing.T) {
		l := setup(t)
		l.put("repocket", store.PlacementDeploying)
		other := guestID(14)
		l.worker.state = func(slug string) (workerapi.DeployTargetState, error) {
			if slug == "repocket" {
				return present(other)(slug)
			}
			return absent(slug)
		}
		err := l.place("proxybase", securevm.VM)
		if err == nil || !strings.HasPrefix(err.Error(), i18n.T("go.linuxvm.placeNeedsHeld")) || len(l.worker.deploys) != 1 {
			t.Fatalf("Try again = %v after %d deploys", err, len(l.worker.deploys))
		}
		if rec, _ := l.record("repocket"); rec.State != store.PlacementPlaced || rec.ContainerID != other {
			t.Fatalf("repocket %+v", rec)
		}
	})
	// A read of the other record that fails or is not checked says
	// nothing: that record still counts, and the resend is refused.
	for name, read := range map[string]func(string) (workerapi.DeployTargetState, error){
		"unchecked": func(string) (workerapi.DeployTargetState, error) { return workerapi.DeployTargetState{}, nil },
		"failed": func(string) (workerapi.DeployTargetState, error) {
			return workerapi.DeployTargetState{}, errors.New("timed out")
		},
	} {
		t.Run("another deploying record, "+name+" read", func(t *testing.T) {
			l := setup(t)
			l.put("repocket", store.PlacementDeploying)
			l.worker.state = func(slug string) (workerapi.DeployTargetState, error) {
				if slug == "repocket" {
					return read(slug)
				}
				return absent(slug)
			}
			err := l.place("proxybase", securevm.VM)
			if err == nil || !strings.HasPrefix(err.Error(), i18n.T("go.linuxvm.placeNeedsHeld")) || len(l.worker.deploys) != 1 {
				t.Fatalf("Try again = %v after %d deploys", err, len(l.worker.deploys))
			}
			if rec, _ := l.record("repocket"); rec.State != store.PlacementDeploying {
				t.Fatalf("repocket %+v", rec)
			}
		})
	}
	// Another earner's record still needs a proof that saw an earner.
	t.Run("another record", func(t *testing.T) {
		l := setup(t)
		l.put("repocket", store.PlacementPlaced)
		err := l.place("proxybase", securevm.VM)
		if err == nil || !strings.HasPrefix(err.Error(), i18n.T("go.linuxvm.placeNeedsHeld")) || len(l.worker.deploys) != 1 {
			t.Fatalf("Try again = %v after %d deploys", err, len(l.worker.deploys))
		}
	})
}

// Every record goes when install.json reads removed, is gone, or is
// another user's; another install's records go when this user installs
// again; an unreadable install.json keeps them. Undo with nothing left
// clears them, and one that left something keeps them.
func TestRecordsClearedOnRemovedGoneOtherInstall(t *testing.T) {
	other := strings.Repeat("cd", 16)
	seed := func(l *placeLab) {
		l.put("proxybase", store.PlacementPlaced)
		if err := l.st.UpsertSecureVMPlacement(store.SecureVMPlacement{Slug: "repocket", State: store.PlacementPlaced, InstallID: other}); err != nil {
			t.Fatal(err)
		}
	}
	count := func(l *placeLab) int {
		recs, err := l.st.ListSecureVMPlacements()
		if err != nil {
			t.Fatal(err)
		}
		return len(recs)
	}
	t.Run("this install keeps its own", func(t *testing.T) {
		l := newPlaceLab(t)
		seed(l)
		l.status()
		if _, ok := l.record("proxybase"); !ok || count(l) != 1 {
			t.Fatalf("%d records, proxybase %v", count(l), ok)
		}
	})
	for name, set := range map[string]func(l *placeLab){
		"removed": func(l *placeLab) {
			in := installFixture(t)
			in.Phase = PhaseRemoved
			l.writeJSON(InstallFile, in)
		},
		"gone": func(l *placeLab) {
			if err := os.Remove(l.path(InstallFile)); err != nil {
				t.Fatal(err)
			}
		},
		"another user's": func(l *placeLab) {
			in := installFixture(t)
			in.OwnerUID = intp(fixtureUID + 1)
			l.writeJSON(InstallFile, in)
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newPlaceLab(t)
			seed(l)
			set(l)
			l.status()
			if n := count(l); n != 0 {
				t.Fatalf("%d records stayed", n)
			}
		})
	}
	t.Run("unreadable keeps them", func(t *testing.T) {
		l := newPlaceLab(t)
		seed(l)
		l.writeFile(InstallFile, "{", 0o644)
		l.status()
		if n := count(l); n != 2 {
			t.Fatalf("%d records", n)
		}
	})
	t.Run("undo", func(t *testing.T) {
		l := newPlaceLab(t)
		l.put("proxybase", store.PlacementPlaced)
		l.next = []run{{stdout: `{"removed": ["the VM"], "kept": [], "left": ["the disk"]}`, exit: 1}}
		if _, err := l.e.Undo(context.Background(), nil); err == nil {
			t.Fatal("an Undo that left something succeeded")
		}
		if count(l) != 1 {
			t.Fatal("an Undo that left something cleared the records")
		}
		l.next = []run{{stdout: `{"removed": ["the VM"], "kept": [], "left": []}`}}
		if _, err := l.e.Undo(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		if count(l) != 0 {
			t.Fatal("a clean Undo kept the records")
		}
	})
}

// query records the package checks UndoPlan runs, and answers from present.
type query struct {
	argvs   [][]string
	present map[string]string // name -> stdout; a name not here exits 1
}

func (q *query) run(_ context.Context, argv []string) ([]byte, int, error) {
	q.argvs = append(q.argvs, slices.Clone(argv))
	out, ok := q.present[argv[len(argv)-1]]
	if !ok {
		return nil, 1, nil
	}
	return []byte(out), 0, nil
}

// The Undo dialog's preview: the earners in the VM, and what remove keeps,
// with desktop_kept's rules. The checks run as the user.
func TestUndoPlanKept(t *testing.T) {
	l := newPlaceLab(t)
	q := &query{present: map[string]string{"qemu-system-x86": "install ok installed", "passt": "deinstall ok config-files", "nftables": "install ok unpacked"}}
	l.e.d.Query = q.run
	in := installFixture(t)
	in.Ledger = Ledger{PkgManager: "apt", Pkgs: []string{"qemu-system-x86", "passt", "nftables", "gone-pkg"}, IPForwardWas: intp(0)}
	l.writeJSON(InstallFile, in)
	l.put("proxybase", store.PlacementPlaced)
	l.worker.list = []Container{{Slug: "repocket", Name: "cashpilot-repocket", ContainerID: "0123456789ab"}}
	plan, err := l.e.UndoPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.Earners, []string{"ProxyBase", "Repocket"}) {
		t.Fatalf("earners %q", plan.Earners)
	}
	want := []string{
		i18n.T("go.linuxvm.kept.forward") + ": sudo sysctl -w net.ipv4.ip_forward=0",
		i18n.T("go.linuxvm.kept.pkgs", "pkgs", "qemu-system-x86 nftables") + ": sudo apt-get remove qemu-system-x86 nftables",
	}
	if !slices.Equal(plan.Kept, want) {
		t.Fatalf("kept %q\nwant %q", plan.Kept, want)
	}
	if len(l.argvs) != 0 {
		t.Fatalf("root calls %q", l.argvs)
	}
	for _, argv := range q.argvs {
		if argv[0] != "dpkg-query" || argv[len(argv)-2] != "--" {
			t.Fatalf("check %q", argv)
		}
	}
	// The policy entry wins over forwarding alone, from the ledger or the
	// marker file; dnf names its kernel modules package.
	in.Ledger = Ledger{PkgManager: "dnf", Pkgs: []string{"qemu-kvm"}, KernelModulesExtra: "kernel-modules-extra", IPForwardWas: intp(0)}
	l.writeJSON(InstallFile, in)
	l.writeFile(ForwardPolicyMarker, "", 0o644)
	q.present = map[string]string{"qemu-kvm": "", "kernel-modules-extra": ""}
	plan, _ = l.e.UndoPlan(context.Background())
	want = []string{
		i18n.T("go.linuxvm.kept.forwardPolicy") + ": sudo sysctl -w net.ipv4.ip_forward=0 && sudo iptables -P FORWARD ACCEPT",
		i18n.T("go.linuxvm.kept.pkgs", "pkgs", "qemu-kvm") + ": sudo dnf remove qemu-kvm",
		i18n.T("go.linuxvm.kept.kmod", "name", "kernel-modules-extra") + ": sudo dnf remove kernel-modules-extra",
	}
	if !slices.Equal(plan.Kept, want) {
		t.Fatalf("kept %q\nwant %q", plan.Kept, want)
	}
	// ip_forward_was null and no policy: nothing about forwarding; pacman.
	if err := os.Remove(l.path(ForwardPolicyMarker)); err != nil {
		t.Fatal(err)
	}
	in.Ledger = Ledger{PkgManager: "pacman", Pkgs: []string{"qemu-base"}}
	l.writeJSON(InstallFile, in)
	q.present = map[string]string{"qemu-base": "qemu-base 9.2"}
	plan, _ = l.e.UndoPlan(context.Background())
	if want := []string{i18n.T("go.linuxvm.kept.pkgs", "pkgs", "qemu-base") + ": sudo pacman -R qemu-base"}; !slices.Equal(plan.Kept, want) {
		t.Fatalf("kept %q", plan.Kept)
	}
	in.Ledger.ForwardPolicySet = true
	l.writeJSON(InstallFile, in)
	if plan, _ = l.e.UndoPlan(context.Background()); !strings.HasPrefix(plan.Kept[0], i18n.T("go.linuxvm.kept.forwardPolicy")) {
		t.Fatalf("kept %q", plan.Kept)
	}
}

// A package name that could pass as an option, or that no package manager
// takes, is never checked and never listed.
func TestUndoPlanSkipsBadPkgName(t *testing.T) {
	l := newPlaceLab(t)
	q := &query{present: map[string]string{"--help": "install ok installed", "-rf": "install ok installed", "Qemu": "install ok installed",
		"qemu;reboot": "install ok installed", "qemu-utils": "install ok installed"}}
	l.e.d.Query = q.run
	in := installFixture(t)
	in.Ledger = Ledger{PkgManager: "apt", Pkgs: []string{"--help", "-rf", "Qemu", "qemu;reboot", "", "qemu-utils"}, KernelModulesExtra: "-x"}
	l.writeJSON(InstallFile, in)
	plan, err := l.e.UndoPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(q.argvs) != 1 || q.argvs[0][len(q.argvs[0])-1] != "qemu-utils" {
		t.Fatalf("checks %q", q.argvs)
	}
	if want := []string{i18n.T("go.linuxvm.kept.pkgs", "pkgs", "qemu-utils") + ": sudo apt-get remove qemu-utils"}; !slices.Equal(plan.Kept, want) {
		t.Fatalf("kept %q", plan.Kept)
	}
}

func appRow(t *testing.T, st securevm.Status, slug string) securevm.App {
	t.Helper()
	for _, a := range st.Apps {
		if a.Slug == slug {
			return a
		}
	}
	t.Fatalf("no row for %s in %+v", slug, st.Apps)
	return securevm.App{}
}

// Each row says where the earner runs: a record or the listing puts it in
// the VM, a deployment here on this computer, else nowhere.
func TestAppRowsShowWhereEachRuns(t *testing.T) {
	l := newPlaceLab(t)
	l.apps = []AppSpec{{Slug: "earnfm", Name: "EarnFM", OnHost: true}, {Slug: "proxybase", Name: "ProxyBase"},
		{Slug: "repocket", Name: "Repocket"}, {Slug: "proxylite", Name: "ProxyLite"}, {Slug: "packetstream", Name: "PacketStream"}}
	l.put("proxybase", store.PlacementDeploying)
	l.put("packetstream", store.PlacementRemoving)
	l.worker.list = []Container{{Slug: "repocket", Name: "cashpilot-repocket", ContainerID: "0123456789ab", Status: "exited"}}
	st := l.status()
	for slug, want := range map[string]struct {
		where             securevm.Placement
		record, detail    string
		installed, runnin securevm.Tri
	}{
		"earnfm":       {where: securevm.Host, installed: securevm.No, runnin: securevm.No},
		"proxybase":    {where: securevm.VM, record: store.PlacementDeploying, detail: i18n.T("go.linuxvm.app.placingStuck"), installed: securevm.No, runnin: securevm.No},
		"packetstream": {where: securevm.VM, record: store.PlacementRemoving, detail: i18n.T("go.linuxvm.app.removing"), installed: securevm.No, runnin: securevm.No},
		"repocket":     {where: securevm.VM, installed: securevm.Yes, runnin: securevm.No},
		"proxylite":    {where: "", installed: securevm.No, runnin: securevm.No},
	} {
		row := appRow(t, st, slug)
		if row.Placement != want.where || row.Record != want.record || row.Detail != want.detail ||
			row.Installed != want.installed || row.Running != want.runnin || !row.CanVM || row.Locked != "" {
			t.Errorf("%s: %+v", slug, row)
		}
	}
	// A listing that cannot be read says unknown, never no.
	l.worker.listErr = errors.New("docker is down")
	l.now = l.now.Add(WorkerFresh + time.Second)
	if row := appRow(t, l.status(), "repocket"); row.Installed != securevm.Unknown || row.Running != securevm.Unknown {
		t.Fatalf("an unread listing: %+v", row)
	}
}

// While install.json says an install or a removal did not finish, the gate
// keeps every allowlisted earner off this computer: each row says so and
// offers no VM.
func TestAppsGateClosedOnUnfinished(t *testing.T) {
	for _, phase := range []string{PhaseInstalling, PhaseRemoving} {
		for _, held := range []bool{true, false} {
			l := newPlaceLab(t)
			in := installFixture(t)
			in.Phase = phase
			l.writeJSON(InstallFile, in)
			l.lockHeld = held
			st := l.status()
			for _, row := range st.Apps {
				if row.CanVM || row.Locked != i18n.T("go.linuxvm.gateClosed") {
					t.Errorf("%s (lock held %v): %+v", phase, held, row)
				}
			}
			if len(st.Apps) != 2 {
				t.Fatalf("%d rows", len(st.Apps))
			}
		}
	}
	l := newPlaceLab(t)
	l.writeFile(InstallFile, "{", 0o644)
	for _, row := range l.status().Apps {
		if row.CanVM || row.Locked != i18n.T("go.linuxvm.gateClosed") {
			t.Errorf("unreadable install.json: %+v", row)
		}
	}
	// The control: a finished install offers the VM.
	l = newPlaceLab(t)
	for _, row := range l.status().Apps {
		if !row.CanVM || row.Locked != "" {
			t.Errorf("ready: %+v", row)
		}
	}
}

// A removal that failed keeps the record removing, and the guest may still
// run the earner. That record counts as an expected earner, as deploying
// and placed do: a proof that saw no earner never reads held over it, and
// no new deploy goes out on such a proof. Once a checked read says absent,
// the record goes and the same proof reads held again.
func TestRemovingRecordCountsAsAnEarner(t *testing.T) {
	l := newPlaceLab(t)
	s := statusFixture(t)
	s.Proof.Earners = intp(0)
	l.writeJSON(StatusFile, s)
	l.worker.list = []Container{}
	l.put("proxybase", store.PlacementPlaced)
	l.worker.remove = func(string) (RemoveReply, error) {
		return RemoveReply{Status: 200, ProxiedError: "a deploy through proxy 2 ran during this removal"}, nil
	}
	if err := l.place("proxybase", securevm.Host); err == nil {
		t.Fatal("a proxied error took the earner out")
	}
	if rec, _ := l.record("proxybase"); rec.State != store.PlacementRemoving {
		t.Fatalf("record %+v", rec)
	}
	if st := Map(l.e.read(context.Background())); st.Fence == securevm.FenceHeld {
		t.Fatalf("a removing record over a proof of no earner reads held (%s)", st.Reason)
	}
	l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
		return workerapi.DeployResult{Status: "deployed", ContainerID: guestID(5)}, nil
	}
	err := l.place("packetstream", securevm.VM)
	if err == nil || !strings.HasPrefix(err.Error(), i18n.T("go.linuxvm.placeNeedsHeld")) || len(l.worker.deploys) != 0 {
		t.Fatalf("Place = %v after %d deploys", err, len(l.worker.deploys))
	}
	// Take out again: the DELETE is done and the guest says absent.
	l.worker.remove = func(string) (RemoveReply, error) { return RemoveReply{Status: 200, Removed: true}, nil }
	if err := l.place("proxybase", securevm.Host); err != nil {
		t.Fatal(err)
	}
	if rec, ok := l.record("proxybase"); ok {
		t.Fatalf("the record stayed: %+v", rec)
	}
	if st := Map(l.e.read(context.Background())); st.Fence != securevm.FenceHeld {
		t.Fatalf("no record and a proof of no earner reads %s (%s)", st.Fence, st.Reason)
	}
}

// faultyPlacements is the lab's store with a clear that can fail and a Get
// that can answer a row of another install.
type faultyPlacements struct {
	*store.Store
	clearErr error
	getRow   *store.SecureVMPlacement
}

func (f faultyPlacements) ClearSecureVMPlacements(keep string) (int64, error) {
	if f.clearErr != nil {
		return 0, f.clearErr
	}
	return f.Store.ClearSecureVMPlacements(keep)
}

func (f faultyPlacements) GetSecureVMPlacement(slug string) (store.SecureVMPlacement, bool, error) {
	if f.getRow != nil && f.getRow.Slug == slug {
		return *f.getRow, true, nil
	}
	return f.Store.GetSecureVMPlacement(slug)
}

// A record of another install is never this install's placement. When the
// records cannot be cleared, Into the VM refuses; when a row of another
// install still reads back, it is no record, so the earner is deployed.
func TestPlaceIgnoresAnotherInstallsRecord(t *testing.T) {
	other := strings.Repeat("cd", 16)
	deployed := func(l *placeLab) {
		l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
			return workerapi.DeployResult{Status: "deployed", ContainerID: guestID(6)}, nil
		}
	}
	t.Run("the clear fails", func(t *testing.T) {
		l := newPlaceLab(t)
		deployed(l)
		if err := l.st.UpsertSecureVMPlacement(store.SecureVMPlacement{Slug: "proxybase", State: store.PlacementPlaced, InstallID: other}); err != nil {
			t.Fatal(err)
		}
		l.e.d.Placements = faultyPlacements{Store: l.st, clearErr: errors.New("database is locked")}
		if err := l.place("proxybase", securevm.VM); err == nil || len(l.worker.deploys) != 0 {
			t.Fatalf("Place = %v after %d deploys", err, len(l.worker.deploys))
		}
	})
	t.Run("a row of another install reads back", func(t *testing.T) {
		l := newPlaceLab(t)
		deployed(l)
		l.e.d.Placements = faultyPlacements{Store: l.st, getRow: &store.SecureVMPlacement{Slug: "proxybase", State: store.PlacementPlaced, InstallID: other}}
		if err := l.place("proxybase", securevm.VM); err != nil || len(l.worker.deploys) != 1 {
			t.Fatalf("Place = %v after %d deploys", err, len(l.worker.deploys))
		}
		rec, ok, err := l.st.GetSecureVMPlacement("proxybase")
		if err != nil || !ok || rec.State != store.PlacementPlaced || rec.InstallID != fixtureInstallID {
			t.Fatalf("record %+v, %v, %v", rec, ok, err)
		}
	})
}

// The Undo dialog lists the last listing only while it is this install's
// and that install is not removed. A listing of an earlier install, kept in
// the engine across Undo and a new install, is never this VM's earners.
func TestUndoPlanDropsAnotherInstallsListing(t *testing.T) {
	ctx := context.Background()
	earners := func(l *placeLab) []string {
		t.Helper()
		plan, err := l.e.UndoPlan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return plan.Earners
	}
	l := newPlaceLab(t)
	l.worker.list = []Container{{Slug: "repocket", Name: "cashpilot-repocket", ContainerID: "0123456789ab"}}
	if got := earners(l); !slices.Equal(got, []string{"Repocket"}) {
		t.Fatalf("control: earners %q", got)
	}
	// The VM stopped: the last listing of this install still counts.
	s := statusFixture(t)
	s.Stopped = true
	l.writeJSON(StatusFile, s)
	if got := earners(l); !slices.Equal(got, []string{"Repocket"}) {
		t.Fatalf("a stopped VM: earners %q", got)
	}
	// Another install, not yet finished.
	in := installFixture(t)
	in.InstallID, in.Phase = strings.Repeat("cd", 16), PhaseInstalling
	l.writeJSON(InstallFile, in)
	if got := earners(l); len(got) != 0 {
		t.Fatalf("another install lists %q", got)
	}
	// Another install, ready, with its VM stopped.
	in.Phase = PhaseReady
	l.writeJSON(InstallFile, in)
	if got := earners(l); len(got) != 0 {
		t.Fatalf("another ready install lists %q", got)
	}
	// This install, removed.
	in = installFixture(t)
	in.Phase = PhaseRemoved
	l.writeJSON(InstallFile, in)
	if got := earners(l); len(got) != 0 {
		t.Fatalf("a removed install lists %q", got)
	}
}

// A worker read that fails keeps the last listing that succeeded, so the
// Undo dialog still names the earners it showed. A listing that succeeds
// replaces it, an empty one too.
func TestUndoPlanKeepsLastListingWhenRefreshFails(t *testing.T) {
	ctx := context.Background()
	earners := func(l *placeLab) []string {
		t.Helper()
		plan, err := l.e.UndoPlan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return plan.Earners
	}
	l := newPlaceLab(t)
	l.worker.list = []Container{{Slug: "repocket", Name: "cashpilot-repocket", ContainerID: "0123456789ab"}}
	if got := earners(l); !slices.Equal(got, []string{"Repocket"}) {
		t.Fatalf("control: earners %q", got)
	}
	l.worker.statusErr = errors.New("the worker did not answer")
	l.now = l.now.Add(WorkerFresh + time.Second)
	if got := earners(l); !slices.Equal(got, []string{"Repocket"}) {
		t.Fatalf("a status read that failed: earners %q", got)
	}
	l.worker.statusErr, l.worker.listErr = nil, errors.New("the listing did not answer")
	l.now = l.now.Add(WorkerFresh + time.Second)
	if got := earners(l); !slices.Equal(got, []string{"Repocket"}) {
		t.Fatalf("a listing that failed: earners %q", got)
	}
	l.worker.listErr, l.worker.list = nil, nil
	l.now = l.now.Add(WorkerFresh + time.Second)
	if got := earners(l); len(got) != 0 {
		t.Fatalf("an empty listing: earners %q", got)
	}
}

// A Place into the VM that runs while the Undo plan is read is listed:
// its record may come only after the read, and Undo deletes its earner too.
func TestUndoPlanListsAPlaceInFlight(t *testing.T) {
	l := newPlaceLab(t)
	entered, release := make(chan struct{}), make(chan struct{})
	l.e.d.HostCopies = func(context.Context) (allow.Scan, error) {
		close(entered)
		<-release
		return allow.Scan{}, nil
	}
	l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
		return workerapi.DeployResult{Status: "deployed", ContainerID: guestID(5)}, nil
	}
	done := make(chan error, 1)
	go func() { done <- l.place("proxybase", securevm.VM) }()
	<-entered
	plan, err := l.e.UndoPlan(context.Background())
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err != nil || !slices.Equal(plan.Earners, []string{"ProxyBase"}) {
		t.Fatalf("UndoPlan during the Place = %+v, %v", plan, err)
	}
}

// A Place into the VM that starts after the Undo plan began to read the
// records, and writes its record and ends before that read is over, is in
// neither the records the plan read nor the slug placing names at the end.
// The plan lists it all the same.
func TestUndoPlanListsAPlaceThatEndsDuringTheRead(t *testing.T) {
	l := newPlaceLab(t)
	l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
		return workerapi.DeployResult{Status: "deployed", ContainerID: guestID(6)}, nil
	}
	s := &listThenWait{Store: l.st, listed: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(s.release) }) }
	t.Cleanup(release)
	l.e.d.Placements = s
	type result struct {
		plan securevm.UndoPlan
		err  error
	}
	got := make(chan result, 1)
	go func() {
		plan, err := l.e.UndoPlan(context.Background())
		got <- result{plan, err}
	}()
	<-s.listed
	if err := l.place("proxybase", securevm.VM); err != nil {
		t.Fatal(err)
	}
	if rec, ok := l.record("proxybase"); !ok || rec.State != store.PlacementPlaced {
		t.Fatalf("record after the Place = %+v, %v", rec, ok)
	}
	release()
	r := <-got
	if r.err != nil || !slices.Equal(r.plan.Earners, []string{"ProxyBase"}) {
		t.Fatalf("UndoPlan around the Place = %+v, %v", r.plan, r.err)
	}
}

// listThenWait is the lab's store whose first list of records returns its
// rows only once release closes, so a Place can write its record after
// that list read the rows. Every later list returns at once.
type listThenWait struct {
	*store.Store
	waited          atomic.Bool
	listed, release chan struct{}
}

func (s *listThenWait) ListSecureVMPlacements() ([]store.SecureVMPlacement, error) {
	recs, err := s.Store.ListSecureVMPlacements()
	if s.waited.CompareAndSwap(false, true) {
		close(s.listed)
		<-s.release
	}
	return recs, err
}

// Records that cannot be read make the Undo plan an error, so the page
// keeps Yes off rather than show a list with no earners.
func TestUndoPlanRecordsUnreadable(t *testing.T) {
	ctx := context.Background()
	t.Run("the list fails", func(t *testing.T) {
		l := newPlaceLab(t)
		l.put("proxybase", store.PlacementPlaced)
		l.e.d.Placements = unlistablePlacements{Store: l.st}
		if plan, err := l.e.UndoPlan(ctx); err == nil {
			t.Fatalf("UndoPlan = %+v with no error", plan)
		}
	})
	t.Run("the clear of another install's rows fails", func(t *testing.T) {
		l := newPlaceLab(t)
		l.put("proxybase", store.PlacementPlaced)
		if err := l.st.UpsertSecureVMPlacement(store.SecureVMPlacement{Slug: "repocket", State: store.PlacementPlaced, InstallID: strings.Repeat("cd", 16)}); err != nil {
			t.Fatal(err)
		}
		l.e.d.Placements = faultyPlacements{Store: l.st, clearErr: errors.New("database is locked")}
		if plan, err := l.e.UndoPlan(ctx); err == nil {
			t.Fatalf("UndoPlan = %+v with no error", plan)
		}
	})
	t.Run("no records", func(t *testing.T) {
		l := newPlaceLab(t)
		if plan, err := l.e.UndoPlan(ctx); err != nil || len(plan.Earners) != 0 {
			t.Fatalf("UndoPlan = %+v, %v", plan, err)
		}
	})
}

// unlistablePlacements is the lab's store whose list of records fails.
type unlistablePlacements struct{ *store.Store }

func (unlistablePlacements) ListSecureVMPlacements() ([]store.SecureVMPlacement, error) {
	return nil, errors.New("database is locked")
}

// After Out of the VM, the worker's listing can still show the removed
// container for up to 600 s. The page shows the earner as running nowhere
// all the same, and the fence counts no earner for it. A container with
// another id, as a late deploy makes, still shows and is adopted.
func TestOutOfTheVMShowsRunningNowhereWithAStaleListing(t *testing.T) {
	gone := guestID(7)
	setup := func(t *testing.T) *placeLab {
		l := newPlaceLab(t)
		s := statusFixture(t)
		s.Proof.Earners = intp(0)
		l.writeJSON(StatusFile, s)
		if err := l.st.UpsertSecureVMPlacement(store.SecureVMPlacement{Slug: "proxybase", State: store.PlacementPlaced, InstallID: fixtureInstallID, ContainerID: gone}); err != nil {
			t.Fatal(err)
		}
		l.worker.list = []Container{{Slug: "proxybase", Name: "cashpilot-proxybase", Status: "running", ContainerID: gone[:12]}}
		l.worker.remove = func(string) (RemoveReply, error) { return RemoveReply{Status: 200, Removed: true}, nil }
		if err := l.place("proxybase", securevm.Host); err != nil {
			t.Fatal(err)
		}
		return l
	}
	nowhere := func(t *testing.T, l *placeLab, when string) {
		t.Helper()
		st := l.status()
		row := appRow(t, st, "proxybase")
		if row.Placement == securevm.VM || row.Installed != securevm.No || row.Running != securevm.No {
			t.Fatalf("%s: row %+v", when, row)
		}
		if st.Fence != securevm.FenceHeld {
			t.Fatalf("%s: fence %s (%s)", when, st.Fence, st.Reason)
		}
	}
	t.Run("the removed id stays hidden", func(t *testing.T) {
		l := setup(t)
		nowhere(t, l, "cached listing")
		l.now = l.now.Add(WorkerFresh + time.Second)
		nowhere(t, l, "the worker's stale listing")
		if plan, _ := l.e.UndoPlan(context.Background()); len(plan.Earners) != 0 {
			t.Fatalf("Undo lists %q", plan.Earners)
		}
	})
	// A fresh listing read while the note holds still keeps the container
	// in the cache. Into the VM again with the same id then reads running
	// in the VM at once, from that cached listing.
	t.Run("a fresh listing during the note, then a redeploy with the same id", func(t *testing.T) {
		l := setup(t)
		l.now = l.now.Add(WorkerFresh + time.Second)
		nowhere(t, l, "a fresh listing during the note")
		l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
			return workerapi.DeployResult{Status: "deployed", ContainerID: gone}, nil
		}
		if err := l.place("proxybase", securevm.VM); err != nil {
			t.Fatal(err)
		}
		l.worker.state = present(gone)
		if row := appRow(t, l.status(), "proxybase"); row.Placement != securevm.VM || row.Running != securevm.Yes {
			t.Fatalf("cached listing: row %+v", row)
		}
	})
	t.Run("another id shows and is adopted", func(t *testing.T) {
		l := setup(t)
		late := guestID(12)
		l.worker.list = []Container{{Slug: "proxybase", Name: "cashpilot-proxybase", Status: "running", ContainerID: late[:12]}}
		l.worker.state = present(late)
		l.now = l.now.Add(WorkerFresh + time.Second)
		if row := appRow(t, l.status(), "proxybase"); row.Placement != securevm.VM || row.Running != securevm.Yes {
			t.Fatalf("a late deploy's container: row %+v", row)
		}
		if rec, ok := l.record("proxybase"); !ok || rec.State != store.PlacementPlaced || rec.ContainerID != late {
			t.Fatalf("record %+v, %v", rec, ok)
		}
	})
	// Into the VM again while the worker's listing still shows the removed
	// container: the deploy that succeeded ends the note, so the row reads
	// running in the VM at once, not nowhere for up to 600 s. With the same
	// id, a note left behind would hide the earner for good, since every
	// fresh listing would show that id.
	for name, id := range map[string]string{"a redeploy ends the note": guestID(13), "a redeploy with the same id ends the note": gone} {
		t.Run(name, func(t *testing.T) {
			l := setup(t)
			l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
				return workerapi.DeployResult{Status: "deployed", ContainerID: id}, nil
			}
			if err := l.place("proxybase", securevm.VM); err != nil {
				t.Fatal(err)
			}
			l.worker.state = present(id)
			for _, when := range []string{"cached listing", "the worker's stale listing"} {
				if row := appRow(t, l.status(), "proxybase"); row.Placement != securevm.VM || row.Running != securevm.Yes {
					t.Fatalf("%s: row %+v", when, row)
				}
				l.now = l.now.Add(WorkerFresh + time.Second)
			}
			if rec, ok := l.record("proxybase"); !ok || rec.State != store.PlacementPlaced || rec.ContainerID != id {
				t.Fatalf("record %+v, %v", rec, ok)
			}
		})
	}
	t.Run("the note goes once a listing drops the id", func(t *testing.T) {
		l := setup(t)
		l.worker.list = []Container{}
		l.now = l.now.Add(WorkerFresh + time.Second)
		nowhere(t, l, "a listing without it")
		l.worker.list = []Container{{Slug: "proxybase", Name: "cashpilot-proxybase", Status: "running", ContainerID: gone[:12]}}
		l.now = l.now.Add(WorkerFresh + time.Second)
		if row := appRow(t, l.status(), "proxybase"); row.Placement != securevm.VM {
			t.Fatalf("the id came back but the row reads %+v", row)
		}
	})
	// Another poll's listing, newer and without the id, ends the note while
	// Place's own read still runs. That read's listing, asked for while the
	// note held, still hides the id, so the fence counts no earner for it
	// and Place goes on.
	t.Run("a note another poll ends during Place's read", func(t *testing.T) {
		l := setup(t)
		ps := &notedPlacements{Store: l.st}
		ps.during = func() {
			l.e.mu.Lock()
			l.e.pruneGone(fixtureInstallID, []Container{}, l.e.d.Now())
			l.e.mu.Unlock()
		}
		l.e.d.Placements = ps
		l.now = l.now.Add(WorkerFresh + time.Second)
		l.worker.deploy = func(context.Context, string) (workerapi.DeployResult, error) {
			return workerapi.DeployResult{Status: "deployed", ContainerID: guestID(14)}, nil
		}
		// The second list of records in Place's read is askWorker's, after
		// its listing.
		ps.fireAt.Store(2)
		if err := l.place("proxybase", securevm.VM); err != nil {
			t.Fatal(err)
		}
		if ps.fired.Load() != 1 {
			t.Fatalf("the other poll ran %d times", ps.fired.Load())
		}
	})
}

// notedPlacements is the lab's store that runs during on the fireAt-th
// list of records since fireAt was set, as another poll would act then.
type notedPlacements struct {
	*store.Store
	during func()
	calls  atomic.Int32
	fireAt atomic.Int32
	fired  atomic.Int32
}

func (p *notedPlacements) ListSecureVMPlacements() ([]store.SecureVMPlacement, error) {
	if at := p.fireAt.Load(); at > 0 && p.calls.Add(1) == at {
		p.during()
		p.fired.Add(1)
	}
	return p.Store.ListSecureVMPlacements()
}

// A listing asked for before Out of the VM noted its container, and
// superseded by a newer listing that still shows it, ends no note. The id
// stays hidden from the cached listing, from UndoPlan and from fresh
// listings that still show it.
func TestASupersededListingKeepsTheNote(t *testing.T) {
	l := newPlaceLab(t)
	gone := guestID(7)
	var mu sync.Mutex
	now := l.now
	setNow := func(d time.Duration) { mu.Lock(); now = l.now.Add(d); mu.Unlock() }
	l.e.d.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	held := &heldListWorker{fakeWorker: l.worker, entered: make(chan struct{}), release: make(chan struct{})}
	l.e.d.Worker = func(Target, string, int) Worker { return held }
	done := make(chan Readings, 1)
	go func() { done <- l.e.read(context.Background()) }()
	<-held.entered
	setNow(time.Second)
	l.worker.list = []Container{{Slug: "proxybase", Name: "cashpilot-proxybase", Status: "running", ContainerID: gone[:12]}}
	if r := l.e.read(context.Background()); len(r.Listing) != 1 {
		t.Fatalf("the newer listing reads %+v", r.Listing)
	}
	l.e.noteGone(fixtureInstallID, "proxybase", gone)
	if r := l.e.read(context.Background()); len(r.Listing) != 0 {
		t.Fatalf("the note does not hide the id: %+v", r.Listing)
	}
	close(held.release)
	if r := <-done; !r.ListingOK || len(r.Listing) != 0 {
		t.Fatalf("the older listing reads %+v, ok %v", r.Listing, r.ListingOK)
	}
	setNow(3 * time.Second)
	if r := l.e.read(context.Background()); len(r.Listing) != 0 || r.Managed != 0 {
		t.Fatalf("a superseded listing ended the note: %+v", r.Listing)
	}
	if plan, err := l.e.UndoPlan(context.Background()); err != nil || len(plan.Earners) != 0 {
		t.Fatalf("UndoPlan = %+v, %v", plan, err)
	}
	setNow(WorkerFresh + 2*time.Second)
	if r := l.e.read(context.Background()); !r.ListingOK || len(r.Listing) != 0 {
		t.Fatalf("a fresh listing that still shows the id reads %+v", r.Listing)
	}
}

// A read served from the cache filters the cached listing with the notes
// as they were when it took that listing. Another read that stores a newer
// listing and ends the note in between does not bring the removed
// container back into this read's facts.
func TestACachedReadKeepsTheNoteOfItsListing(t *testing.T) {
	l := newPlaceLab(t)
	gone := guestID(7)
	l.worker.list = []Container{{Slug: "proxybase", Name: "cashpilot-proxybase", Status: "running", ContainerID: gone[:12]}}
	if r := l.e.read(context.Background()); len(r.Listing) != 1 || r.Managed != 1 {
		t.Fatalf("control: the listing reads %+v, managed %d", r.Listing, r.Managed)
	}
	l.e.noteGone(fixtureInstallID, "proxybase", gone)
	l.worker.list = []Container{}
	l.e.afterCacheRead = func() {
		l.e.afterCacheRead = nil
		l.now = l.now.Add(WorkerFresh + time.Second)
		if r := l.e.read(context.Background()); !r.ListingOK || len(r.Listing) != 0 {
			t.Errorf("the newer listing reads %+v, ok %v", r.Listing, r.ListingOK)
		}
	}
	if r := l.e.read(context.Background()); !r.ListingOK || len(r.Listing) != 0 || r.Managed != 0 {
		t.Fatalf("the cached read brought the removed container back: %+v, managed %d", r.Listing, r.Managed)
	}
}

// UndoPlan filters lastList with the notes as they were when it took that
// listing. A read that stores a newer listing and ends the note in between
// does not put the removed earner back in the plan.
func TestUndoPlanKeepsTheNoteOfItsListing(t *testing.T) {
	l := newPlaceLab(t)
	gone := guestID(7)
	l.worker.list = []Container{{Slug: "proxybase", Name: "cashpilot-proxybase", Status: "running", ContainerID: gone[:12]}}
	if plan, err := l.e.UndoPlan(context.Background()); err != nil || !slices.Equal(plan.Earners, []string{"ProxyBase"}) {
		t.Fatalf("control: UndoPlan = %+v, %v", plan, err)
	}
	l.e.noteGone(fixtureInstallID, "proxybase", gone)
	l.e.afterUndoList = func() {
		l.e.afterUndoList = nil
		// What a read does with a newer listing that no longer shows it.
		l.e.mu.Lock()
		defer l.e.mu.Unlock()
		at := l.now.Add(time.Second)
		l.e.lastList, l.e.lastListAt = []Container{}, at
		l.e.pruneGone(fixtureInstallID, l.e.lastList, at)
		if len(l.e.gone) != 0 {
			t.Errorf("the newer listing kept the note %+v", l.e.gone)
		}
	}
	if plan, err := l.e.UndoPlan(context.Background()); err != nil || len(plan.Earners) != 0 {
		t.Fatalf("UndoPlan = %+v, %v", plan, err)
	}
}

// heldListWorker is the lab's worker whose first listing waits for the
// test, after it says the call came in, and then finds nothing.
type heldListWorker struct {
	*fakeWorker
	entered, release chan struct{}
	once             sync.Once
}

func (h *heldListWorker) Containers(ctx context.Context) ([]Container, error) {
	first := false
	h.once.Do(func() { first = true })
	if !first {
		return h.fakeWorker.Containers(ctx)
	}
	close(h.entered)
	<-h.release
	return []Container{}, nil
}
