package runtime

import (
	"archive/tar"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// fakeDocker is a stand-in Docker daemon that records the calls a deploy makes. It
// exists because the order of those calls is the whole behaviour under test and it
// is invisible from Deploy's return value: a deploy that fails and a deploy that
// fails AFTER destroying the running container return the same error.
type fakeDocker struct {
	mu       sync.Mutex
	calls    []string
	pullFail bool
	// initImage makes the pulled image report /sbin/init as its main process,
	// the shape of a systemd image.
	initImage bool
	// imageConfig, when set, is the Config the pulled image reports, in place of
	// the plain one above.
	imageConfig map[string]any
	// createRefusal and startRefusal make the daemon refuse that step with this
	// message, the way Docker refuses a host port another container holds.
	createRefusal string
	startRefusal  string
	// liveLabels, when set, makes the container already holding the deploy's name
	// carry these labels, so a test can say whose container it is.
	liveLabels map[string]string
	// liveMounts, with liveLabels, gives the live container these mounts.
	liveMounts []map[string]any
	// inspectStatus, when set, makes the container inspect answer with this HTTP
	// status and an error body: 404 is "no such container", 500 a daemon failure.
	inspectStatus int
	createBody    []byte
	// removeQueries is the query string of each container removal, so a test can
	// tell whether anonymous volumes went with it (v=1).
	removeQueries []string

	// The LAN fence (lanfence.go). Every request for the helper container is answered
	// here and recorded with a "FENCE " prefix, so the assertions above about the
	// earner's own container never see it.
	//
	// fenceOutput is what the helper prints; empty is a fence applied cleanly.
	fenceOutput string
	// fenceExit is the helper's exit status.
	fenceExit int
	// earners is what the managed-container list answers.
	earners []map[string]any
	// fenceNet is the network the fake holds under cashpilot-isolated, nil for none.
	// netOptions overrides the options it is created with, to model a runtime that
	// ignores the bridge name.
	fenceNet   map[string]any
	netOptions map[string]string
	// fenceCreate is the last helper create body.
	fenceCreate []byte
	// podman makes /version name the Podman engine.
	podman bool
	// helperInspect answers the inspects of the helper's name in turn; once it runs
	// out, the name is free (404). Nil keeps the plain answer.
	helperInspect []map[string]any
	// helperConflicts makes that many helper creates fail on the name.
	helperConflicts int
	// helperCreates counts helper creates.
	helperCreates int
	// tunnelFiles are the secret files each container's archive answers, by
	// container ID; a container or file not here answers 404.
	tunnelFiles map[string]map[string]string
	// infoName, when set, is the machine name /info answers (the GPU grant reads
	// it to tell a daemon on this kernel from one in a VM).
	infoName string
}

const fenceAppliedOutput = `{"backend":"nft","ok":true,"changed":true,"error":"","present":true,"matches":true,"counters":{"host":0}}`

// fenceNetwork answers like the daemon's network inspect for cashpilot-isolated.
func (f *fakeDocker) fenceNetwork(labelled bool, options map[string]string) map[string]any {
	labels := map[string]string{}
	if labelled {
		labels[fenceLabel] = fenceLabelValue
	}
	return map[string]any{
		"Name": FenceNetwork, "Id": "fencenet", "Driver": "bridge",
		"Options": options, "Labels": labels,
		"IPAM":       map[string]any{"Config": []map[string]any{{"Subnet": "172.30.0.0/16", "Gateway": "172.30.0.1"}}},
		"Containers": map[string]any{},
	}
}

// muxStdout frames text as one stdout record of Docker's multiplexed log stream.
func muxStdout(text string) []byte {
	header := []byte{1, 0, 0, 0, byte(len(text) >> 24), byte(len(text) >> 16), byte(len(text) >> 8), byte(len(text))}
	return append(header, text...)
}

// serveFence answers the fence's requests. It reports whether it did.
func (f *fakeDocker) serveFence(w http.ResponseWriter, r *http.Request, path string) bool {
	w.Header().Set("Content-Type", "application/json")
	isHelper := strings.Contains(path, "/containers/fence/") || path == "/containers/fence" || strings.Contains(path, "/containers/"+fenceHelperName) ||
		(path == "/containers/create" && r.URL.Query().Get("name") == fenceHelperName)
	switch {
	case isHelper:
		f.record("FENCE " + r.Method + " " + path)
		switch {
		case r.Method == http.MethodGet && path == "/containers/"+fenceHelperName+"/json" && f.helperInspect != nil:
			f.mu.Lock()
			var next map[string]any
			if len(f.helperInspect) > 0 {
				next, f.helperInspect = f.helperInspect[0], f.helperInspect[1:]
			}
			f.mu.Unlock()
			if next == nil {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such container: " + fenceHelperName})
				return true
			}
			_ = json.NewEncoder(w).Encode(next)
		case path == "/containers/create":
			body, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.fenceCreate = body
			f.helperCreates++
			conflict := f.helperConflicts > 0
			if conflict {
				f.helperConflicts--
			}
			f.mu.Unlock()
			if conflict {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "Conflict. The container name \"/" + fenceHelperName + "\" is already in use"})
				return true
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "fence", "Warnings": []string{}})
		case strings.HasSuffix(path, "/wait"):
			_ = json.NewEncoder(w).Encode(map[string]any{"StatusCode": f.fenceExit})
		case strings.HasSuffix(path, "/logs"):
			w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
			out := f.fenceOutput
			if out == "" {
				out = fenceAppliedOutput
			}
			if r.URL.Query().Get("stdout") != "1" {
				out = "Traceback: helper failed"
			}
			_, _ = w.Write(muxStdout(out + "\n"))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
		return true
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/archive"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/archive")
		name := strings.TrimPrefix(r.URL.Query().Get("path"), tunnelSecretDir+"/")
		f.record("GET " + path + " " + name)
		f.mu.Lock()
		content, ok := f.tunnelFiles[id][name]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Could not find the file"})
			return true
		}
		stat, _ := json.Marshal(map[string]any{"name": name, "size": len(content), "mode": 0o400})
		w.Header().Set("X-Docker-Container-Path-Stat", base64.StdEncoding.EncodeToString(stat))
		w.Header().Set("Content-Type", "application/x-tar")
		tw := tar.NewWriter(w)
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o400, Size: int64(len(content))})
		_, _ = tw.Write([]byte(content))
		_ = tw.Close()
		return true
	case r.Method == http.MethodGet && path == "/version" && f.podman:
		f.record("GET /version")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Platform":   map[string]string{"Name": "linux/amd64/fedora-41"},
			"Components": []map[string]any{{"Name": "Podman Engine", "Version": "5.4.0"}},
			"Version":    "5.4.0", "ApiVersion": "1.41",
		})
		return true
	case r.Method == http.MethodGet && path == "/containers/json":
		f.record("GET /containers/json")
		list := f.earners
		var filters map[string]map[string]bool
		_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters)
		if networks := filters["network"]; len(networks) > 0 {
			list = nil
			for _, c := range f.earners {
				settings, _ := c["NetworkSettings"].(map[string]any)
				attached, _ := settings["Networks"].(map[string]any)
				for name, endpoint := range attached {
					fields, _ := endpoint.(map[string]any)
					id, _ := fields["NetworkID"].(string)
					if networks[name] || networks[id] {
						list = append(list, c)
						break
					}
				}
			}
		}
		if list == nil {
			list = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(list)
		return true
	case r.Method == http.MethodGet && path == "/networks":
		f.record("GET /networks")
		list := []map[string]any{}
		f.mu.Lock()
		if f.fenceNet != nil && len(f.fenceNet["Labels"].(map[string]string)) > 0 {
			list = append(list, f.fenceNet)
		}
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(list)
		return true
	case r.Method == http.MethodPost && path == "/networks/create":
		f.record("POST /networks/create")
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Options map[string]string
		}
		_ = json.Unmarshal(body, &req)
		options := req.Options
		if f.netOptions != nil {
			options = f.netOptions
		}
		f.mu.Lock()
		f.fenceNet = f.fenceNetwork(true, options)
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"Id": "fencenet"})
		return true
	case r.Method == http.MethodGet && (path == "/networks/"+FenceNetwork || path == "/networks/fencenet"):
		f.record("GET " + path)
		f.mu.Lock()
		net := f.fenceNet
		f.mu.Unlock()
		if net == nil {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "network not found"})
			return true
		}
		_ = json.NewEncoder(w).Encode(net)
		return true
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/networks/"):
		f.record("DELETE " + path)
		f.mu.Lock()
		f.fenceNet = nil
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}

func (f *fakeDocker) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeDocker) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeDocker) removedAContainer() bool {
	for _, call := range f.recorded() {
		if strings.HasPrefix(call, "DELETE /containers/") {
			return true
		}
	}
	return false
}

// start brings up the fake and points the environment-based client at it, so
// Deploy's own dockerClient() reaches it with no seam added to production code.
func (f *fakeDocker) start(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Strip the negotiated /v1.xx prefix so assertions read like the API.
		path := r.URL.Path
		if i := strings.Index(path[1:], "/"); i >= 0 && strings.HasPrefix(path, "/v1.") {
			path = path[i+1:]
		}
		w.Header().Set("Api-Version", "1.51")
		w.Header().Set("Ostype", "linux")
		if f.serveFence(w, r, path) {
			return
		}
		switch {
		case path == "/_ping":
			w.WriteHeader(http.StatusOK)
		case f.infoName != "" && path == "/info":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"Name": f.infoName, "OSType": "linux", "Runtimes": map[string]any{"runc": map[string]any{}}})
		case r.Method == http.MethodGet && strings.HasSuffix(path, setAsideSuffix+"/json"):
			// Nothing is ever set aside here: the name a deploy sets the old container
			// aside under is free.
			f.record("GET " + path)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such container"})
		case f.inspectStatus != 0 && r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			f.record("GET " + path)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(f.inspectStatus)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "inspect answered " + http.StatusText(f.inspectStatus)})
		case f.liveLabels != nil && r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			f.record("GET " + path)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "live", "Config": map[string]any{"Labels": f.liveLabels}, "Mounts": f.liveMounts})
		case path == "/images/create":
			f.record("POST /images/create")
			if f.pullFail {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "pull refused by the fake registry"})
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"Pulled"}` + "\n"))
		case strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
			f.record("GET /images/json")
			cmd := []string{"entrypoint"}
			if f.initImage {
				cmd = []string{"/sbin/init"}
			}
			config := map[string]any{"Cmd": cmd}
			if f.imageConfig != nil {
				config = f.imageConfig
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "sha256:image", "Config": config})
		case path == "/containers/create":
			f.record("POST /containers/create")
			body, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.createBody = body
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if f.createRefusal != "" {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": f.createRefusal})
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "deadbeef", "Warnings": []string{}})
		case strings.HasSuffix(path, "/start"):
			f.record("POST " + path)
			if f.startRefusal != "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": f.startRefusal})
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.HasPrefix(path, "/containers/"):
			f.record("DELETE " + path)
			f.mu.Lock()
			f.removeQueries = append(f.removeQueries, r.URL.RawQuery)
			f.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/") && strings.HasSuffix(path, "/json"):
			// The container holding the name, with no labels: one made by hand.
			f.record("GET " + path)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"Id":"live"}`))
		default:
			f.record(r.Method + " " + path)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)

	t.Setenv("DOCKER_HOST", "tcp://"+strings.TrimPrefix(srv.URL, "http://"))
	t.Setenv("DOCKER_TLS_VERIFY", "")
	t.Setenv("DOCKER_CERT_PATH", "")
	t.Setenv("DOCKER_API_VERSION", "")
}

func deploySpec(slug string) DeploySpec {
	return DeploySpec{
		Slug: slug,
		Service: catalog.Service{
			Name: "Orderly",
			Docker: catalog.DockerConfig{
				Image: "example/orderly@sha256:0000000000000000000000000000000000000000000000000000000000000000",
			},
		},
	}
}

// THE RULE: a deploy that cannot succeed must leave the running container alone.
//
// A redeploy removes cashpilot-<slug> before creating its replacement, and the
// removal used to happen first. Anything that failed afterwards — a blocked device,
// a malformed mem_limit, a typo'd port, a registry that would not serve the image —
// therefore took down an earner that was working a second earlier and put nothing in
// its place. The user asked for a redeploy and got an uninstall.
//
// The positive control is the happy path below: the same fake daemon proves the
// removal really does happen when the deploy can go through, so "no DELETE" means
// the deploy stopped early and not that the assertion cannot fire.
func TestDeployLeavesTheRunningContainerAloneWhenItCannotSucceed(t *testing.T) {
	cases := []struct {
		name      string
		mutate    func(*DeploySpec)
		pullFail  bool
		wantErr   string
		initImage bool
	}{
		{
			name:    "device outside the ceiling",
			mutate:  func(s *DeploySpec) { s.Service.Docker.Devices = []string{"/dev/mem"} },
			wantErr: "/dev/mem",
		},
		{
			name:    "device with no host path",
			mutate:  func(s *DeploySpec) { s.Service.Docker.Devices = []string{":/dev/net/tun"} },
			wantErr: "no host path",
		},
		{
			name:    "malformed memory limit",
			mutate:  func(s *DeploySpec) { s.Service.Docker.Resources.MemLimit = "768 megabytes" },
			wantErr: "mem_limit",
		},
		{
			name:    "unparseable port mapping",
			mutate:  func(s *DeploySpec) { s.Service.Docker.Ports = []string{"8080:notaport"} },
			wantErr: "notaport",
		},
		{
			name:     "the image cannot be pulled",
			mutate:   func(s *DeploySpec) {},
			pullFail: true,
			wantErr:  "pull refused",
		},
		{
			name:      "the image boots an init system",
			mutate:    func(s *DeploySpec) {},
			initImage: true,
			wantErr:   "init system",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeDocker{pullFail: tc.pullFail, initImage: tc.initImage}
			fake.start(t)

			spec := deploySpec("orderly")
			tc.mutate(&spec)

			_, err := (&DockerProvider{}).Deploy(context.Background(), slughold.MintForTest(spec.Slug), spec, nil)
			if err == nil {
				t.Fatal("the deploy succeeded; this case is supposed to fail before anything is created")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q does not mention %q, so it may be failing for another reason", err, tc.wantErr)
			}
			if fake.removedAContainer() {
				t.Errorf("a deploy that failed with %v removed the running container first (calls: %v)", err, fake.recorded())
			}
			for _, call := range fake.recorded() {
				if strings.HasPrefix(call, "POST /containers/create") {
					t.Errorf("a deploy that failed still created a container (calls: %v)", fake.recorded())
				}
			}
		})
	}
}

// The positive control: a deploy that CAN succeed still replaces the old container,
// still pulls, and does it in this order: pull, set the old one aside (stop, rename),
// create and start the new one, and only then remove the old one. Without this, the
// assertions above would pass against a Deploy that had simply stopped touching
// anything.
func TestDeployStillReplacesTheContainerOnTheHappyPath(t *testing.T) {
	fake := &fakeDocker{}
	fake.start(t)

	info, err := (&DockerProvider{}).Deploy(context.Background(), slughold.MintForTest(deploySpec("orderly").Slug), deploySpec("orderly"), nil)
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	if info.ContainerID != "deadbeef" || info.Name != containerName("orderly") {
		t.Fatalf("Deploy returned %+v", info)
	}

	calls := fake.recorded()
	order := []string{"POST /images/create", "POST /containers/live/stop", "POST /containers/live/rename", "POST /containers/create", "POST /containers/deadbeef/start", "DELETE /containers/live"}
	last := -1
	for _, want := range order {
		i := slices.Index(calls, want)
		if i < 0 || i < last {
			t.Fatalf("expected %v in that order, got %v", order, calls)
		}
		last = i
	}
}

// THE RULE: a deploy replaces only its own container. Copy 2 of "foo" and copy 1 of a
// service slugged "foo-2" are both cashpilot-foo-2; a deploy of one must not stop the
// other and take its name. The second case is the positive control: the same fake,
// with the container labelled as this service, is replaced as before.
func TestDeployRefusesToReplaceAnotherServicesContainer(t *testing.T) {
	fake := &fakeDocker{liveLabels: map[string]string{LabelService: "orderly", LabelInstance: "2"}}
	fake.start(t)
	_, err := (&DockerProvider{}).Deploy(context.Background(), slughold.MintForTest(deploySpec("orderly-2").Slug), deploySpec("orderly-2"), nil)
	if err == nil || !strings.Contains(err.Error(), "already belongs to orderly (copy 2)") {
		t.Fatalf("Deploy error = %v, want a refusal naming the owner", err)
	}
	if fake.removedAContainer() {
		t.Fatalf("the other service's container was removed (calls: %v)", fake.recorded())
	}

	own := &fakeDocker{liveLabels: map[string]string{LabelService: "orderly"}}
	own.start(t)
	if _, err := (&DockerProvider{}).Deploy(context.Background(), slughold.MintForTest(deploySpec("orderly").Slug), deploySpec("orderly"), nil); err != nil {
		t.Fatalf("redeploy over its own container: %v", err)
	}
	if !own.removedAContainer() {
		t.Fatalf("its own container was not replaced (calls: %v)", own.recorded())
	}
}

// THE RULE: an inspect that fails for any reason but "no such container" stops the
// deploy. Without it the ownership check is skipped and the forced removal below it
// takes whatever holds the name, another service's container included. The 404 case
// is the positive control: a first deploy, where nothing holds the name, still runs.
func TestDeployStopsWhenTheContainerCannotBeInspected(t *testing.T) {
	fake := &fakeDocker{inspectStatus: http.StatusInternalServerError}
	fake.start(t)
	if _, err := (&DockerProvider{}).Deploy(context.Background(), slughold.MintForTest(deploySpec("orderly").Slug), deploySpec("orderly"), nil); err == nil {
		t.Fatalf("Deploy succeeded although the existing container could not be inspected")
	}
	if fake.removedAContainer() {
		t.Fatalf("a container nobody could inspect was removed (calls: %v)", fake.recorded())
	}

	fresh := &fakeDocker{inspectStatus: http.StatusNotFound}
	fresh.start(t)
	if _, err := (&DockerProvider{}).Deploy(context.Background(), slughold.MintForTest(deploySpec("orderly").Slug), deploySpec("orderly"), nil); err != nil {
		t.Fatalf("first deploy with no existing container: %v", err)
	}
}

// THE RULE: a custom service mounts only its own named volume. A container already
// holding cashpilot-custom-x with a host bind at the data path must not hand that bind
// to the replacement, or a custom service gets the host directory the restrictions
// forbid. The catalog service is the positive control: there the live bind is kept.
func TestDeployCustomServiceNeverKeepsALiveHostBind(t *testing.T) {
	live := []map[string]any{{"Type": "bind", "Source": "/etc", "Destination": "/data", "RW": true}}
	createdSources := func(slug string, custom bool) string {
		t.Helper()
		fake := &fakeDocker{liveLabels: map[string]string{LabelService: slug}, liveMounts: live}
		fake.start(t)
		spec := deploySpec(slug)
		spec.Service.Custom = custom
		spec.Service.Docker.Volumes = []string{"cashpilot-" + slug + "-data:/data"}
		if _, err := (&DockerProvider{}).Deploy(context.Background(), slughold.MintForTest(spec.Slug), spec, nil); err != nil {
			t.Fatalf("Deploy %s: %v", slug, err)
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return string(fake.createBody)
	}

	if body := createdSources("custom-orderly", true); strings.Contains(body, `"/etc"`) {
		t.Fatalf("the custom replacement mounts the live host bind: %s", body)
	}
	if body := createdSources("orderly", false); !strings.Contains(body, `"/etc"`) {
		t.Fatalf("control: the catalog replacement lost its live bind: %s", body)
	}
}

// THE RULE: replacing a custom service's container removes the old container's
// anonymous volumes. The replacement gets fresh ones, so the old ones only pile up;
// named volumes, the data path's included, are never touched by v=1. A catalog
// service is the control: its replacement keeps removing without v=1, as before.
func TestDeployCustomServiceRemovesTheOldAnonymousVolumes(t *testing.T) {
	removal := func(slug string, custom bool) string {
		t.Helper()
		fake := &fakeDocker{liveLabels: map[string]string{LabelService: slug}}
		fake.start(t)
		spec := deploySpec(slug)
		spec.Service.Custom = custom
		if _, err := (&DockerProvider{}).Deploy(context.Background(), slughold.MintForTest(spec.Slug), spec, nil); err != nil {
			t.Fatalf("Deploy %s: %v", slug, err)
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if len(fake.removeQueries) == 0 {
			t.Fatalf("Deploy %s removed nothing (calls: %v)", slug, fake.calls)
		}
		return fake.removeQueries[0]
	}
	if q := removal("custom-orderly", true); !strings.Contains(q, "v=1") {
		t.Fatalf("custom replacement removal query = %q, want v=1", q)
	}
	if q := removal("orderly", false); strings.Contains(q, "v=1") {
		t.Fatalf("control: catalog replacement removal query = %q, want no v=1", q)
	}
}
