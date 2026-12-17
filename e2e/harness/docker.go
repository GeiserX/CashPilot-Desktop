// Package harness holds the fakes the end-to-end tests drive the real app
// against: a stateful Docker Engine API, canned earning providers and a canned
// exchange-rate feed.
//
// Everything here listens on 127.0.0.1 over TCP, never a unix socket and never a
// named pipe, so the same tests run unchanged on linux, macOS and windows with no
// container runtime installed, no provider accounts and no internet.
package harness

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	goruntime "runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Mount is one named volume attached to a container: the volume's name on the
// host and the path it appears at inside the container. Both halves are kept
// because both matter — the name is what an explicit volume delete addresses,
// and the path is how you tell an earner's identity data apart from a scratch
// directory, which is the difference between a safe delete and a device that has
// to be registered again.
type Mount struct {
	Source string
	Target string
	// Anonymous is a volume Docker made for an image's VOLUME path: a removal
	// with v=1 deletes it, as Docker does, and its inspect carries the label
	// com.docker.volume.anonymous that Docker 23 and later set on it.
	Anonymous bool
	// Bind is a host folder at Source, not a volume: inspect reports it as a bind
	// mount, and nothing a removal does touches it.
	Bind bool
}

// Container is one container the fake daemon is holding, as the tests want to
// read it: the state a user would see plus the pieces a deploy is supposed to
// carry across (image, labels, environment, command, named volumes).
type Container struct {
	ID     string
	Name   string
	Image  string
	State  string
	Labels map[string]string
	Env    []string
	Cmd    []string
	// Entrypoint and StopTimeout are what the deploy asked Docker for; nil means
	// it asked for neither (the image's entrypoint, the daemon's 10 seconds).
	Entrypoint  []string
	StopTimeout *int
	Mounts      []Mount
	// Runtime, NetworkMode and PortBindings are the HostConfig fields of the same
	// names, as the deploy sent them.
	Runtime      string
	NetworkMode  string
	PortBindings map[string][]PortBinding
	// RestartPolicy is the HostConfig restart policy's name, as the deploy sent it or
	// a later container update set it.
	RestartPolicy string
	// ExtraNetworks are networks a test attached it to beside its network mode.
	ExtraNetworks []string
	// NetworkIDs are the network IDs its endpoints are bound to, by network
	// name (SetNetworkID, or a network connect). A network with none reports
	// no NetworkID, as before. A connect to a network it is not on yet also
	// adds that network to ExtraNetworks, as Docker adds the endpoint.
	NetworkIDs map[string]string
	// StateError is inspect's State.Error: why Docker's last start of it failed.
	// A start that works clears it.
	StateError string
	// ExitCode is inspect's State.ExitCode: how it last ended (SetExited).
	ExitCode int
	// refuseStart is why every start of this container fails, "" for none
	// (FailStartOfNext).
	refuseStart string
	// LogDriver, CapDrop, SecurityOpt and Tmpfs are the HostConfig fields of the
	// same names (LogConfig.Type for the first), as the create sent them.
	LogDriver   string
	CapDrop     []string
	SecurityOpt []string
	Tmpfs       map[string]string
	// DeviceRequests and Devices are the HostConfig fields of the same names (a GPU
	// grant), as the create sent them.
	DeviceRequests []DeviceRequest
	Devices        []string
	// ImageID is the ID of the build the container was created from, which
	// inspect reports as its Image, as Docker does (SetImage).
	ImageID string
	// RestartCount and Health are what inspect reports: how often Docker
	// restarted it, and its image health check's status ("" for none).
	RestartCount int
	Health       string
	// Created is when it was made, as the list reports it: zero (the epoch) unless
	// a test sets it, which every sweep that ages containers relies on. StartedAt and
	// FinishedAt are when its current run began and its last one ended, as inspect
	// reports them; zero for never (Docker's "0001-01-01T00:00:00Z").
	Created    time.Time
	StartedAt  time.Time
	FinishedAt time.Time
	// printed is what Print wrote, each line with when it was printed; when there
	// is any, the log route answers it, honouring since, until and tail as Docker
	// does, instead of the shared SetLogs text.
	printed []printedLine
}

// printedLine is one log line and when it was printed.
type printedLine struct {
	at   time.Time
	text string
}

// DeviceRequest is one HostConfig device request (an NVIDIA GPU).
type DeviceRequest struct {
	Driver       string     `json:"Driver"`
	Count        int        `json:"Count"`
	Capabilities [][]string `json:"Capabilities"`
}

// PortBinding is one host binding of a published port.
type PortBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

// VolumeNames lists the names of the container's named volumes, in the order the
// deploy asked for them.
func (c Container) VolumeNames() []string {
	out := make([]string, 0, len(c.Mounts))
	for _, m := range c.Mounts {
		out = append(out, m.Source)
	}
	return out
}

// Docker is a fake Docker Engine API with state. It answers the endpoints the app
// actually calls, keeps containers, images and volumes between calls, and records
// every request so a test can assert on the ORDER of what happened — which is the
// part a return value cannot show (a deploy that fails and a deploy that fails
// after destroying the running container both just return an error).
type Docker struct {
	srv *httptest.Server

	mu         sync.Mutex
	containers map[string]*Container
	volumes    map[string]bool
	// anonVolumes are the volumes made for an image's VOLUME path (Mount.Anonymous).
	anonVolumes map[string]bool
	images      []string
	calls       []string
	callsFull   []string
	logs        string
	pullError   string
	down        bool
	downAfter   string
	nextID      int
	cpuTicks    uint64
	// networks are the user-defined networks, by name. The app creates one, its
	// LAN fence network, and runs a one-shot helper container to write the fence.
	networks map[string]map[string]any
	// failInspect, failStop and failStart name containers whose inspect, stop or
	// start fails.
	failInspect, failStop, failStart map[string]bool
	// failRename names containers whose rename fails. refuseCreate and
	// refuseNextStart hold, by container name, why the next create under that name
	// is refused, or why the next container created under it cannot start.
	failRename                    map[string]bool
	refuseCreate, refuseNextStart map[string]string
	// failRemove names containers whose removal fails. failAfterCreate holds, by
	// name, the error the next create under that name answers after it made the
	// container anyway, as a call that timed out on the client's side.
	failRemove map[string]bool
	// failVolumeRemove names named volumes whose delete the daemon refuses.
	failVolumeRemove map[string]bool
	failAfterCreate  map[string]string
	// failInspectFrom holds, by the exact name or id a request asks for, the count
	// of inspects under it from which on each one fails; inspects counts them.
	failInspectFrom, inspects map[string]int
	// beforeCall holds, by call, a hook the next such request runs before it is
	// answered (BeforeCall).
	beforeCall map[string]func()
	// volumeFiles are the files in named volumes, by volume and path from its root
	// (docker_files.go); generatorOutput is what a wallet generator prints.
	volumeFiles map[string]map[string]VolumeFile
	// imageFiles are files outside any volume in every container of an
	// image, by image and path (SetImageFile).
	imageFiles      map[string]map[string]VolumeFile
	generatorOutput string
	// created is every container ever created, as it was created, removed ones
	// included (Created).
	created []Container
	// builds are what SetImage made of a reference: the build a pull of it gets.
	// crashing holds the build IDs whose containers Docker restarts right after
	// each start (SetCrashing). removedImages lists every image deleted.
	builds        map[string]Build
	byID          map[string]Build
	imageVolumes  map[string][]string
	crashing      map[string]bool
	removedImages []string
	// deleted holds the build IDs deleted and not pulled again: an inspect or a
	// create of one answers that the image is missing, as Docker does.
	deleted map[string]bool
	// onImageInspect runs after each image inspect is answered (OnImageInspect).
	onImageInspect func(ref string)
	// failLogs makes every log read answer a server error (FailLogs).
	failLogs bool
	// unixPath is the socket the fake serves on (NewDockerUnix), "" for TCP.
	unixPath string
	// listAll makes an unfiltered container list answer every container, as
	// Docker does (SetListAll).
	listAll bool
	// failList makes a container list answer a server error.
	failList bool
	// engineID is the ID /info gives (SetEngineID); with engineIDPerRead each
	// read gives a new one, and infoReads counts them.
	engineID        string
	engineIDPerRead bool
	// podman makes /version name Podman Engine, as Podman's compat API does.
	podman bool
	// failVersion makes /version answer a server error (FailVersion).
	failVersion bool
	// driverMissing are volumes whose inspect answers the 404 of a missing
	// volume driver (SetVolumeDriverMissing).
	driverMissing map[string]bool
	infoReads     int
	// infoStatus, when set, is the status /info answers with instead of the
	// daemon's info (FailInfo, FailInfoWith).
	infoStatus int
	// conns counts the connections clients opened (Conns).
	conns int
	// basePath is the path prefix the API is served under (SetBasePath), ""
	// for the root. hosts are the Host headers of the requests, in order.
	basePath string
	hosts    []string
	// closeAfter is the call whose next answer closes its connection
	// (CloseAfter).
	closeAfter string
	// execs are the execs made, by ID (docker_exec.go).
	execs map[string]*execRun
}

// Build is the image a reference points at: its ID and its registry digest.
type Build struct {
	ID     string
	Digest string
	// Repo is the repository of the reference SetImage named, so an inspect by
	// image ID or by a digest reference still names the right repository.
	Repo string
}

// SetImage points ref (repository:tag) at a build, as a registry moving a tag
// does: the next pull and inspect of ref get it. Without it a ref's ID is
// "sha256:" plus the ref.
func (d *Docker) SetImage(ref, id, digest string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.builds == nil {
		d.builds, d.byID = map[string]Build{}, map[string]Build{}
	}
	b := Build{ID: id, Digest: digest, Repo: repoOf(ref)}
	d.builds[ref] = b
	// Docker keeps a build when its tag moves on: the containers made from it
	// still resolve to it by ID.
	d.byID[id] = b
}

// SetImageVolumes makes build id declare VOLUME paths, as an image's Dockerfile
// does: each container of it gets an anonymous volume at each path that its
// create did not mount.
func (d *Docker) SetImageVolumes(id string, paths ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.imageVolumes == nil {
		d.imageVolumes = map[string][]string{}
	}
	d.imageVolumes[id] = paths
}

// OnImageInspect runs fn after each image inspect is answered, outside the lock:
// a test moves a tag there, between a deploy's check of the image and its create.
func (d *Docker) OnImageInspect(fn func(ref string)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.onImageInspect = fn
}

// SetCrashing makes every container of build id crash after each start: Docker
// restarts it, so inspect shows a restart count.
func (d *Docker) SetCrashing(id string, crash bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.crashing == nil {
		d.crashing = map[string]bool{}
	}
	d.crashing[id] = crash
}

// SetHealth sets a container's image health check status ("unhealthy").
func (d *Docker) SetHealth(name, status string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.find(name); c != nil {
		c.Health = status
	}
}

// RemovedImages lists the images deleted, in order.
func (d *Docker) RemovedImages() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.removedImages...)
}

// build is the build ref names. The caller holds the lock.
func (d *Docker) build(ref string) Build {
	if b, ok := d.builds[ref]; ok {
		return b
	}
	if b, ok := d.byID[ref]; ok {
		return b
	}
	if strings.HasPrefix(ref, "sha256:") {
		// An image ID names itself, as the default build of a tag does.
		return Build{ID: ref}
	}
	return Build{ID: "sha256:" + ref}
}

// NewDocker starts the fake daemon on a loopback TCP port.
func NewDocker() *Docker {
	d := newDocker()
	d.srv.Start()
	return d
}

// NewDockerUnix starts the same fake daemon on a unix socket at path, the way
// Docker, colima and Podman serve their API. A test that runs on Windows has
// no use for it.
func NewDockerUnix(path string) (*Docker, error) {
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	d := newDocker()
	d.unixPath = path
	// httptest opened a loopback listener for the server, which this fake
	// never serves on.
	d.srv.Listener.Close()
	d.srv.Listener = l
	d.srv.Start()
	return d, nil
}

// NewDockerTLS starts the fake daemon on a loopback TCP port behind TLS, with
// httptest's own certificate, which no client trusts unless it skips the check.
func NewDockerTLS() *Docker {
	d := newDocker()
	d.srv.StartTLS()
	return d
}

func newDocker() *Docker {
	d := &Docker{
		containers:  map[string]*Container{},
		volumes:     map[string]bool{},
		anonVolumes: map[string]bool{},
		networks:    map[string]map[string]any{},
		logs:        "cashpilot fake container log line one\ncashpilot fake container log line two\n",
	}
	d.srv = httptest.NewUnstartedServer(http.HandlerFunc(d.handle))
	// A dead daemon is simulated by dropping the connection, which the HTTP server
	// would otherwise report on stderr for every such request.
	d.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	d.srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			d.mu.Lock()
			d.conns++
			d.mu.Unlock()
		}
	}
	return d
}

// Conns is the number of connections clients opened to the fake so far.
func (d *Docker) Conns() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.conns
}

// Restart drops every connection and comes back giving id on /info, as a
// daemon that restarts on the listener it was handed (systemd socket
// activation) does: another engine, if id is another one, on the same
// address and socket file.
func (d *Docker) Restart(id string) {
	d.srv.CloseClientConnections()
	d.SetEngineID(id, false)
}

// Host is the value to put in DOCKER_HOST so the app's own client finds this fake
// with no seam added to production code.
func (d *Docker) Host() string {
	if d.unixPath != "" {
		return "unix://" + d.unixPath
	}
	return "tcp://" + strings.TrimPrefix(strings.TrimPrefix(d.srv.URL, "http://"), "https://")
}

// Seed adds a container as something outside the app made it: a compose file,
// the docker CLI or an older version. It gets a new ID, and the state
// "created" unless c names one. Its named volumes are made too. It returns the
// ID. Nothing is recorded as a call.
func (d *Docker) Seed(c Container) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nextID++
	c.ID = fmt.Sprintf("ctr%09d", d.nextID)
	if c.State == "" {
		c.State = "created"
	}
	if c.ImageID == "" {
		c.ImageID = d.build(c.Image).ID
	}
	labels := map[string]string{}
	for k, v := range c.Labels {
		labels[k] = v
	}
	c.Labels = labels
	for _, m := range c.Mounts {
		if m.Bind {
			continue
		}
		d.volumes[m.Source] = true
		if m.Anonymous {
			d.anonVolumes[m.Source] = true
		}
	}
	if c.Name == "" {
		c.Name = c.ID
	}
	d.containers[c.Name] = &c
	return c.ID
}

// SetListAll makes a container list with no filters answer every container,
// labelled or not, and honour all=1, as Docker does. Such a list also gives
// the image ID as Image once SetImage moved the container's tag. Without it the fake
// answers only containers labelled cashpilot.managed=true, whatever the
// request asks.
func (d *Docker) SetListAll(all bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listAll = all
}

// FailList makes a container list answer a server error, as a daemon that
// cannot read its containers does.
func (d *Docker) FailList(fail bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failList = fail
}

// FailInfo makes /info answer 403, as a docker-socket-proxy with INFO=0
// does while it lets the container list through.
func (d *Docker) FailInfo(fail bool) {
	status := 0
	if fail {
		status = http.StatusForbidden
	}
	d.FailInfoWith(status)
}

// FailInfoWith makes /info answer status with an error message, as a daemon
// that cannot read its own state answers 500, or a proxy 401 or 404. 0
// answers the daemon's info again.
func (d *Docker) FailInfoWith(status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.infoStatus = status
}

// SetPodman makes the daemon answer /version as Podman does, naming Podman Engine
// among its components.
func (d *Docker) SetPodman(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.podman = on
}

// FailVersion makes /version answer a server error, as a daemon that is not
// answering does, so nothing can tell Docker from Podman.
func (d *Docker) FailVersion(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failVersion = on
}

// SetVolumeDriverMissing makes an inspect of the volume name answer the 404
// Docker gives when the volume's driver plugin is missing: the volume and its
// data are still there.
func (d *Docker) SetVolumeDriverMissing(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.driverMissing == nil {
		d.driverMissing = map[string]bool{}
	}
	d.driverMissing[name] = true
}

// SetEngineID makes /info give id as the daemon's ID, as Docker gives the
// one it keeps across restarts. With perRead each read gives a new one made
// from id, as Podman's compat API does. "" gives none.
func (d *Docker) SetEngineID(id string, perRead bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.engineID, d.engineIDPerRead = id, perRead
}

// Close shuts the fake down.
func (d *Docker) Close() { d.srv.Close() }

// SetBasePath serves the API under prefix ("/docker"), as an engine behind a
// path-routing proxy is. A request outside it is recorded as "OUTSIDE
// METHOD /path", and its /info gives another engine's ID ("outside-base"),
// so a client that drops the prefix reads the wrong engine.
func (d *Docker) SetBasePath(prefix string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.basePath = strings.TrimSuffix(prefix, "/")
}

// outside answers a request outside the base path (SetBasePath).
func (d *Docker) outside(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.calls = append(d.calls, "OUTSIDE "+r.Method+" "+r.URL.Path)
	d.callsFull = append(d.callsFull, "OUTSIDE "+r.Method+" "+r.URL.Path)
	d.mu.Unlock()
	w.Header().Set("Api-Version", "1.51")
	switch {
	case strings.HasSuffix(r.URL.Path, "/_ping"):
		w.WriteHeader(http.StatusOK)
	case strings.HasSuffix(r.URL.Path, "/info"):
		writeJSON(w, http.StatusOK, map[string]any{"ID": "outside-base", "OSType": "linux"})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "fake daemon: outside the base path"})
	}
}

// Hosts returns the Host header of every request seen so far, in order.
func (d *Docker) Hosts() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.hosts...)
}

// CloseAfter makes the next answer to call ("METHOD /path") carry
// Connection: close, so the server closes that connection after it, as an
// engine or a proxy that serves one request per connection does.
func (d *Docker) CloseAfter(call string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closeAfter = call
}

// CloseClientConnections drops every open connection to the fake, as an
// engine that goes away mid-session does. Unlike Restart it keeps the
// engine's ID.
func (d *Docker) CloseClientConnections() { d.srv.CloseClientConnections() }

// SetDown makes the daemon go away (every request has its connection dropped, the
// way a stopped daemon refuses one) or come back.
func (d *Docker) SetDown(down bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.down = down
}

// SetDownAfter makes the daemon go away as soon as it has answered this call
// ("METHOD /path"), so a test can cut it off in the middle of an operation at a
// chosen point rather than hoping to hit the right moment.
func (d *Docker) SetDownAfter(call string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.downAfter = call
}

// SetPullError makes the next image pull fail mid-stream with this message, the
// way a registry outage or a mistyped image does.
func (d *Docker) SetPullError(message string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pullError = message
}

// FailLogs makes a log read of an app's container answer a server error, as a
// daemon that cannot read its log does. The fence and wallet helpers still answer.
func (d *Docker) FailLogs(fail bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failLogs = fail
}

// SetLogs replaces the log text the fake streams back.
func (d *Docker) SetLogs(text string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.logs = text
}

// Calls returns the requests seen so far as "METHOD /path", in order.
func (d *Docker) Calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.calls...)
}

// CallsWithQuery is Calls with the query string kept, as "METHOD /path?query".
// The query is where the Engine API carries the options that change what a call
// destroys — removing a container with v=1 takes its anonymous volumes with it,
// v=0 leaves them — so a test about what survived needs to see it.
func (d *Docker) CallsWithQuery() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.callsFull...)
}

// ResetCalls clears the recorded calls so a test can assert on one phase alone.
func (d *Docker) ResetCalls() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = nil
	d.callsFull = nil
}

// Container returns the container with this name (or id).
func (d *Docker) Container(nameOrID string) (Container, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.find(nameOrID)
	if c == nil {
		return Container{}, false
	}
	return *c, true
}

// Names returns every container the fake holds, sorted.
func (d *Docker) Names() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.containers))
	for _, c := range d.containers {
		out = append(out, c.Name)
	}
	sort.Strings(out)
	return out
}

// Volumes returns every named volume the fake holds, sorted.
func (d *Docker) Volumes() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.volumes))
	for name := range d.volumes {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Images returns every image reference that was pulled, in order.
func (d *Docker) Images() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.images...)
}

// find locates a container by name or id. The caller holds the lock.
func (d *Docker) find(nameOrID string) *Container {
	name := strings.TrimPrefix(nameOrID, "/")
	if c, ok := d.containers[name]; ok {
		return c
	}
	for _, c := range d.containers {
		if c.ID == name {
			return c
		}
	}
	return nil
}

func (d *Docker) record(call, query string) {
	d.calls = append(d.calls, call)
	full := call
	if query != "" {
		full += "?" + query
	}
	d.callsFull = append(d.callsFull, full)
	if d.downAfter != "" && call == d.downAfter {
		// This request is already being served; the next one finds no daemon.
		d.downAfter = ""
		d.down = true
	}
}

// handle is the whole Engine API surface the app uses. The client prefixes every
// path with the negotiated /v1.xx, which is stripped here so the recorded calls
// and the switch below read like the documented API.
func (d *Docker) handle(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	down := d.down
	d.mu.Unlock()
	if down {
		// Drop the connection rather than answering with an error status: a daemon
		// that is not running refuses the connection, it does not reply politely,
		// and the app's error handling has to cope with the real thing.
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		http.Error(w, `{"message":"Cannot connect to the Docker daemon."}`, http.StatusInternalServerError)
		return
	}

	path := r.URL.Path
	d.mu.Lock()
	base := d.basePath
	d.hosts = append(d.hosts, r.Host)
	d.mu.Unlock()
	if base != "" {
		rest, ok := strings.CutPrefix(path, base)
		if !ok || !strings.HasPrefix(rest, "/") {
			d.outside(w, r)
			return
		}
		path = rest
	}
	if strings.HasPrefix(path, "/v1.") {
		if i := strings.Index(path[1:], "/"); i >= 0 {
			path = path[i+1:]
		}
	}

	w.Header().Set("Api-Version", "1.51")
	w.Header().Set("Ostype", "linux")

	d.mu.Lock()
	call := r.Method + " " + path
	if d.fenceCall(r, path) {
		// The LAN fence helper is recorded apart, so assertions about the earner's
		// own container (pull, replace, create) never match it.
		call = "FENCE " + call
	}
	d.record(call, r.URL.RawQuery)
	hook := d.takeHook(call, path, r.Method)
	if d.closeAfter != "" && call == d.closeAfter {
		d.closeAfter = ""
		// net/http closes the connection once this answer is written.
		w.Header().Set("Connection", "close")
	}
	d.mu.Unlock()
	if hook != nil {
		hook()
	}

	switch {
	case path == "/_ping":
		w.WriteHeader(http.StatusOK)
	case path == "/version":
		d.mu.Lock()
		podman, failVersion := d.podman, d.failVersion
		d.mu.Unlock()
		if failVersion {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "the daemon is not answering"})
			return
		}
		version := map[string]any{"Version": "28.0.0-fake", "ApiVersion": "1.51", "Os": "linux", "Arch": "amd64"}
		if podman {
			version["Platform"] = map[string]any{"Name": "linux/amd64/fedora-40"}
			version["Components"] = []map[string]any{{"Name": "Podman Engine", "Version": "5.2.0"}}
		}
		writeJSON(w, http.StatusOK, version)
	case path == "/info":
		// What a real daemon reports and the deploy asks for: its CPU (this
		// machine's, as the fallback assumed before /info was answered), its OS
		// and its OCI runtimes.
		d.mu.Lock()
		if status := d.infoStatus; status != 0 {
			d.mu.Unlock()
			writeJSON(w, status, map[string]string{"message": "fake daemon: /info answered " + http.StatusText(status)})
			return
		}
		d.infoReads++
		id := d.engineID
		if id != "" && d.engineIDPerRead {
			id = fmt.Sprintf("%s-%d", id, d.infoReads)
		}
		d.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"Architecture": goruntime.GOARCH, "OSType": "linux", "ID": id,
			"Runtimes": map[string]any{"runc": map[string]string{"path": "runc"}},
		})
	case path == "/images/create":
		d.pull(w, r)
	case strings.HasPrefix(path, "/images/") && r.Method == http.MethodDelete:
		d.removeImage(w, strings.TrimPrefix(path, "/images/"))
	case strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/json"):
		d.image(w, strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json"))
	case path == "/containers/create":
		d.create(w, r)
	case path == "/containers/json":
		d.list(w, r)
	case path == "/containers/prune":
		writeJSON(w, http.StatusOK, map[string]any{})
	case strings.HasPrefix(path, "/volumes/") && r.Method == http.MethodDelete:
		d.removeVolume(w, strings.TrimPrefix(path, "/volumes/"))
	case strings.HasPrefix(path, "/volumes/") && r.Method == http.MethodGet:
		d.inspectVolume(w, strings.TrimPrefix(path, "/volumes/"))
	case strings.HasPrefix(path, "/containers/"):
		d.container(w, r, strings.TrimPrefix(path, "/containers/"))
	case strings.HasPrefix(path, "/exec/"):
		d.exec(w, r, strings.TrimPrefix(path, "/exec/"))
	case path == "/networks" || strings.HasPrefix(path, "/networks/"):
		d.network(w, r, strings.TrimPrefix(strings.TrimPrefix(path, "/networks"), "/"))
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "fake daemon: no route for " + path})
	}
}

func (d *Docker) pull(w http.ResponseWriter, r *http.Request) {
	image := r.URL.Query().Get("fromImage")
	if tag := r.URL.Query().Get("tag"); tag != "" {
		if strings.HasPrefix(tag, "sha256:") {
			image += "@" + tag
		} else {
			image += ":" + tag
		}
	}

	d.mu.Lock()
	failure := d.pullError
	d.pullError = ""
	if failure == "" {
		d.images = append(d.images, image)
		// The registry still has the build: a pull brings a deleted one back.
		delete(d.deleted, d.build(image).ID)
	}
	d.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if failure != "" {
		// A registry failure arrives inside the progress stream, not as a status
		// code, so that is how the fake reports it.
		_ = json.NewEncoder(w).Encode(map[string]string{"error": failure})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "Pulling from " + image})
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "Download complete", "id": "layer1"})
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "Status: Downloaded newer image for " + image})
}

// image answers an image inspect with a plain entrypoint as the main process:
// Deploy reads it to refuse images that boot an init system, and the fake's
// images never do. Any ref is answered, so a scenario that never pulled (a
// daemon set down after the pull, a digest ref) still reaches the same steps a
// real daemon would.
func (d *Docker) image(w http.ResponseWriter, ref string) {
	d.mu.Lock()
	b := d.build(ref)
	after := d.onImageInspect
	gone := d.deleted[b.ID]
	d.mu.Unlock()
	if after != nil {
		defer after(ref)
	}
	if gone {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "No such image: " + ref})
		return
	}
	answer := map[string]any{
		"Id":     b.ID,
		"Config": map[string]any{"Entrypoint": []string{"entrypoint"}},
	}
	if b.Digest != "" {
		repo := b.Repo
		if repo == "" {
			repo = repoOf(ref)
		}
		answer["RepoDigests"] = []string{repo + "@" + b.Digest}
	}
	writeJSON(w, http.StatusOK, answer)
}

// repoOf is the repository of an image reference, without its tag or digest.
func repoOf(ref string) string {
	repo, _, _ := strings.Cut(ref, "@")
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		repo = repo[:i]
	}
	return repo
}

// removeImage deletes an image no container uses, as Docker does without force.
func (d *Docker) removeImage(w http.ResponseWriter, id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.containers {
		if c.ImageID == id {
			writeJSON(w, http.StatusConflict, map[string]string{"message": "conflict: unable to delete " + id + " - image is being used by running container " + c.ID})
			return
		}
	}
	d.removedImages = append(d.removedImages, id)
	if d.deleted == nil {
		d.deleted = map[string]bool{}
	}
	d.deleted[d.build(id).ID] = true
	writeJSON(w, http.StatusOK, []map[string]string{{"Deleted": id}})
}

func (d *Docker) create(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Image       string            `json:"Image"`
		Env         []string          `json:"Env"`
		Cmd         []string          `json:"Cmd"`
		Entrypoint  []string          `json:"Entrypoint"`
		StopTimeout *int              `json:"StopTimeout"`
		Labels      map[string]string `json:"Labels"`
		HostConfig  struct {
			Runtime       string                   `json:"Runtime"`
			NetworkMode   string                   `json:"NetworkMode"`
			PortBindings  map[string][]PortBinding `json:"PortBindings"`
			RestartPolicy struct {
				Name string `json:"Name"`
			} `json:"RestartPolicy"`
			LogConfig struct {
				Type string `json:"Type"`
			} `json:"LogConfig"`
			CapDrop        []string          `json:"CapDrop"`
			SecurityOpt    []string          `json:"SecurityOpt"`
			Tmpfs          map[string]string `json:"Tmpfs"`
			DeviceRequests []DeviceRequest   `json:"DeviceRequests"`
			Devices        []struct {
				PathOnHost string `json:"PathOnHost"`
			} `json:"Devices"`
			Mounts []struct {
				Type   string `json:"Type"`
				Source string `json:"Source"`
				Target string `json:"Target"`
			} `json:"Mounts"`
		} `json:"HostConfig"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "fake daemon: unreadable create body"})
		return
	}
	name := strings.TrimPrefix(r.URL.Query().Get("name"), "/")

	d.mu.Lock()
	defer d.mu.Unlock()
	if why := d.refuseCreate[name]; name != "" && why != "" {
		delete(d.refuseCreate, name)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": why})
		return
	}
	if name != "" && d.containers[name] != nil {
		writeJSON(w, http.StatusConflict, map[string]string{
			"message": "Conflict. The container name \"/" + name + "\" is already in use",
		})
		return
	}
	if d.deleted[d.build(body.Image).ID] {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "No such image: " + body.Image})
		return
	}
	d.nextID++
	c := &Container{
		ID:          fmt.Sprintf("ctr%09d", d.nextID),
		Name:        name,
		Image:       body.Image,
		ImageID:     d.build(body.Image).ID,
		State:       "created",
		Labels:      body.Labels,
		Env:         body.Env,
		Cmd:         body.Cmd,
		Entrypoint:  body.Entrypoint,
		StopTimeout: body.StopTimeout,

		Runtime:       body.HostConfig.Runtime,
		NetworkMode:   body.HostConfig.NetworkMode,
		PortBindings:  body.HostConfig.PortBindings,
		RestartPolicy: body.HostConfig.RestartPolicy.Name,
		LogDriver:     body.HostConfig.LogConfig.Type,
		CapDrop:       body.HostConfig.CapDrop,
		SecurityOpt:   body.HostConfig.SecurityOpt,
		Tmpfs:         body.HostConfig.Tmpfs,

		DeviceRequests: body.HostConfig.DeviceRequests,
	}
	for _, dev := range body.HostConfig.Devices {
		c.Devices = append(c.Devices, dev.PathOnHost)
	}
	if why := d.refuseNextStart[name]; name != "" && why != "" {
		delete(d.refuseNextStart, name)
		c.refuseStart = why
	}
	// Every mounted path, binds included: an image VOLUME at one of them gets
	// no anonymous volume.
	mounted := map[string]bool{}
	for _, m := range body.HostConfig.Mounts {
		mounted[m.Target] = true
		if m.Type == "volume" && m.Source != "" {
			c.Mounts = append(c.Mounts, Mount{Source: m.Source, Target: m.Target})
			// The daemon creates a named volume on first use.
			d.volumes[m.Source] = true
		}
	}
	for _, p := range d.imageVolumes[c.ImageID] {
		if !mounted[p] {
			anon := fmt.Sprintf("%064x", d.nextID*1000+len(c.Mounts))
			c.Mounts = append(c.Mounts, Mount{Source: anon, Target: p, Anonymous: true})
			d.volumes[anon] = true
			d.anonVolumes[anon] = true
		}
	}
	if c.Labels == nil {
		// A create with no labels: SetLabel can still add one.
		c.Labels = map[string]string{}
	}
	if name == "" {
		name = c.ID
		c.Name = c.ID
	}
	d.containers[name] = c
	d.created = append(d.created, *c)
	if why := d.failAfterCreate[name]; why != "" {
		delete(d.failAfterCreate, name)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": why})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"Id": c.ID, "Warnings": []string{}})
}

func (d *Docker) list(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failList {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "fake daemon: the list failed"})
		return
	}
	q := r.URL.Query()
	every := d.listAll && q.Get("filters") == ""
	names := make([]string, 0, len(d.containers))
	for name := range d.containers {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]map[string]any, 0, len(names))
	for _, name := range names {
		c := d.containers[name]
		switch {
		case every && q.Get("all") != "1" && c.State != "running":
			continue
		case !every && c.Labels["cashpilot.managed"] != "true":
			continue
		}
		image := c.Image
		if every && d.build(c.Image).ID != c.ImageID {
			// Docker lists the image ID once the name the container was made
			// from points at another build, after a pull moved its tag.
			image = c.ImageID
		}
		out = append(out, map[string]any{
			"Id":              c.ID,
			"Names":           []string{"/" + c.Name},
			"Image":           image,
			"ImageID":         c.ImageID,
			"State":           c.State,
			"Status":          c.State,
			"Created":         unixOrZero(c.Created),
			"Labels":          c.Labels,
			"HostConfig":      map[string]any{"NetworkMode": c.NetworkMode},
			"NetworkSettings": map[string]any{"Networks": c.networks()},
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// container handles everything under /containers/<id or name>/...
func (d *Docker) container(w http.ResponseWriter, r *http.Request, rest string) {
	id, action, _ := strings.Cut(rest, "/")

	d.mu.Lock()
	if action == "json" {
		if d.inspects == nil {
			d.inspects = map[string]int{}
		}
		d.inspects[id]++
	}
	failed := (action == "json" && (d.failing(d.failInspect, id) || (d.failInspectFrom[id] > 0 && d.inspects[id] >= d.failInspectFrom[id]))) || (action == "stop" && d.failing(d.failStop, id)) ||
		(action == "start" && d.failing(d.failStart, id)) || (action == "rename" && d.failing(d.failRename, id)) ||
		(action == "" && r.Method == http.MethodDelete && d.failing(d.failRemove, id))
	refused := ""
	if c := d.find(id); c != nil && action == "start" {
		refused = c.refuseStart
	}
	d.mu.Unlock()
	if refused != "" {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": refused})
		return
	}
	if failed {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "fake daemon: " + action + " failed for " + id})
		return
	}

	switch {
	case action == "json":
		d.inspect(w, id)
	case action == "stats":
		d.stats(w, id)
	case action == "wait":
		writeJSON(w, http.StatusOK, map[string]any{"StatusCode": 0})
	case action == "logs":
		d.mu.Lock()
		text := d.logs
		c := d.find(id)
		found := c != nil
		if found && len(c.printed) > 0 {
			text = printedWindow(c.printed, r.URL.Query())
		}
		if found && d.failLogs && c.Labels["cashpilot.probe"] == "" && c.Labels["cashpilot.wallet-helper"] == "" {
			d.mu.Unlock()
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": "cannot read the log"})
			return
		}
		if found && c.Labels["cashpilot.probe"] == "fence" {
			// The LAN fence helper prints one JSON result: the table is in place.
			text = `{"backend":"nft","ok":true,"changed":true,"error":"","present":true,"matches":true,"counters":{}}` + "\n"
		}
		if found && c.Labels["cashpilot.wallet-helper"] == "generate" {
			text = d.generatorOutput
		}
		d.mu.Unlock()
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "No such container: " + id})
			return
		}
		w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(logFrame(text))
	case action == "archive":
		d.archive(w, r, id)
	case action == "start":
		d.setState(w, id, "running")
	case action == "stop":
		d.setState(w, id, "exited")
	case action == "restart":
		d.setState(w, id, "running")
	case action == "kill":
		d.setState(w, id, "exited")
	case action == "exec" && r.Method == http.MethodPost:
		d.execCreate(w, r, id)
	case action == "update" && r.Method == http.MethodPost:
		d.update(w, r, id)
	case action == "rename" && r.Method == http.MethodPost:
		d.rename(w, id, r.URL.Query().Get("name"))
	case action == "" && r.Method == http.MethodDelete:
		d.remove(w, id, r.URL.Query().Get("force") == "1", r.URL.Query().Get("v") == "1")
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "fake daemon: no container route " + rest})
	}
}

func (d *Docker) inspect(w http.ResponseWriter, id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.find(id)
	if c == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "No such container: " + id})
		return
	}
	mounts := make([]map[string]any, 0, len(c.Mounts))
	for _, m := range c.Mounts {
		if m.Bind {
			mounts = append(mounts, map[string]any{"Type": "bind", "Source": m.Source, "Destination": m.Target, "RW": true})
			continue
		}
		mounts = append(mounts, map[string]any{"Type": "volume", "Name": m.Source, "Destination": m.Target, "RW": true})
	}
	state := map[string]any{"Status": c.State, "Running": c.State == "running", "Restarting": c.State == "restarting", "Error": c.StateError, "ExitCode": c.ExitCode,
		"StartedAt": dockerTime(c.StartedAt), "FinishedAt": dockerTime(c.FinishedAt)}
	if c.Health != "" {
		state["Health"] = map[string]any{"Status": c.Health}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"Id":           c.ID,
		"Name":         "/" + c.Name,
		"Image":        c.ImageID,
		"RestartCount": c.RestartCount,
		"State":        state,
		"Config":       map[string]any{"Image": c.Image, "Labels": c.Labels, "Env": c.Env, "Cmd": c.Cmd},
		"Mounts":       mounts,
		"HostConfig": map[string]any{
			"NetworkMode": c.NetworkMode, "Runtime": c.Runtime, "PortBindings": c.PortBindings,
			"RestartPolicy": map[string]any{"Name": c.RestartPolicy},
		},
		"NetworkSettings": map[string]any{"Networks": c.networks()},
	})
}

// networks is what inspect reports the container attached to: its network mode's
// network, plus any a test attached it to.
func (c *Container) networks() map[string]any {
	out := map[string]any{}
	endpoint := func(name string) map[string]any {
		if id := c.NetworkIDs[name]; id != "" {
			return map[string]any{"NetworkID": id}
		}
		return map[string]any{}
	}
	if c.NetworkMode != "" {
		out[c.NetworkMode] = endpoint(c.NetworkMode)
	}
	for _, n := range c.ExtraNetworks {
		out[n] = endpoint(n)
	}
	return out
}

// SetNetworkID binds a container's endpoint on network to a network ID, the
// way Docker keeps it after the network itself is removed.
func (d *Docker) SetNetworkID(name, network, id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.find(name); c != nil {
		if c.NetworkIDs == nil {
			c.NetworkIDs = map[string]string{}
		}
		c.NetworkIDs[network] = id
	}
}

// SetState sets a container's state as Docker would report it ("restarting").
func (d *Docker) SetState(name, state string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.find(name); c != nil {
		c.State = state
	}
}

// SetExited makes a container exited with this exit status, as one that
// ended on its own reports it: a tunnel cp-watch stopped ends with 86.
func (d *Docker) SetExited(name string, code int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.find(name); c != nil {
		c.State, c.ExitCode = "exited", code
	}
}

// ExitOnItsOwn ends a running container's run with code, and starts it again as
// Docker's restart policy does: its restart count goes up and, until RunAgain, it is
// "restarting" with that exit code.
func (d *Docker) ExitOnItsOwn(name string, code int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.find(name); c != nil {
		c.State, c.ExitCode, c.FinishedAt = "restarting", code, time.Now()
		c.RestartCount++
	}
}

// RunAgain begins a restarting container's next run. Docker sets the exit code back
// to 0 when a run begins.
func (d *Docker) RunAgain(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.find(name); c != nil {
		c.State, c.ExitCode, c.StartedAt = "running", 0, time.Now()
	}
}

// Print adds one line to a container's own log, printed now, as its app would
// print it during the current run.
func (d *Docker) Print(name, line string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.find(name); c != nil {
		c.printed = append(c.printed, printedLine{at: time.Now(), text: line})
	}
}

// printedWindow mirrors Docker's json-file driver: Tail selects from the end of
// the log first, and Since/Until then filters those remaining lines.
func printedWindow(lines []printedLine, q url.Values) string {
	window := lines
	if n, err := strconv.Atoi(q.Get("tail")); err == nil && n >= 0 && n < len(window) {
		window = window[len(window)-n:]
	}
	since, hasSince := apiTime(q.Get("since"))
	until, hasUntil := apiTime(q.Get("until"))
	var kept []string
	for _, l := range window {
		if (hasSince && l.at.Before(since)) || (hasUntil && l.at.After(until)) {
			continue
		}
		kept = append(kept, l.text)
	}
	if len(kept) == 0 {
		return ""
	}
	return strings.Join(kept, "\n") + "\n"
}

// apiTime reads the Engine API's since/until, "seconds[.nanoseconds]" since the
// epoch; false for none ("" or "0").
func apiTime(v string) (time.Time, bool) {
	if v == "" || v == "0" {
		return time.Time{}, false
	}
	secs, frac, _ := strings.Cut(v, ".")
	sec, err := strconv.ParseInt(secs, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	var nsec int64
	if frac != "" {
		frac = (frac + "000000000")[:9]
		if nsec, err = strconv.ParseInt(frac, 10, 64); err != nil {
			return time.Time{}, false
		}
	}
	return time.Unix(sec, nsec), true
}

// unixOrZero is t as the list's Created, 0 for the zero time.
func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// dockerTime is t as Docker's API writes it, its zero time for never.
func dockerTime(t time.Time) string {
	if t.IsZero() {
		return "0001-01-01T00:00:00Z"
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// SetLabel sets (or, with value "", removes) one label of a container, the way a
// container made by an older version lacks a label a newer one sets.
func (d *Docker) SetLabel(name, key, value string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.find(name); c != nil {
		if value == "" {
			delete(c.Labels, key)
		} else {
			c.Labels[key] = value
		}
	}
}

// AttachNetwork reports the container attached to one more network.
func (d *Docker) AttachNetwork(name, network string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.find(name); c != nil {
		c.ExtraNetworks = append(c.ExtraNetworks, network)
	}
}

// RemoveNetwork deletes a network behind the app's back, the way a user's
// `docker network rm` or a daemon reset would.
func (d *Docker) RemoveNetwork(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.networks, name)
}

// FailInspect makes inspecting this container fail with a server error.
func (d *Docker) FailInspect(name string) { d.setFail(&d.failInspect, name) }

// FailInspectFrom makes inspecting by exactly this name or id fail from the nth
// such inspect after this call on (n counts from 1). Unlike
// FailInspect it matches the request, not the container: an inspect of the same
// container under its other name or its id still works.
func (d *Docker) FailInspectFrom(nameOrID string, n int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failInspectFrom == nil {
		d.failInspectFrom = map[string]int{}
	}
	d.failInspectFrom[nameOrID] = d.inspects[nameOrID] + n
}

// ClearFailures drops every inspect, stop, start, rename and remove failure set
// so far, the way a daemon that was struggling recovers.
func (d *Docker) ClearFailures() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failInspect, d.failStop, d.failStart, d.failRename, d.failRemove = nil, nil, nil, nil, nil
	d.failInspectFrom = nil
}

// BeforeCall makes the next request seen as call ("METHOD /path") run hook before
// it is answered, outside the fake's lock, so the hook can call the fake. A
// container's path may name it by name or by id: "POST /containers/cashpilot-x/start"
// matches a start of that container under its id too. A test uses it to act at an
// exact point in the middle of an operation.
func (d *Docker) BeforeCall(call string, hook func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.beforeCall == nil {
		d.beforeCall = map[string]func(){}
	}
	d.beforeCall[call] = hook
}

// takeHook removes and returns the hook for this request, if any. Called with d.mu
// held.
func (d *Docker) takeHook(call, path, method string) func() {
	keys := []string{call}
	if rest, ok := strings.CutPrefix(path, "/containers/"); ok {
		id, action, _ := strings.Cut(rest, "/")
		if c := d.find(id); c != nil {
			keys = append(keys, method+" /containers/"+c.Name+"/"+action)
		}
	}
	for _, k := range keys {
		if hook, ok := d.beforeCall[k]; ok {
			delete(d.beforeCall, k)
			return hook
		}
	}
	return nil
}

// FailStop makes stopping this container fail with a server error.
func (d *Docker) FailStop(name string) { d.setFail(&d.failStop, name) }

// FailStart makes starting this container fail with a server error (fail true), or
// work again (fail false).
func (d *Docker) FailStart(name string, fail bool) {
	if fail {
		d.setFail(&d.failStart, name)
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.failStart, name)
}

// FailRename makes renaming this container fail with a server error. The name is
// the one the container has when the rename is asked for.
func (d *Docker) FailRename(name string) { d.setFail(&d.failRename, name) }

// FailCreate makes the next create of a container under this name fail with
// message, the way Docker refuses a create.
func (d *Docker) FailCreate(name, message string) { d.setRefusal(&d.refuseCreate, name, message) }

// FailRemove makes removing this container fail with a server error.
func (d *Docker) FailRemove(name string) { d.setFail(&d.failRemove, name) }

// DropVolume deletes a named volume behind the app's back, as docker volume rm
// by hand would, even while a container mounts it.
func (d *Docker) DropVolume(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.volumes, name)
}

// FailVolumeRemove makes the daemon refuse to delete the named volume, as Docker
// does for a volume still in use.
func (d *Docker) FailVolumeRemove(name string) { d.setFail(&d.failVolumeRemove, name) }

// FailAfterCreate makes the next create under this name make the container and
// still answer an error with message, as a create whose reply never arrived.
func (d *Docker) FailAfterCreate(name, message string) {
	d.setRefusal(&d.failAfterCreate, name, message)
}

// FailStartOfNext makes the next container created under this name fail every
// start with message, the way Docker refuses a container whose published port a
// host process holds. Containers that already exist are not affected.
func (d *Docker) FailStartOfNext(name, message string) {
	d.setRefusal(&d.refuseNextStart, name, message)
}

func (d *Docker) setRefusal(set *map[string]string, name, message string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if *set == nil {
		*set = map[string]string{}
	}
	(*set)[name] = message
}

// Rename renames a container behind the app's back, the way a deploy that died
// midway leaves one under another name.
func (d *Docker) Rename(name, to string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.find(name); c != nil {
		delete(d.containers, c.Name)
		c.Name = to
		d.containers[to] = c
	}
}

// SetStateError sets a container's State.Error, as Docker records a start that
// failed ("network ... not found").
func (d *Docker) SetStateError(name, message string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.find(name); c != nil {
		c.StateError = message
	}
}

func (d *Docker) setFail(set *map[string]bool, name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if *set == nil {
		*set = map[string]bool{}
	}
	(*set)[name] = true
}

// failing reports a container whose name or id is in set. Called with d.mu held.
func (d *Docker) failing(set map[string]bool, id string) bool {
	c := d.find(id)
	return set[id] || (c != nil && (set[c.Name] || set[c.ID]))
}

func (d *Docker) setState(w http.ResponseWriter, id, state string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.find(id)
	if c == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "No such container: " + id})
		return
	}
	c.State = state
	c.ExitCode = 0 // a start, or a stop the API asked for, not cp-watch's exit
	if state == "running" {
		c.StateError = ""
		if d.crashing[c.ImageID] {
			c.RestartCount++
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// rename gives a container a new name, refused when another container holds it
// or when it is the name the container already has, as the real daemon does.
func (d *Docker) rename(w http.ResponseWriter, id, to string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	to = strings.TrimPrefix(to, "/")
	c := d.find(id)
	if c == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "No such container: " + id})
		return
	}
	if to == c.Name {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "Renaming a container with the same name as its current name"})
		return
	}
	if d.containers[to] != nil {
		writeJSON(w, http.StatusConflict, map[string]string{
			"message": "Conflict. The container name \"/" + to + "\" is already in use",
		})
		return
	}
	delete(d.containers, c.Name)
	c.Name = to
	d.containers[to] = c
	w.WriteHeader(http.StatusNoContent)
}

// update applies a container update. Only the restart policy is kept; a real
// daemon changes it in place without touching the running container.
func (d *Docker) update(w http.ResponseWriter, r *http.Request, id string) {
	var body struct {
		RestartPolicy struct {
			Name string `json:"Name"`
		} `json:"RestartPolicy"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "fake daemon: unreadable update body"})
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.find(id)
	if c == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "No such container: " + id})
		return
	}
	if body.RestartPolicy.Name != "" {
		c.RestartPolicy = body.RestartPolicy.Name
	}
	writeJSON(w, http.StatusOK, map[string]any{"Warnings": []string{}})
}

// SetRestartPolicy sets a container's restart policy, the way a container made by
// an older version keeps the policy it was created with.
func (d *Docker) SetRestartPolicy(name, policy string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if c := d.find(name); c != nil {
		c.RestartPolicy = policy
	}
}

func (d *Docker) remove(w http.ResponseWriter, id string, force, volumes bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.find(id)
	if c == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "No such container: " + id})
		return
	}
	if !force && (c.State == "running" || c.State == "restarting") {
		// The real daemon removes a running container only when forced.
		writeJSON(w, http.StatusConflict, map[string]string{"message": "cannot remove container \"/" + c.Name + "\": container is running: stop the container before removing or force remove"})
		return
	}
	// A named volume survives its container, exactly as the real daemon leaves it:
	// only an explicit volume delete removes it. v=1 takes the anonymous ones,
	// except one another container still mounts: Docker ignores that "in use".
	if volumes {
		for _, m := range c.Mounts {
			if m.Anonymous && !m.Bind && !d.mountedByAnother(c, m.Source) {
				delete(d.volumes, m.Source)
			}
		}
	}
	delete(d.containers, c.Name)
	w.WriteHeader(http.StatusNoContent)
}

// inspectVolume answers a volume inspect as Docker 23 and later do: an anonymous
// volume carries the label com.docker.volume.anonymous, a named one none.
func (d *Docker) inspectVolume(w http.ResponseWriter, name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.driverMissing[name] {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": `error looking up volume plugin gone-driver: plugin "gone-driver" not found`})
		return
	}
	if !d.volumes[name] {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "get " + name + ": no such volume"})
		return
	}
	labels := map[string]string{}
	if d.anonVolumes[name] {
		labels["com.docker.volume.anonymous"] = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{"Name": name, "Driver": "local", "Scope": "local", "Labels": labels})
}

// mountedByAnother reports a container other than c that mounts the volume name.
func (d *Docker) mountedByAnother(c *Container, name string) bool {
	for _, other := range d.containers {
		if other == c {
			continue
		}
		for _, m := range other.Mounts {
			if !m.Bind && m.Source == name {
				return true
			}
		}
	}
	return false
}

func (d *Docker) removeVolume(w http.ResponseWriter, name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.volumes[name] {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "no such volume: " + name})
		return
	}
	if d.failVolumeRemove[name] {
		writeJSON(w, http.StatusConflict, map[string]string{"message": "remove " + name + ": volume is in use"})
		return
	}
	delete(d.volumes, name)
	w.WriteHeader(http.StatusNoContent)
}

// stats answers the one-shot stats read. The CPU counter climbs on every call so
// two samples taken a moment apart produce a real, non-zero CPU percentage.
func (d *Docker) stats(w http.ResponseWriter, id string) {
	d.mu.Lock()
	c := d.find(id)
	if c == nil {
		d.mu.Unlock()
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "No such container: " + id})
		return
	}
	d.cpuTicks += 10_000_000
	cpu := d.cpuTicks
	d.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"read": "2026-01-01T00:00:00Z",
		"cpu_stats": map[string]any{
			"cpu_usage":        map[string]any{"total_usage": cpu, "percpu_usage": []uint64{cpu / 2, cpu / 2}},
			"system_cpu_usage": cpu * 100,
			"online_cpus":      2,
		},
		"memory_stats": map[string]any{
			"usage": 134217728, // 128 MiB
			"limit": 268435456,
			"stats": map[string]any{"inactive_file": 8388608}, // 8 MiB -> 120 MiB reported
		},
	})
}

// logFrame wraps text in Docker's 8-byte multiplexed stream header, which is what
// the daemon sends and what the app has to strip back off.
func logFrame(text string) []byte {
	payload := []byte(text)
	size := len(payload)
	header := []byte{1, 0, 0, 0, byte(size >> 24), byte(size >> 16), byte(size >> 8), byte(size)}
	return append(header, payload...)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// network answers the network endpoints: list (with a label filter), create, inspect
// and remove. A bridge created with options keeps them, as the real daemon does.
func (d *Docker) network(w http.ResponseWriter, r *http.Request, ref string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	find := func(ref string) map[string]any {
		for name, n := range d.networks {
			if name == ref || n["Id"] == ref {
				return n
			}
		}
		return nil
	}
	switch {
	case ref == "" && r.Method == http.MethodGet:
		out := make([]map[string]any, 0, len(d.networks))
		for _, n := range d.networks {
			out = append(out, n)
		}
		writeJSON(w, http.StatusOK, out)
	case ref == "create" && r.Method == http.MethodPost:
		var body struct {
			Name    string
			Driver  string
			Options map[string]string
			Labels  map[string]string
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"message": "fake daemon: unreadable network body"})
			return
		}
		d.nextID++
		id := fmt.Sprintf("net%09d", d.nextID)
		d.networks[body.Name] = map[string]any{
			"Name": body.Name, "Id": id, "Driver": body.Driver, "Options": body.Options, "Labels": body.Labels,
			"IPAM":       map[string]any{"Config": []map[string]any{{"Subnet": "172.30.0.0/16", "Gateway": "172.30.0.1"}}},
			"Containers": map[string]any{},
		}
		writeJSON(w, http.StatusCreated, map[string]any{"Id": id})
	case r.Method == http.MethodPost && (strings.HasSuffix(ref, "/connect") || strings.HasSuffix(ref, "/disconnect")):
		ref, action, _ := strings.Cut(ref, "/")
		n := find(ref)
		var body struct{ Container string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		c := d.find(body.Container)
		if n == nil || c == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "network " + ref + " or container " + body.Container + " not found"})
			return
		}
		if action == "connect" {
			// The endpoint is bound to the network as it is now.
			if c.NetworkIDs == nil {
				c.NetworkIDs = map[string]string{}
			}
			name := n["Name"].(string)
			c.NetworkIDs[name] = n["Id"].(string)
			// Docker adds the endpoint; its own network mode's stays once.
			if name != c.NetworkMode && !slices.Contains(c.ExtraNetworks, name) {
				c.ExtraNetworks = append(c.ExtraNetworks, name)
			}
		}
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodGet:
		if n := find(ref); n != nil {
			writeJSON(w, http.StatusOK, n)
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "network " + ref + " not found"})
	case r.Method == http.MethodDelete:
		if n := find(ref); n != nil {
			delete(d.networks, n["Name"].(string))
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "network " + ref + " not found"})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "fake daemon: no network route " + ref})
	}
}

// fenceCall reports a request about the LAN fence helper container. Called with d.mu held.
func (d *Docker) fenceCall(r *http.Request, path string) bool {
	const helper = "cashpilot-fence"
	if path == "/containers/create" {
		return strings.TrimPrefix(r.URL.Query().Get("name"), "/") == helper
	}
	rest, ok := strings.CutPrefix(path, "/containers/")
	if !ok {
		return false
	}
	id, _, _ := strings.Cut(rest, "/")
	if id == helper {
		return true
	}
	c := d.find(id)
	return c != nil && c.Labels["cashpilot.probe"] == "fence"
}
