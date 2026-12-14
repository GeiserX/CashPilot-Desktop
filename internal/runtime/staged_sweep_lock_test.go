package runtime

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
	"github.com/moby/moby/client"
)

const stagedName = "cashpilot-tunnel-example-p1" + stagedSuffix

// stagedDaemon is a fake Docker with one staged tunnel of the example
// service's copy through proxy 1, old enough to sweep (the fake reports every
// container made at the epoch), and a provider on its own lock folder.
func stagedDaemon(t *testing.T) (*harness.Docker, *DockerProvider, string) {
	t.Helper()
	docker := harness.NewDocker()
	t.Cleanup(docker.Close)
	for key, value := range map[string]string{"DOCKER_HOST": docker.Host(), "DOCKER_TLS_VERIFY": "", "DOCKER_CERT_PATH": "", "DOCKER_API_VERSION": ""} {
		t.Setenv(key, value)
	}
	docker.Seed(harness.Container{Name: stagedName, Image: "example/cashpilot-tunnel:1.66.0", State: "running", Labels: map[string]string{
		LabelManaged: "true", LabelRuntime: desktopRuntime, LabelRole: RoleTunnel, LabelProxy: "1", LabelService: "example",
	}})
	locks := filepath.Join(t.TempDir(), "locks")
	p := NewDockerProvider()
	p.SetSlugLocks(slughold.New(locks))
	return docker, p, locks
}

// B2 item 4. The status read removes a staged tunnel a deploy left behind,
// but never while another Desktop process holds its service: that process's
// deploy may still be waiting to swap it in. The next read, once the service
// is free, removes it.
func TestTheSweepLeavesAStagedTunnelAnotherProcessHolds(t *testing.T) {
	docker, p, locks := stagedDaemon(t)
	_, release, err := slughold.New(locks).Lock(context.Background(), "example")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	if _, err := p.ProxiedStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := docker.Container(stagedName); !ok {
		t.Fatal("the sweep removed a staged tunnel while another process held its service")
	}
	release()
	if _, err := p.ProxiedStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := docker.Container(stagedName); ok {
		t.Fatal("the staged tunnel stayed once its service was free")
	}
}

// B2 item 4. The sweep listed the staged tunnel; before it took the lock,
// the other process's deploy promoted it to the copy's tunnel (a rename, so
// the same container). The sweep looks the staged name up again under the
// lock, and leaves the promoted tunnel alone.
func TestTheSweepLeavesAStagedTunnelPromotedSinceTheList(t *testing.T) {
	docker, p, _ := stagedDaemon(t)
	final := "cashpilot-tunnel-example-p1"
	ran := false
	prev := ownChangeBeforeHold
	ownChangeBeforeHold = func(change, slug string) {
		if change != "staged" || ran {
			return
		}
		ran = true
		cli, err := dockerClient()
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := cli.ContainerRename(context.Background(), stagedName, client.ContainerRenameOptions{NewName: final}); err != nil {
			t.Errorf("promote: %v", err)
		}
	}
	t.Cleanup(func() { ownChangeBeforeHold = prev })
	if _, err := p.ProxiedStatus(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !ran {
		t.Fatal("the sweep never tried the staged tunnel's lock")
	}
	if _, ok := docker.Container(final); !ok {
		t.Fatalf("the sweep removed the tunnel the deploy promoted: %v", docker.Calls())
	}
}
