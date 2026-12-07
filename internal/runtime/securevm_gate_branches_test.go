//go:build !windows

package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
)

// The gate is on every branch of dockerClient: DOCKER_HOST (tcp), a socket
// found in the home folder (unix), a context with TLS, and the host
// argument, tcp or unix. On each, a ping and a list reach the fake daemon, a start of
// another container reaches it, and a start of a repocket-labelled one is
// refused.
func TestGateHookOnEveryBranch(t *testing.T) {
	branches := map[string]func(t *testing.T) (*harness.Docker, func() (*client.Client, error)){
		"tcp": func(t *testing.T) (*harness.Docker, func() (*client.Client, error)) {
			dockerHostEnv(t)
			docker := harness.NewDocker()
			t.Cleanup(docker.Close)
			t.Setenv("DOCKER_HOST", docker.Host())
			return docker, func() (*client.Client, error) { return dockerClient() }
		},
		"unix": func(t *testing.T) (*harness.Docker, func() (*client.Client, error)) {
			home := dockerHostEnv(t)
			sock := filepath.Join(home, ".docker", "run", "docker.sock")
			if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
				t.Fatal(err)
			}
			docker, err := harness.NewDockerUnix(sock)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(docker.Close)
			return docker, func() (*client.Client, error) { return dockerClient() }
		},
		"tls context": func(t *testing.T) (*harness.Docker, func() (*client.Client, error)) {
			home := dockerHostEnv(t)
			docker := harness.NewDockerTLS()
			t.Cleanup(docker.Close)
			writeContextTLS(t, home, "box", docker.Host(), true, true)
			return docker, func() (*client.Client, error) { return dockerClient() }
		},
		// An explicit unix:// host builds its own options, without FromEnv.
		// The env TLS is set, so the row also shows it stays off the socket.
		"unix host argument": func(t *testing.T) (*harness.Docker, func() (*client.Client, error)) {
			home := dockerHostEnv(t)
			sock := filepath.Join(home, "engine", "docker.sock")
			if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
				t.Fatal(err)
			}
			docker, err := harness.NewDockerUnix(sock)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(docker.Close)
			certs := filepath.Join(home, "certs")
			if err := os.MkdirAll(certs, 0o700); err != nil {
				t.Fatal(err)
			}
			writeDockerCerts(t, certs)
			t.Setenv("DOCKER_CERT_PATH", certs)
			t.Setenv("DOCKER_TLS_VERIFY", "1")
			return docker, func() (*client.Client, error) { return dockerClient(dockerAt{host: "unix://" + sock}) }
		},
		"host argument": func(t *testing.T) (*harness.Docker, func() (*client.Client, error)) {
			dockerHostEnv(t)
			docker := harness.NewDocker()
			t.Cleanup(docker.Close)
			return docker, func() (*client.Client, error) { return dockerClient(dockerAt{host: docker.Host()}) }
		},
	}
	for name, setup := range branches {
		t.Run(name, func(t *testing.T) {
			docker, build := setup(t)
			install := filepath.Join(t.TempDir(), "install.json")
			t.Cleanup(SetSecureVMGateForTest(install))
			writeGateInstall(t, install, os.Getuid(), "ready")
			earner := docker.Seed(harness.Container{Name: "pawns", Image: "busybox:1", Labels: map[string]string{LabelService: "repocket"}})
			other := docker.Seed(harness.Container{Name: "something-else", Image: "busybox:1"})
			cli, err := build()
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := cli.Ping(ctx, client.PingOptions{NegotiateAPIVersion: true}); err != nil {
				t.Fatalf("ping: %v", err)
			}
			if _, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true}); err != nil {
				t.Fatalf("list: %v", err)
			}
			if _, err := cli.ContainerStart(ctx, other, client.ContainerStartOptions{}); err != nil {
				t.Fatalf("start of another container: %v", err)
			}
			if _, err := cli.ContainerStart(ctx, earner, client.ContainerStartOptions{}); !errors.Is(err, ErrInSecureVM) {
				t.Fatalf("start of repocket = %v, want ErrInSecureVM", err)
			}
			calls := docker.Calls()
			for _, want := range []string{"GET /containers/json", "POST /containers/" + other + "/start"} {
				if !slices.Contains(calls, want) {
					t.Errorf("%s never reached the daemon: %v", want, calls)
				}
			}
			if slices.Contains(calls, "POST /containers/"+earner+"/start") {
				t.Errorf("the start of repocket reached the daemon: %v", calls)
			}
		})
	}
}
