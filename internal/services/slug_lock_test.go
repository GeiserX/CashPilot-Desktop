package services

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/e2e/harness"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm/allow"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// twoProcesses is two Desktop processes on one data folder and one Docker
// engine, as the window and the --daemon helper are: each has its own
// connection to the store and its own manager. The example service is
// deployed through a, with its token saved, and a proxy is ready for a
// proxied copy.
type twoProcesses struct {
	docker *harness.Docker
	dir    string
	sa, sb *store.Store
	a, b   *Manager
	proxy  int64
}

const tunnelImage = "example/cashpilot-tunnel:1.66.0"

func newTwoProcesses(t *testing.T) *twoProcesses {
	t.Helper()
	p := &twoProcesses{docker: harness.NewDocker()}
	t.Cleanup(p.docker.Close)
	for key, value := range map[string]string{"DOCKER_HOST": p.docker.Host(), "DOCKER_CONTEXT": "", "DOCKER_TLS_VERIFY": "", "DOCKER_CERT_PATH": "", "DOCKER_API_VERSION": "", "CASHPILOT_TUNNEL_IMAGE": tunnelImage} {
		t.Setenv(key, value)
	}
	oldReady, oldIP := runtime.TunnelReadyTimeout, detectOwnIP
	runtime.TunnelReadyTimeout = 2 * time.Second
	detectOwnIP = func(context.Context) string { return "192.0.2.1" }
	t.Cleanup(func() { runtime.TunnelReadyTimeout, detectOwnIP = oldReady, oldIP })
	// What the tunnel writes once the proxy carries it.
	p.docker.SetImageFile(tunnelImage, "/run/ready", []byte(`{"ip":"198.51.100.9","country":"NL"}`+"\n"))
	p.dir, p.sa = newTestStoreInDir(t)
	sb, err := store.Open(p.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Close() })
	p.sb = sb
	p.a = NewManager(runtime.NewDockerProvider(), newRemovalCatalog(t), p.sa)
	p.b = NewManager(runtime.NewDockerProvider(), newRemovalCatalog(t), p.sb)
	if err := p.sa.SaveCredentials("example", map[string]string{"TOKEN": "sample-value"}); err != nil {
		t.Fatal(err)
	}
	p.deploy(t, p.a, 1)
	view, err := p.a.SaveProxy(context.Background(), 0, map[string]string{"name": "Gate", "kind": "http", "host": "203.0.113.50", "port": "8080"})
	if err != nil {
		t.Fatal(err)
	}
	p.proxy = view.ID
	return p
}

func timeout(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// deploy deploys the example service through m with n copies.
func (p *twoProcesses) deploy(t *testing.T, m *Manager, n int) {
	t.Helper()
	if _, err := m.DeployWith(timeout(t), "example", map[string]string{"TOKEN": "sample-value"}, DeployOptions{Instances: &n}); err != nil {
		t.Errorf("deploy: %v", err)
	}
}

// gen is the generation of the example service's row, "" without one.
func (p *twoProcesses) gen(t *testing.T) string {
	t.Helper()
	dep, ok, err := p.sa.GetDeployment("example")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return ""
	}
	return dep.Generation
}

// removeGen is the sweep's removal of the generation gen, in process m.
func (p *twoProcesses) removeGen(t *testing.T, m *Manager, gen string) error {
	t.Helper()
	return m.RemoveOnEngine(timeout(t), "example", allow.EngineRef{}, gen)
}

// consistent fails unless what runs on the engine and what the store records
// of the example service agree, once both processes are done: copy 1 runs
// exactly when the row is there and names it, copies 2 and up run only with
// the row, and each proxied copy's earner and tunnel run exactly when its
// record is there.
func (p *twoProcesses) consistent(t *testing.T) {
	t.Helper()
	dep, row, err := p.sa.GetDeployment("example")
	if err != nil {
		t.Fatal(err)
	}
	first, running := p.docker.Container("cashpilot-example")
	if row != running || (row && dep.ContainerID != first.ID) {
		t.Errorf("row %v (%+v), copy 1 %v (%s)", row, dep, running, first.ID)
	}
	names := p.docker.Names()
	for _, name := range names {
		if rest, ok := strings.CutPrefix(name, "cashpilot-example-"); ok && !strings.HasPrefix(rest, "p") && !row {
			t.Errorf("%s runs with no row", name)
		}
	}
	records, err := p.sa.ListProxiedCopies(p.proxy)
	if err != nil {
		t.Fatal(err)
	}
	recorded := slices.ContainsFunc(records, func(r store.ProxiedCopy) bool { return r.Slug == "example" })
	for _, name := range []string{fmt.Sprintf("cashpilot-example-p%d", p.proxy), fmt.Sprintf("cashpilot-tunnel-example-p%d", p.proxy)} {
		if _, ok := p.docker.Container(name); ok != recorded {
			t.Errorf("%s runs %v, its record is there %v", name, ok, recorded)
		}
	}
}

// gone fails unless nothing of the example service is left: no row, no
// container of it or of its tunnels, and no proxied copy's record.
func (p *twoProcesses) gone(t *testing.T) {
	t.Helper()
	if dep, row, err := p.sa.GetDeployment("example"); err != nil || row {
		t.Errorf("the row: %+v, %v, %v", dep, row, err)
	}
	for _, name := range p.docker.Names() {
		if strings.HasPrefix(name, "cashpilot-example") || strings.HasPrefix(name, "cashpilot-tunnel-example") {
			t.Errorf("%s stayed", name)
		}
	}
	if records, err := p.sa.ListProxiedCopies(p.proxy); err != nil || len(records) != 0 {
		t.Errorf("records %+v, %v", records, err)
	}
}

// Two changes of one service wait for each other, in two processes on one
// data folder and in one process. Changes of two services never do.
func TestOneServiceChangesOneAtATime(t *testing.T) {
	p := newTwoProcesses(t)
	for _, c := range []struct {
		name  string
		other *Manager
		slug  string
		waits bool
	}{
		{"another process, the same service", p.b, "example", true},
		{"this process, the same service", p.a, "example", true},
		{"another process, another service", p.b, "keeper", false},
		{"this process, another service", p.a, "keeper", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			release := sync.OnceFunc(mustLock(t, p.a, "example"))
			t.Cleanup(release)
			// Each returns once the change waits, or is done.
			var done <-chan struct{}
			if c.other == p.b {
				done, _ = inOtherProcess(t, p.dir, "lock:"+c.slug)
			} else {
				done = runQueued(t, func() {
					if release, err := c.other.lockDeploy(c.slug); err == nil {
						release()
					}
				})
			}
			select {
			case <-done:
				if c.waits {
					t.Fatal("the second change ran while the first held the service")
				}
			default:
				if !c.waits {
					t.Fatal("a change of another service waited")
				}
			}
			release()
			<-done
		})
	}
}

// A refresh never waits for a change: it leaves the service that change
// holds as it is. Once the change is done, the next refresh records it.
func TestRefreshLeavesAServiceAChangeHolds(t *testing.T) {
	p := newTwoProcesses(t)
	before, _, _ := p.sa.GetDeployment("example")
	p.docker.SetState("cashpilot-example", "exited")
	release := mustLock(t, p.b, "example")
	deps, err := p.a.Refresh(timeout(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) != 1 || deps[0].Status != before.Status {
		t.Fatalf("a refresh wrote a held service: %+v", deps)
	}
	release()
	if deps, err = p.a.Refresh(timeout(t)); err != nil || len(deps) != 1 || deps[0].Status != "exited" {
		t.Fatalf("the next refresh: %+v, %v", deps, err)
	}
}

// A refresh reads the engine, then writes what it read. A deploy in another
// process asked for between the two, here as the refresh reads copy 1's
// stats after the list, waits for the refresh, so the refresh never writes
// the old container over the deploy's row.
func TestRefreshNeverWritesOverADeployMadeWhileItRan(t *testing.T) {
	p := newTwoProcesses(t)
	var done <-chan struct{}
	p.docker.BeforeCall("GET /containers/cashpilot-example/stats", func() {
		done = runQueued(t, func() { p.deploy(t, p.b, 1) })
	})
	if _, err := p.a.Refresh(timeout(t)); err != nil {
		t.Fatal(err)
	}
	if done == nil {
		t.Fatal("the deploy never ran")
	}
	<-done
	p.consistent(t)
}

// Codex finding 2, copies: a deploy records the row after copy 1 and makes
// copies 2 and up after that. A removal in another process asked for between
// the two waits for the deploy, and then takes the copies with the row.
func TestARemovalNeverLeavesCopiesADeployMakesAfterTheRow(t *testing.T) {
	p := newTwoProcesses(t)
	var done <-chan struct{}
	// The second create is copy 2's: copy 1 and its row are made.
	p.docker.BeforeCall("POST /containers/create", func() {
		p.docker.BeforeCall("POST /containers/create", func() {
			gen := p.gen(t)
			done = runQueued(t, func() {
				if err := p.removeGen(t, p.b, gen); err != nil {
					t.Errorf("removal: %v", err)
				}
			})
		})
	})
	p.deploy(t, p.a, 3)
	if done == nil {
		t.Fatal("the removal never ran")
	}
	<-done
	p.consistent(t)
}

// Codex finding 2, proxied copies: a proxied copy's record is saved before
// its tunnel and earner are made. A removal in another process asked for
// between the two waits for the add, and then takes the pair with the record.
func TestARemovalNeverLeavesAProxiedCopyAddedBeforeIt(t *testing.T) {
	p := newTwoProcesses(t)
	var done <-chan struct{}
	p.docker.BeforeCall("POST /containers/create", func() {
		gen := p.gen(t)
		done = runQueued(t, func() {
			if err := p.removeGen(t, p.b, gen); err != nil {
				t.Errorf("removal: %v", err)
			}
		})
	})
	if _, err := p.a.DeployProxied(timeout(t), "example", p.proxy); err != nil {
		t.Fatal(err)
	}
	if done == nil {
		t.Fatal("the removal never ran")
	}
	<-done
	p.consistent(t)
}

// Codex finding 3: a proxied copy asked for in another process while a
// removal runs, after the removal read the row, waits for the removal: whether
// it is asked for as the removal lists the proxied copies, or after they went,
// as it lists copies 2 and up. The removal takes the whole service, and the
// add then finds no service to add a copy of. Nothing of the service is left.
func TestAProxiedCopyAskedForDuringARemovalWaitsForIt(t *testing.T) {
	for _, c := range []struct {
		name string
		// skip is how many lists of the removal go before the add.
		skip int
	}{
		{"as the proxied copies are listed", 0},
		{"as copies 2 and up are listed", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newTwoProcesses(t)
			var done <-chan struct{}
			var waited func() bool
			var addErr error
			var hook func()
			left := c.skip
			hook = func() {
				if left > 0 {
					left--
					p.docker.BeforeCall("GET /containers/json", hook)
					return
				}
				done, waited = runWaiting(t, func() { _, addErr = p.b.DeployProxied(timeout(t), "example", p.proxy) })
			}
			p.docker.BeforeCall("GET /containers/json", hook)
			if err := p.removeGen(t, p.a, p.gen(t)); err != nil {
				t.Fatalf("removal: %v", err)
			}
			if done == nil {
				t.Fatal("the add never ran")
			}
			<-done
			if !waited() {
				t.Fatal("the add did not wait for the removal")
			}
			if want := i18n.T("go.services.proxy.deployFirst", "name", "Example"); addErr == nil || addErr.Error() != want {
				t.Fatalf("the add answered %v, want %q", addErr, want)
			}
			p.gone(t)
		})
	}
}

// Codex finding 4: a proxied copy outlives redeploys. A removal of the
// generation before the last redeploy, while another process deploys again,
// takes the copy with its record, and that deploy waits for it: what is left
// is the new deploy's row and copy 1, and no proxied copy.
func TestARemovalOfAnOlderGenerationNeverSplitsAProxiedCopy(t *testing.T) {
	p := newTwoProcesses(t)
	if _, err := p.a.DeployProxied(timeout(t), "example", p.proxy); err != nil {
		t.Fatal(err)
	}
	p.deploy(t, p.a, 1)
	gen := p.gen(t)
	earner, ok := p.docker.Container(fmt.Sprintf("cashpilot-example-p%d", p.proxy))
	if !ok {
		t.Fatal("control: no earner")
	}
	// The removal checked the row and listed the proxied copies: the deploy
	// is asked for right before the earner goes.
	var done <-chan struct{}
	var waited func() bool
	deploy := func() {
		if done == nil {
			done, waited = runWaiting(t, func() { p.deploy(t, p.b, 1) })
		}
	}
	p.docker.BeforeCall("POST /containers/"+earner.ID+"/stop", deploy)
	p.docker.BeforeCall("DELETE /containers/"+earner.ID, deploy)
	if err := p.removeGen(t, p.a, gen); err != nil {
		t.Fatalf("removal: %v", err)
	}
	if done == nil {
		t.Fatal("the deploy never ran")
	}
	<-done
	if !waited() {
		t.Fatal("the deploy did not wait for the removal")
	}
	dep, row, err := p.sa.GetDeployment("example")
	if err != nil || !row || dep.Generation == gen {
		t.Fatalf("the row: %+v, %v, %v; want the new deploy's", dep, row, err)
	}
	first, ok := p.docker.Container("cashpilot-example")
	if !ok || first.ID != dep.ContainerID || first.State != "running" {
		t.Fatalf("copy 1: %+v, %v; the row names %s", first, ok, dep.ContainerID)
	}
	if names := p.docker.Names(); !slices.Equal(names, []string{"cashpilot-example"}) {
		t.Fatalf("containers %q, want copy 1 only", names)
	}
	if records, err := p.sa.ListProxiedCopies(p.proxy); err != nil || len(records) != 0 {
		t.Fatalf("records %+v, %v; want none", records, err)
	}
}

// Codex finding 5: a first add of a proxied copy that fails takes its record
// back. Another Desktop process that adds the same copy meanwhile waits for
// it, so the take-back never removes that process's record from under its
// copy. The other process is a real one: this test binary run again.
func TestAFailedAddNeverTakesAnotherProcesssRecord(t *testing.T) {
	p := newTwoProcesses(t)
	tunnel := fmt.Sprintf("cashpilot-tunnel-example-p%d-next", p.proxy)
	var done <-chan struct{}
	var otherErr *error
	p.docker.BeforeCall("POST /containers/create", func() {
		done, otherErr = inOtherProcess(t, p.dir, fmt.Sprintf("add-proxied:%d", p.proxy))
		// This add's own tunnel create fails.
		p.docker.FailCreate(tunnel, "no space left on device")
	})
	if _, err := p.a.DeployProxied(timeout(t), "example", p.proxy); err == nil {
		t.Fatal("the add whose tunnel create fails succeeded")
	}
	if done == nil {
		t.Fatal("the other add never ran")
	}
	<-done
	if *otherErr != nil {
		t.Fatalf("the other process's add: %v", *otherErr)
	}
	p.consistent(t)
}
