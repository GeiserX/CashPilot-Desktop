package runtime

import (
	"context"
	"slices"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// DI-2: after URnetwork was removed, the dashboard's fence line still said "In
// place: 2 running earners" next to "Containers up 1", and a reload did not fix
// it. The line reads the cached fence status, which only a deploy and the
// five-minute recheck recounted: a removal, a stop or a start left the old count
// until the next recheck, so whether a person saw it depended on when they
// looked. Each of them now recounts, as a deploy does.
func TestAnEarnerChangeRecountsTheFence(t *testing.T) {
	ctx := context.Background()
	docker, p, _ := rollbackDaemon(t)
	labels := func(slug string) map[string]string {
		return map[string]string{LabelManaged: "true", LabelRuntime: desktopRuntime, LabelService: slug}
	}
	for _, slug := range []string{"earnfm", "proxybase", "urnetwork"} {
		docker.Seed(harness.Container{Name: containerName(slug), Image: "example/" + slug + ":1.0.0", State: "running", Labels: labels(slug), NetworkMode: FenceNetwork})
	}
	// The fence's last check: on, in place, all three earners behind it.
	cli, err := dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	p.fence.setStatus(func(s *FenceStatus) { s.Mode, s.State = FenceModeOn, "applied" })
	p.fence.refreshOutside(ctx, cli)
	inside := func() []string { return p.FenceStatus().Inside }
	if got := inside(); !slices.Equal(got, []string{"earnfm", "proxybase", "urnetwork"}) {
		t.Fatalf("precondition: inside = %v, want [earnfm proxybase urnetwork]", got)
	}

	// The removal on one engine's session (the sweep's) recounts too.
	if err := p.On(cli).Remove(ctx, slughold.MintForTest("earnfm"), "earnfm", RemoveOptions{}); err != nil {
		t.Fatalf("bound Remove: %v", err)
	}
	if got := inside(); !slices.Equal(got, []string{"proxybase", "urnetwork"}) {
		t.Errorf("after the bound removal of earnfm: inside = %v, want [proxybase urnetwork]", got)
	}

	if err := p.Remove(ctx, slughold.MintForTest("urnetwork"), "urnetwork", RemoveOptions{}); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if got := inside(); !slices.Equal(got, []string{"proxybase"}) {
		t.Errorf("after removing urnetwork: inside = %v, want [proxybase]; the line would still count the removed earner", got)
	}

	if err := p.Stop(ctx, slughold.MintForTest("proxybase"), "proxybase", 1); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := inside(); len(got) != 0 {
		t.Errorf("after stopping proxybase: inside = %v, want none; a stopped earner is not a running one", got)
	}

	if err := p.Start(ctx, slughold.MintForTest("proxybase"), "proxybase"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := inside(); !slices.Equal(got, []string{"proxybase"}) {
		t.Errorf("after starting proxybase: inside = %v, want [proxybase]", got)
	}
}
