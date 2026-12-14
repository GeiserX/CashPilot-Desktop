package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// twoLeftovers deploys two services and sets both aside, as two deploys that
// died midway leave them. The fake lists orderly's first.
func twoLeftovers(t *testing.T) (docker *harness.Docker, p *DockerProvider, put func() map[string]bool) {
	t.Helper()
	docker, p, _ = rollbackDaemon(t)
	first, second := plainEarner(), plainEarner()
	second.Slug, second.Docker.Volumes, second.Docker.Ports = "pending", nil, nil
	for _, s := range []catalog.Service{first, second} {
		if _, err := p.Deploy(context.Background(), slughold.MintForTest(s.Slug), DeploySpec{Slug: s.Slug, Service: s}, nil); err != nil {
			t.Fatalf("deploy %s: %v", s.Slug, err)
		}
		node := containerName(s.Slug)
		docker.SetState(node, "exited")
		docker.Rename(node, node+setAsideSuffix)
	}
	return docker, p, func() map[string]bool {
		out := map[string]bool{}
		for _, slug := range []string{first.Slug, second.Slug} {
			_, ok := docker.Container(containerName(slug))
			out[slug] = ok
		}
		return out
	}
}

func setSetAsideBudget(t *testing.T, d time.Duration) {
	t.Helper()
	prev := setAsideBudget
	setAsideBudget = d
	t.Cleanup(func() { setAsideBudget = prev })
}

// The recovery at app start has one budget for every leftover. A wait for one
// service's lock that spends it leaves the next leftover too, instead of
// starting a fresh wait for each.
func TestRecoveryWaitsForLocksWithinOneBudget(t *testing.T) {
	_, p, put := twoLeftovers(t)
	setSetAsideBudget(t, 100*time.Millisecond)
	_, release, err := p.fence.slugs.get().Lock(context.Background(), "orderly")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	p.RecoverSetAside(context.Background())
	if got := put(); got["orderly"] || got["pending"] {
		t.Fatalf("put back = %v, want neither: the wait for orderly's lock spent the budget", got)
	}
}

// The Docker calls that settle a leftover count against the same budget: a
// daemon that stops answering in the middle ends the recovery at the budget,
// and the leftovers after it wait for the next start.
func TestRecoveryDockerCallsCountAgainstTheBudget(t *testing.T) {
	docker, p, put := twoLeftovers(t)
	setSetAsideBudget(t, 100*time.Millisecond)
	unblock := make(chan struct{})
	docker.BeforeCall("GET /containers/"+containerName("orderly")+setAsideSuffix+"/json", func() { <-unblock })
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.RecoverSetAside(context.Background())
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		close(unblock)
		<-done
		t.Fatal("the recovery still waits on a Docker call after its budget")
	}
	close(unblock)
	if got := put(); got["pending"] {
		t.Fatalf("put back = %v, want pending left for the next start", got)
	}
}
