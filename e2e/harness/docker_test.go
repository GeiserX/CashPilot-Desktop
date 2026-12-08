package harness

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/moby/moby/client"
)

func call(t *testing.T, d *Docker, method, path, body string) int {
	t.Helper()
	req, err := http.NewRequest(method, d.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// A deleted build is gone, as on Docker: an inspect or a create of it answers
// that the image is missing, until a pull brings it back.
func TestADeletedImageIsGoneUntilItIsPulledAgain(t *testing.T) {
	d := NewDocker()
	defer d.Close()
	d.SetImage("example/app:latest", "sha256:one", "sha256:d1")
	if code := call(t, d, http.MethodGet, "/images/example/app:latest/json", ""); code != http.StatusOK {
		t.Fatalf("inspect before the delete = %d", code)
	}
	if code := call(t, d, http.MethodDelete, "/images/sha256:one", ""); code != http.StatusOK {
		t.Fatalf("delete = %d", code)
	}
	for _, ref := range []string{"sha256:one", "example/app:latest"} {
		if code := call(t, d, http.MethodGet, "/images/"+ref+"/json", ""); code != http.StatusNotFound {
			t.Fatalf("inspect of %s after the delete = %d; want 404", ref, code)
		}
	}
	if code := call(t, d, http.MethodPost, "/containers/create?name=a", `{"Image":"example/app:latest"}`); code != http.StatusNotFound {
		t.Fatalf("create from a deleted image = %d; want 404", code)
	}
	// Control: another image is still there, and a pull brings the build back.
	if code := call(t, d, http.MethodGet, "/images/example/other:1/json", ""); code != http.StatusOK {
		t.Fatalf("inspect of another image = %d", code)
	}
	if code := call(t, d, http.MethodPost, "/images/create?fromImage=example/app&tag=latest", ""); code != http.StatusOK {
		t.Fatalf("pull = %d", code)
	}
	if code := call(t, d, http.MethodGet, "/images/sha256:one/json", ""); code != http.StatusOK {
		t.Fatalf("inspect after the pull = %d; want 200", code)
	}
}

// The default build of a tag, one SetImage never named, is deleted and pulled
// back the same way.
func TestADeletedDefaultBuildIsGoneUntilItIsPulledAgain(t *testing.T) {
	d := NewDocker()
	defer d.Close()
	if code := call(t, d, http.MethodDelete, "/images/sha256:example/app:latest", ""); code != http.StatusOK {
		t.Fatalf("delete = %d", code)
	}
	if code := call(t, d, http.MethodGet, "/images/example/app:latest/json", ""); code != http.StatusNotFound {
		t.Fatalf("inspect of the tag after the delete = %d; want 404", code)
	}
	if code := call(t, d, http.MethodPost, "/containers/create?name=a", `{"Image":"example/app:latest"}`); code != http.StatusNotFound {
		t.Fatalf("create from a deleted image = %d; want 404", code)
	}
	if code := call(t, d, http.MethodPost, "/images/create?fromImage=example/app&tag=latest", ""); code != http.StatusOK {
		t.Fatalf("pull = %d", code)
	}
	if code := call(t, d, http.MethodGet, "/images/example/app:latest/json", ""); code != http.StatusOK {
		t.Fatalf("inspect after the pull = %d; want 200", code)
	}
}

// A bind at a path the image declares as a VOLUME is that path's mount: Docker
// makes no anonymous volume there.
func TestABindAtAnImageVolumePathGetsNoAnonymousVolume(t *testing.T) {
	d := NewDocker()
	defer d.Close()
	d.SetImage("example/app:latest", "sha256:one", "")
	d.SetImageVolumes("sha256:one", "/data", "/cache")
	body := `{"Image":"example/app:latest","HostConfig":{"Mounts":[{"Type":"bind","Source":"/host/data","Target":"/data"}]}}`
	if code := call(t, d, http.MethodPost, "/containers/create?name=a", body); code != http.StatusCreated {
		t.Fatalf("create = %d", code)
	}
	c, _ := d.Container("a")
	var anonymous []string
	for _, m := range c.Mounts {
		if m.Anonymous {
			anonymous = append(anonymous, m.Target)
		}
	}
	if len(anonymous) != 1 || anonymous[0] != "/cache" {
		t.Fatalf("anonymous volumes at %v; want /cache only", anonymous)
	}
}

// A network connect adds the endpoint, as Docker does: the next inspect
// lists the network with its ID beside the network mode's. Connecting the
// network mode's own network rebinds its endpoint and never lists it twice.
func TestANetworkConnectAddsTheEndpoint(t *testing.T) {
	d := NewDocker()
	defer d.Close()
	cli, err := client.NewClientWithOpts(client.WithHost(d.Host()))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	ctx := context.Background()
	id := d.Seed(Container{Name: "earner", Image: "example/app:1", State: "running", NetworkMode: "bridge"})
	created, err := cli.NetworkCreate(ctx, "extra-net", client.NetworkCreateOptions{Driver: "bridge"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.NetworkConnect(ctx, "extra-net", client.NetworkConnectOptions{Container: id}); err != nil {
		t.Fatal(err)
	}
	r, err := cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	nets := r.Container.NetworkSettings.Networks
	if ep, ok := nets["extra-net"]; !ok || ep.NetworkID != created.ID {
		t.Fatalf("networks %v: extra-net missing or not bound to %s", nets, created.ID)
	}
	if _, ok := nets["bridge"]; !ok {
		t.Fatalf("networks %v: bridge went", nets)
	}

	fenced := d.Seed(Container{Name: "fenced", Image: "example/app:1", State: "running", NetworkMode: "fence-net"})
	fence, err := cli.NetworkCreate(ctx, "fence-net", client.NetworkCreateOptions{Driver: "bridge"})
	if err != nil {
		t.Fatal(err)
	}
	d.SetNetworkID("fenced", "fence-net", "net-gone")
	if _, err := cli.NetworkConnect(ctx, "fence-net", client.NetworkConnectOptions{Container: fenced}); err != nil {
		t.Fatal(err)
	}
	r, err = cli.ContainerInspect(ctx, fenced, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ep, ok := r.Container.NetworkSettings.Networks["fence-net"]; !ok || ep.NetworkID != fence.ID {
		t.Fatalf("fence-net %+v, want bound to %s", r.Container.NetworkSettings.Networks, fence.ID)
	}
	if c, _ := d.Container("fenced"); slices.Contains(c.ExtraNetworks, "fence-net") {
		t.Fatalf("fence-net listed twice: %v", c.ExtraNetworks)
	}
}
