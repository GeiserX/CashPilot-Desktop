package allow_test

import (
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
)

// loadCatalog is the embedded catalog from the repository root. LoadEmbedded
// falls back to the working folder when the fs holds nothing, so the count
// is checked.
func loadCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	cat, err := catalog.LoadEmbedded(os.DirFS("../../.."))
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.List()) == 0 {
		t.Fatal("the catalog is empty")
	}
	return cat
}

// memBytes parses a mem_limit such as 128m, 256M or 3g.
func memBytes(s string) (int64, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(s, "b")
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "k"):
		mult, s = 1<<10, strings.TrimSuffix(s, "k")
	case strings.HasSuffix(s, "m"):
		mult, s = 1<<20, strings.TrimSuffix(s, "m")
	case strings.HasSuffix(s, "g"):
		mult, s = 1<<30, strings.TrimSuffix(s, "g")
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("not a size: %q", s)
	}
	return n * mult, nil
}

// deviceIDVolumes are the volume_per_copy volumes reviewed as holding only a
// device id, by slug. Traffmonetizer keeps cli_device_ids.json there and nothing
// else (https://hub.docker.com/r/traffmonetizer/cli_v2).
var deviceIDVolumes = map[string][]string{
	"traffmonetizer": {"traffmonetizer-data:/var/lib/tm"},
}

// stateless lists why each slug may not run in the VM: it keeps data, needs
// a device, a GPU or a lot of memory, or is not an active catalog earner.
func stateless(get func(string) (catalog.Service, bool), slugs []string) []error {
	var errs []error
	bad := func(slug, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: %s", slug, fmt.Sprintf(format, args...)))
	}
	for _, slug := range slugs {
		svc, ok := get(slug)
		if !ok {
			bad(slug, "not in the catalog")
			continue
		}
		dc := svc.Docker
		if svc.Status != "active" {
			bad(slug, "status %s", svc.Status)
		}
		if catalog.IsRetired(svc.Status) {
			bad(slug, "retired")
		}
		if svc.Custom {
			bad(slug, "custom")
		}
		if svc.ManualOnly {
			bad(slug, "manual only")
		}
		// A volume_per_copy volume that holds only the copy's device id is let
		// through, and only one reviewed here: an Undo and Install of the VM loses
		// it, and the provider registers the device again once, as it did before
		// the volume existed. Any other volume, or another slug that gains the
		// flag, fails until someone checks what its volume holds.
		if len(dc.Volumes) > 0 && !(dc.PerCopyVolumes() && slices.Equal(dc.Volumes, deviceIDVolumes[slug])) {
			bad(slug, "volume %s", strings.Join(dc.Volumes, ", "))
		}
		if len(dc.CriticalVolumes) > 0 {
			bad(slug, "critical volumes")
		}
		if len(dc.Devices) > 0 {
			bad(slug, "devices %s", strings.Join(dc.Devices, ", "))
		}
		if dc.SerialDevices {
			bad(slug, "serial devices")
		}
		if dc.GPU != nil {
			bad(slug, "docker gpu")
		}
		if svc.Requirements.GPU {
			bad(slug, "needs a gpu")
		}
		if svc.HasNative() {
			bad(slug, "native mode")
		}
		if dc.FenceGated {
			bad(slug, "fence gated")
		}
		if svc.Requirements.ContainerProhibited {
			bad(slug, "container prohibited")
		}
		if svc.Guest != nil && svc.Guest.Refused != "" {
			bad(slug, "guest refused: %s", svc.Guest.Refused)
		}
		switch mem := dc.Resources.MemLimit; {
		case mem == "":
			bad(slug, "no mem_limit")
		default:
			n, err := memBytes(mem)
			if err != nil {
				bad(slug, "mem_limit %s: %v", mem, err)
			} else if n > 256<<20 {
				bad(slug, "mem_limit %s", mem)
			}
		}
	}
	return errs
}

func TestAllowlistIsStateless(t *testing.T) {
	cat := loadCatalog(t)
	if errs := stateless(cat.Get, allow.Slugs); errs != nil {
		t.Fatalf("an allowlisted earner may not run in the VM: %v", errs)
	}

	// The negative case: URnetwork keeps its identity in a volume, and xmrig is
	// a beta miner that asks for 3 GiB.
	errs := stateless(cat.Get, append(slices.Clone(allow.Slugs), "urnetwork", "xmrig"))
	text := fmt.Sprint(errs)
	for _, want := range []string{"urnetwork: volume urnetwork-data", "xmrig: status beta", "xmrig: mem_limit 3g"} {
		if !strings.Contains(text, want) {
			t.Errorf("the check let %q through: %v", want, errs)
		}
	}
	for _, e := range errs {
		if s := e.Error(); !strings.HasPrefix(s, "urnetwork:") && !strings.HasPrefix(s, "xmrig:") {
			t.Errorf("an allowlisted earner failed: %v", e)
		}
	}
	if errs := stateless(cat.Get, []string{"no-such-earner"}); !strings.Contains(fmt.Sprint(errs), "no-such-earner: not in the catalog") {
		t.Errorf("a slug the catalog does not have passed: %v", errs)
	}
}

func TestStatelessCatchesEachField(t *testing.T) {
	// Each check, fed an earner that breaks only it, names that earner. The
	// catalog has no allowlisted earner that breaks most of them, so each
	// case changes a copy of repocket.
	gpu := catalog.GPU{}
	// A volume_per_copy volume the allowlist has not reviewed still fails.
	perCopy := func(volume string) func(*catalog.Service) {
		return func(s *catalog.Service) { s.Docker.Volumes, s.Docker.VolumePerCopy = []string{volume}, true }
	}
	cases := map[string]func(*catalog.Service){
		"status beta":          func(s *catalog.Service) { s.Status = "beta" },
		"retired":              func(s *catalog.Service) { s.Status = "dead" },
		"custom":               func(s *catalog.Service) { s.Custom = true },
		"manual only":          func(s *catalog.Service) { s.ManualOnly = true },
		"volume":               func(s *catalog.Service) { s.Docker.Volumes = []string{"data:/data"} },
		"volume repocket-data": perCopy("repocket-data:/data"),
		"volume /srv/tm":       perCopy("/srv/tm:/data"),
		"critical volumes":     func(s *catalog.Service) { s.Docker.CriticalVolumes = []catalog.CriticalVolume{{}} },
		"devices":              func(s *catalog.Service) { s.Docker.Devices = []string{"/dev/net/tun"} },
		"serial devices":       func(s *catalog.Service) { s.Docker.SerialDevices = true },
		"docker gpu":           func(s *catalog.Service) { s.Docker.GPU = &gpu },
		"needs a gpu":          func(s *catalog.Service) { s.Requirements.GPU = true },
		"native mode":          func(s *catalog.Service) { s.Native.Binaries = []catalog.NativeBinary{{}} },
		"fence gated":          func(s *catalog.Service) { s.Docker.FenceGated = true },
		"container prohibited": func(s *catalog.Service) { s.Requirements.ContainerProhibited = true },
		"guest refused":        func(s *catalog.Service) { s.Guest = &catalog.GuestConfig{Refused: "terms"} },
		"no mem_limit":         func(s *catalog.Service) { s.Docker.Resources.MemLimit = "" },
		"mem_limit 257m":       func(s *catalog.Service) { s.Docker.Resources.MemLimit = "257m" },
	}
	base, ok := loadCatalog(t).Get("repocket")
	if !ok {
		t.Fatal("no repocket")
	}
	for want, change := range cases {
		svc := base
		svc.Docker.Volumes = slices.Clone(base.Docker.Volumes)
		change(&svc)
		get := func(string) (catalog.Service, bool) { return svc, true }
		errs := stateless(get, []string{"repocket"})
		if !strings.Contains(fmt.Sprint(errs), "repocket: "+want) {
			t.Errorf("%s: the check let it through: %v", want, errs)
		}
	}
}

func TestAllowImagesMatchCatalog(t *testing.T) {
	cat := loadCatalog(t)
	ours := map[string]string{}
	for slug, repo := range allow.Images {
		ours[repo] = slug
	}
	if len(allow.Images) != len(allow.Slugs) {
		t.Fatalf("Images has %d entries for %d slugs", len(allow.Images), len(allow.Slugs))
	}
	for _, slug := range allow.Slugs {
		svc, ok := cat.Get(slug)
		if !ok {
			t.Fatalf("%s is not in the catalog", slug)
		}
		if got := allow.Repository(svc.Docker.Image); got != allow.Images[slug] {
			t.Errorf("%s: the catalog's image is %s, Images says %s", slug, got, allow.Images[slug])
		}
		for arch, ref := range svc.Docker.ImageByArch {
			if got := allow.Repository(ref); got != allow.Images[slug] {
				t.Errorf("%s: the %s image is %s, Images says %s", slug, arch, got, allow.Images[slug])
			}
		}
	}
	// Another earner on one of these repositories would be refused by the gate.
	for _, svc := range cat.List() {
		if allow.Allowed(svc.Slug) {
			continue
		}
		refs := []string{svc.Docker.Image}
		for _, ref := range svc.Docker.ImageByArch {
			refs = append(refs, ref)
		}
		for _, ref := range refs {
			if slug, ok := ours[allow.Repository(ref)]; ok && ref != "" {
				t.Errorf("%s uses %s's image %s", svc.Slug, slug, ref)
			}
		}
	}
}

func TestNameCollisionsAreListed(t *testing.T) {
	cat := loadCatalog(t)
	slugs := map[string]bool{}
	for _, svc := range cat.List() {
		slugs[svc.Slug] = true
		for _, s := range allow.Slugs {
			if strings.HasPrefix(svc.Slug, s+"-") && !slices.Contains(allow.Collisions, svc.Slug) {
				t.Errorf("%s starts with %s- and is not in Collisions", svc.Slug, s)
			}
		}
	}
	for _, c := range allow.Collisions {
		if !slugs[c] {
			t.Errorf("Collisions names %s, which is not a catalog slug", c)
		}
		if allow.Allowed(c) {
			t.Errorf("Collisions names %s, which is allowlisted", c)
		}
	}
}

func TestHostCopyPredicate(t *testing.T) {
	digest := "sha256:" + strings.Repeat("ab", 32)
	cases := []struct {
		name   string
		labels map[string]string
		cname  string
		image  string
		slug   string
		ok     bool
	}{
		{"label alone", map[string]string{"cashpilot.service": "repocket"}, "my-thing", "busybox", "repocket", true},
		{"label of another earner", map[string]string{"cashpilot.service": "honeygain"}, "my-thing", "busybox", "", false},
		{"compose labels, no runtime label", map[string]string{"cashpilot.managed": "true", "cashpilot.service": "proxybase", "cashpilot.deployed-by": "compose"}, "peer", "busybox", "proxybase", true},
		{"name", nil, "cashpilot-repocket", "", "repocket", true},
		{"name with a slash", nil, "/cashpilot-repocket", "", "repocket", true},
		{"copy", nil, "cashpilot-repocket-2", "", "repocket", true},
		{"proxied copy", nil, "cashpilot-repocket-p3", "", "repocket", true},
		{"set aside", nil, "cashpilot-repocket-replaced", "", "repocket", true},
		{"set-aside copy", nil, "cashpilot-repocket-2-replaced", "", "repocket", true},
		{"wallet helper", nil, "cashpilot-repocket-wallet", "", "repocket", true},
		{"new wallet helper", nil, "cashpilot-repocket-wallet-new", "", "repocket", true},
		{"tunnel", nil, "cashpilot-tunnel-repocket-p3", "", "repocket", true},
		{"staged tunnel", nil, "cashpilot-tunnel-repocket-p3-next", "", "repocket", true},
		{"upper case name", nil, "CashPilot-Repocket", "", "repocket", true},
		{"looks like a copy", nil, "cashpilot-repocket-anything", "", "repocket", true},
		{"proxybase", nil, "cashpilot-proxybase", "", "proxybase", true},
		{"proxybase copy", nil, "cashpilot-proxybase-2", "", "proxybase", true},
		{"proxybase markets", nil, "cashpilot-proxybase-xyz", "", "", false},
		{"proxybase markets copy", nil, "cashpilot-proxybase-xyz-2", "", "", false},
		{"proxybase markets proxied", nil, "cashpilot-proxybase-xyz-p3", "", "", false},
		{"proxybase markets tunnel", nil, "cashpilot-tunnel-proxybase-xyz-p3", "", "", false},
		{"another earner's name", nil, "cashpilot-honeygain", "", "", false},
		{"a prefix without a dash", nil, "cashpilot-repocketx", "", "", false},
		{"no cashpilot prefix", nil, "repocket", "", "", false},
		{"image with registry, tag and digest", nil, "x", "docker.io/repocket/repocket:1.2@" + digest, "repocket", true},
		{"upper case image", nil, "x", "Repocket/Repocket:Latest", "repocket", true},
		{"image by digest", nil, "x", "repocket/repocket@" + digest, "repocket", true},
		{"image with a tag only", nil, "x", "traffmonetizer/cli_v2:arm64v8", "traffmonetizer", true},
		{"ghcr image", nil, "x", "ghcr.io/proxybaseorg/peer-cli:1", "proxybase", true},
		{"index.docker.io", nil, "x", "index.docker.io/proxyrack/pop", "proxyrack", true},
		{"a custom service on repocket's image", map[string]string{"cashpilot.managed": "true", "cashpilot.service": "custom-x", "cashpilot.custom": "true"}, "cashpilot-custom-x", "repocket/repocket@" + digest, "repocket", true},
		{"plain honeygain", map[string]string{"cashpilot.managed": "true", "cashpilot.service": "honeygain", "cashpilot.runtime": "existing-docker"}, "cashpilot-honeygain", "honeygain/honeygain:0.8", "", false},
		{"image by id", nil, "x", digest, "", false},
	}
	for _, c := range cases {
		slug, ok := allow.IsHostCopy(c.labels, c.cname, c.image)
		if ok != c.ok || slug != c.slug {
			t.Errorf("%s: IsHostCopy = %q, %v; want %q, %v", c.name, slug, ok, c.slug, c.ok)
		}
	}
}

func TestRepository(t *testing.T) {
	cases := map[string]string{
		"repocket/repocket":                      "repocket/repocket",
		"repocket/repocket:1":                    "repocket/repocket",
		"registry-1.docker.io/repocket/repocket": "repocket/repocket",
		"localhost:5000/repocket/repocket:1":     "localhost:5000/repocket/repocket",
		"localhost:5000/repocket/repocket":       "localhost:5000/repocket/repocket",
		"/repocket/repocket":                     "repocket/repocket",
		"":                                       "",
	}
	for ref, want := range cases {
		if got := allow.Repository(ref); got != want {
			t.Errorf("Repository(%q) = %q, want %q", ref, got, want)
		}
	}
}

func TestReadGate(t *testing.T) {
	uid := os.Getuid()
	id := strings.Repeat("0a", 16)
	write := func(t *testing.T, body string) string {
		path := filepath.Join(t.TempDir(), "install.json")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	doc := func(owner, phase, installID string) string {
		return `{"schema":1,"install_id":` + strconv.Quote(installID) + `,"owner_uid":` + owner + `,"phase":` + strconv.Quote(phase) + `}`
	}
	me := strconv.Itoa(uid)
	cases := []struct {
		name   string
		path   func(t *testing.T) string
		closed bool
		id     string
	}{
		{"missing", func(t *testing.T) string { return filepath.Join(t.TempDir(), "install.json") }, false, ""},
		{"installing", func(t *testing.T) string { return write(t, doc(me, "installing", id)) }, true, id},
		{"ready", func(t *testing.T) string { return write(t, doc(me, "ready", id)) }, true, id},
		{"removing", func(t *testing.T) string { return write(t, doc(me, "removing", id)) }, true, id},
		{"unknown phase", func(t *testing.T) string { return write(t, doc(me, "paused", id)) }, true, id},
		{"no phase", func(t *testing.T) string { return write(t, `{"owner_uid":`+me+`}`) }, true, ""},
		{"removed", func(t *testing.T) string { return write(t, doc(me, "removed", id)) }, false, id},
		{"another user", func(t *testing.T) string { return write(t, doc(strconv.Itoa(uid+1), "ready", id)) }, false, id},
		{"null owner", func(t *testing.T) string { return write(t, doc("null", "removed", id)) }, true, id},
		{"owner as a string", func(t *testing.T) string { return write(t, doc(strconv.Quote(me), "removed", id)) }, true, id},
		{"owner as a fraction", func(t *testing.T) string { return write(t, doc(me+".5", "removed", id)) }, true, id},
		{"no owner", func(t *testing.T) string { return write(t, `{"phase":"removed"}`) }, true, ""},
		{"garbage", func(t *testing.T) string { return write(t, "{not json") }, true, ""},
		{"cut short", func(t *testing.T) string { return write(t, doc(strconv.Itoa(uid+1), "removed", id)[:40]) }, true, ""},
		{"a file where its folder should be", func(t *testing.T) string {
			// Windows reports this path as missing, not as ENOTDIR. The gate
			// is on only on Linux (securevm_gate_linux.go).
			if goruntime.GOOS == "windows" {
				t.Skip("Windows reads a file in the folder's place as missing")
			}
			return filepath.Join(write(t, "x"), "install.json")
		}, true, ""},
		{"a JSON array", func(t *testing.T) string { return write(t, "[]") }, true, ""},
		{"null", func(t *testing.T) string { return write(t, "null") }, true, ""},
		{"a folder", func(t *testing.T) string {
			path := filepath.Join(t.TempDir(), "install.json")
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
			return path
		}, true, ""},
		{"a symlink", func(t *testing.T) string {
			target := write(t, doc(me, "removed", id))
			link := filepath.Join(t.TempDir(), "install.json")
			if err := os.Symlink(target, link); err != nil {
				t.Skip("no symlinks here:", err)
			}
			return link
		}, true, ""},
		{"too big", func(t *testing.T) string {
			return write(t, doc(me, "removed", id)+strings.Repeat(" ", 256<<10))
		}, true, ""},
		{"a bad install_id", func(t *testing.T) string { return write(t, doc(me, "ready", "ABC")) }, true, ""},
		{"an install_id that is not a string", func(t *testing.T) string {
			return write(t, `{"install_id":7,"owner_uid":`+me+`,"phase":"ready"}`)
		}, true, ""},
	}
	owned := map[string]bool{"installing": true, "ready": true, "removing": true, "unknown phase": true, "no phase": true, "removed": true,
		"a bad install_id": true, "an install_id that is not a string": true}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := allow.ReadGate(c.path(t), uid)
			if st.Closed != c.closed || st.InstallID != c.id {
				t.Errorf("ReadGate = %+v; want closed %v, install_id %q", st, c.closed, c.id)
			}
			// Owned only when owner_uid is an integer equal to this uid.
			if want := owned[c.name]; st.Owned != want {
				t.Errorf("ReadGate = %+v; want owned %v", st, want)
			}
		})
	}
}

// ReadGate reports the phase install.json names, whatever the gate reads of
// it: the gate stays closed while Undo runs, and the sweep reads the phase
// to stop once Undo starts.
func TestReadGatePhase(t *testing.T) {
	me := strconv.Itoa(os.Getuid())
	id := strings.Repeat("0a", 16)
	for body, want := range map[string]allow.GateState{
		`{"install_id":"` + id + `","owner_uid":` + me + `,"phase":"removing"}`: {Closed: true, InstallID: id, Phase: "removing"},
		`{"install_id":"` + id + `","owner_uid":` + me + `,"phase":"ready"}`:    {Closed: true, InstallID: id, Phase: "ready"},
		`{"install_id":"` + id + `","owner_uid":` + me + `,"phase":"removed"}`:  {InstallID: id, Phase: "removed"},
		`{"install_id":"` + id + `","owner_uid":` + me + `,"phase":7}`:          {Closed: true, InstallID: id},
	} {
		path := filepath.Join(t.TempDir(), "install.json")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		st := allow.ReadGate(path, os.Getuid())
		if st.Closed != want.Closed || st.InstallID != want.InstallID || st.Phase != want.Phase {
			t.Errorf("%s: ReadGate = %+v, want %+v", body, st, want)
		}
	}
}

// Two reads of an engine are one engine at one address with the same ID, or,
// when neither names an ID, on the same socket file. A missing name is never
// proof: an ID on one side only, or a read that names nothing to check, is
// never the same engine.
func TestEngineRefSame(t *testing.T) {
	const at = "unix:///var/run/docker.sock"
	first := allow.EngineRef{Addr: at, Socket: allow.SocketID{Dev: 1, Ino: 7}, Daemon: "engine-a"}
	for _, c := range []struct {
		name string
		then allow.EngineRef
		same bool
	}{
		{"the same read", first, true},
		{"the engine started again", allow.EngineRef{Addr: at, Socket: allow.SocketID{Dev: 1, Ino: 8}, Daemon: "engine-a"}, true},
		{"another engine at the path", allow.EngineRef{Addr: at, Socket: allow.SocketID{Dev: 1, Ino: 8}, Daemon: "engine-b"}, false},
		{"another engine on a socket file of the same inode", allow.EngineRef{Addr: at, Socket: first.Socket, Daemon: "engine-b"}, false},
		{"an ID on one side only, the same socket file", allow.EngineRef{Addr: at, Socket: first.Socket}, false},
		{"an ID on one side only, another socket file", allow.EngineRef{Addr: at, Socket: allow.SocketID{Dev: 1, Ino: 8}}, false},
		{"another address", allow.EngineRef{Addr: "unix:///run/user/1000/docker.sock", Socket: first.Socket, Daemon: "engine-a"}, false},
	} {
		if got := first.Same(c.then); got != c.same || c.then.Same(first) != c.same {
			t.Errorf("%s: Same = %v, want %v", c.name, got, c.same)
		}
	}
	const tcp = "tcp://198.51.100.7:2376"
	podman := allow.EngineRef{Addr: at, Socket: first.Socket}
	for _, c := range []struct {
		name  string
		r, o  allow.EngineRef
		same  bool
		check bool
	}{
		{"no ID on either side, the same socket file", podman, podman, true, true},
		{"no ID on either side, another socket file", podman, allow.EngineRef{Addr: at, Socket: allow.SocketID{Dev: 1, Ino: 8}}, false, true},
		{"tcp, the same ID", allow.EngineRef{Addr: tcp, Daemon: "engine-a"}, allow.EngineRef{Addr: tcp, Daemon: "engine-a"}, true, true},
		{"tcp, an ID on one side only", allow.EngineRef{Addr: tcp, Daemon: "engine-a"}, allow.EngineRef{Addr: tcp}, false, true},
		{"tcp with no ID, itself", allow.EngineRef{Addr: tcp}, allow.EngineRef{Addr: tcp}, false, false},
		{"a socket never read, itself", allow.EngineRef{Addr: at}, allow.EngineRef{Addr: at}, false, false},
	} {
		if got := c.r.Same(c.o); got != c.same || c.o.Same(c.r) != c.same {
			t.Errorf("%s: Same = %v, want %v", c.name, got, c.same)
		}
		if got := c.r.Verifiable(); got != c.check {
			t.Errorf("%s: Verifiable = %v, want %v", c.name, got, c.check)
		}
	}
}
