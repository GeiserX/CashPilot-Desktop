package runtime

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

// A cleanup a refused deploy still runs (here the removal of the container
// Docker would not start) ignores the caller's cancel, but ends at its own
// bound: a daemon that never answers it cannot keep the deploy, and with it
// the service's lock, for ever.
func TestACleanupTheDaemonNeverAnswersEndsAtItsBound(t *testing.T) {
	docker, p, _ := rollbackDaemon(t)
	svc := plainEarner()
	node := containerName(svc.Slug)
	old := cleanupSlack
	cleanupSlack = 200 * time.Millisecond
	t.Cleanup(func() { cleanupSlack = old })

	docker.FailStartOfNext(node, portRefusal)
	reached, unblock := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(unblock) })
	docker.BeforeCall("DELETE /containers/"+node+"/", func() {
		close(reached)
		<-unblock
	})
	done := make(chan error, 1)
	go func() {
		_, err := p.Deploy(context.Background(), slughold.MintForTest(svc.Slug), DeploySpec{Slug: svc.Slug, Service: svc}, nil)
		done <- err
	}()
	select {
	case err := <-done:
		select {
		case <-reached:
		default:
			t.Fatalf("the deploy returned (%v) without trying to remove the refused container", err)
		}
		if err == nil {
			t.Fatal("a deploy whose start Docker refused succeeded")
		}
	case <-time.After(10 * time.Second): // a watchdog only
		t.Fatal("the deploy still waits on a removal the daemon never answers")
	}
}

// A cleanup's context ends as soon as its caller cancels it, so no timer stays
// behind for the whole bound, and ends by itself at the bound when no one does.
func TestDetachedCleanupEndsOnCancelAndAtItsBound(t *testing.T) {
	ctx, cancel := detachedCleanup(time.Hour)
	cancel()
	select {
	case <-ctx.Done():
	default:
		t.Fatal("the cleanup's context still runs after its cancel")
	}

	ctx, cancel = detachedCleanup(50 * time.Millisecond)
	defer cancel()
	select {
	case <-ctx.Done():
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("the cleanup's context ended with %v, want its deadline", ctx.Err())
		}
	case <-time.After(10 * time.Second): // a watchdog only
		t.Fatal("the cleanup's context outlived its bound")
	}
}

// The fence's view is refreshed when a deploy ends, with a bound of its own
// that starts then: a deploy that took longer than heldChangeBound still
// refreshes it. The recount runs after the deploy returns.
func TestTheFenceRefreshAfterALongDeployStillRuns(t *testing.T) {
	docker, p, _ := rollbackDaemon(t)
	svc := plainEarner()
	node := containerName(svc.Slug)
	prev := heldChangeBound
	heldChangeBound = 200 * time.Millisecond
	t.Cleanup(func() { heldChangeBound = prev })
	p.fence.setOutside(FenceModeOff, nil)

	// The start takes longer than the whole bound.
	docker.BeforeCall("POST /containers/"+node+"/start", func() { time.Sleep(3 * heldChangeBound) })
	if _, err := p.Deploy(context.Background(), slughold.MintForTest(svc.Slug), DeploySpec{Slug: svc.Slug, Service: svc}, nil); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	p.fence.recounts.wait()
	calls := docker.Calls()
	// The node's own start; the fence's helper has starts of its own before it.
	start := slices.IndexFunc(calls, func(c string) bool {
		return strings.HasPrefix(c, "POST /containers/") && strings.HasSuffix(c, "/start")
	})
	if start < 0 {
		t.Fatalf("the deploy never started its container: %v", calls)
	}
	if !slices.Contains(calls[start:], "GET /containers/json") {
		t.Fatalf("no list of the earners after the start: the fence refresh ran on a context that had ended:\n%s", strings.Join(calls, "\n"))
	}
}

// TestDetachedCleanupIsMadeWhereItRuns wants every detachedCleanup call in
// the package made as "ctx, cancel := detachedCleanup(d)", with the cancel
// kept, and never in the arguments of a defer or go statement, whose
// arguments are evaluated when the statement runs: the bound would start
// then, not when the cleanup does.
func TestDetachedCleanupIsMadeWhereItRuns(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range misusedDetachedCleanup(fset, f) {
			t.Error(bad)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if isDetachedCleanupCall(n) {
				seen++
			}
			return true
		})
	}
	// A scan that finds no call proves nothing.
	if seen < 8 {
		t.Fatalf("only %d calls of detachedCleanup found; the scan missed the package", seen)
	}

	// The guard finds the misuses it is for.
	const planted = `package runtime

func eager() { defer refresh(detachedCleanup(bound)) }

func eagerGo() { go refresh(detachedCleanup(bound)) }

func lost() { ctx, _ := detachedCleanup(bound); use(ctx) }

func inline() { use(detachedCleanup(bound)) }

func fine() {
	defer func() {
		ctx, cancel := detachedCleanup(bound)
		defer cancel()
		refresh(ctx)
	}()
}
`
	pf, err := parser.ParseFile(fset, "planted.go", planted, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := misusedDetachedCleanup(fset, pf)
	for _, w := range []string{"planted.go:3:", "planted.go:5:", "planted.go:7:", "planted.go:9:"} {
		if !slices.ContainsFunc(got, func(g string) bool { return strings.HasPrefix(g, w) }) {
			t.Errorf("the guard missed the misuse at %s; it found:\n%s", w, strings.Join(got, "\n"))
		}
	}
	if len(got) != 4 {
		t.Errorf("the guard found %d misuses in the planted code, want 4:\n%s", len(got), strings.Join(got, "\n"))
	}
}

func isDetachedCleanupCall(n ast.Node) bool {
	call, ok := n.(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := call.Fun.(*ast.Ident)
	return ok && id.Name == "detachedCleanup"
}

// misusedDetachedCleanup lists each detachedCleanup call in f that is not the
// whole right side of "ctx, cancel := detachedCleanup(d)" with a kept cancel.
func misusedDetachedCleanup(fset *token.FileSet, f *ast.File) []string {
	ok := map[ast.Node]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		as, isAssign := n.(*ast.AssignStmt)
		if !isAssign || len(as.Lhs) != 2 || len(as.Rhs) != 1 || !isDetachedCleanupCall(as.Rhs[0]) {
			return true
		}
		if id, isIdent := as.Lhs[1].(*ast.Ident); isIdent && id.Name != "_" {
			ok[as.Rhs[0]] = true
		}
		return true
	})
	var bad []string
	ast.Inspect(f, func(n ast.Node) bool {
		if isDetachedCleanupCall(n) && !ok[n] {
			bad = append(bad, fset.Position(n.Pos()).String()+": detachedCleanup outside \"ctx, cancel := detachedCleanup(d)\"")
		}
		return true
	})
	return bad
}
