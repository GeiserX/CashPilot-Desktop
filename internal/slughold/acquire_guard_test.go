package slughold

import (
	"go/ast"
	"go/parser"
	"go/types"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// A change the app makes on its own takes a service's lock through a Within
// form (within.go), which hands it a context with a deadline. The bare
// Lock, TryLock and LockAll, and the services wrappers made on them, stay for
// the changes a person starts and waits for. This guard finds every use of
// them in the app and fails on any one this list does not name, and on any
// entry no code uses any more. Each entry says why that place may hold the
// lock with its caller's context.
var bareLockAllowed = map[string]string{
	// The services wrappers over the bare API; their callers are checked.
	"(*internal/services.Manager).lockSlug":    "the bare wrapper itself",
	"(*internal/services.Manager).tryLockSlug": "the bare wrapper itself",

	// Changes a person starts from the window or the web worker (#563 bounds them).
	"(*internal/services.Manager).Stop":                      "user Stop (#563)",
	"(*internal/services.Manager).Start":                     "user Start (#563)",
	"(*internal/services.Manager).Restart":                   "user Restart (#563)",
	"(*internal/services.Manager).StopCopy":                  "user Stop of a copy (#563)",
	"(*internal/services.Manager).StartCopy":                 "user Start of a copy (#563)",
	"(*internal/services.Manager).RestartCopy":               "user Restart of a copy (#563)",
	"(*internal/services.Manager).DeleteCustom":              "user delete of a custom service (#563)",
	"(*internal/services.Manager).StopProxied":               "user Stop of a proxied copy (#563)",
	"(*internal/services.Manager).StartProxied":              "user Start of a proxied copy (#563)",
	"(*internal/services.Manager).DeployProxied":             "user deploy of a proxied copy; a pull may take minutes (#563)",
	"(*internal/services.Manager).RemoveProxied":             "user removal of a proxied copy (#563)",
	"(*internal/services.Manager).DeployRouted":              "user deploy through a route; a pull may take minutes (#563)",
	"(*internal/services.Manager).DeployWallet":              "user wallet change, which redeploys (#563)",
	"(*internal/services.Manager).Remove":                    "user removal (#563)",
	"(*internal/services.Manager).RemoveConfirmed":           "user removal confirmed against its plan (#563)",
	"(*internal/services.Manager).RemoveConfirmedWithReport": "user removal confirmed against its plan with bound volume verification (#563)",
	"(*internal/services.Manager).Restore":                   "user restore; copying the data may take minutes (#563)",
	"(*internal/services.Manager).DiscardRestore":            "user discard of a restore (#563)",
	"main.removeNativeEarner":                                "user uninstall (#563)",
}

// bareLock is every function whose use takes a lock with no deadline.
var bareLock = map[string]bool{
	"(*internal/slughold.Locker).Lock":         true,
	"(*internal/slughold.Locker).TryLock":      true,
	"(*internal/slughold.Locker).LockAll":      true,
	"(*internal/services.Manager).lockSlug":    true,
	"(*internal/services.Manager).tryLockSlug": true,
	// The fence's reconcile lock taken with no context, however it is reached:
	// through its field, or a pointer to it held elsewhere.
	"(*internal/runtime.ctxMutex).Lock": true,
}

// longHeldLock names, as "package.Type.field", each lock besides a service's
// lock that a change holds across runtime calls, and that one made under a
// service's lock waits for. Its bare Lock() counts as a bare lock: the wait
// must end with the change's context (LockCtx).
var longHeldLock = map[string]bool{
	"internal/runtime.fence.reconcileMu": true,
}

// short is a function's full name with the module path cut.
func short(name string) string {
	return strings.ReplaceAll(strings.ReplaceAll(name, modPath+"/", ""), modPath+".", "main.")
}

// bareLocks returns, for each function in files that uses a bare lock, its
// name and where it does.
func (sc *scanner) bareLocks(t *testing.T, path string, files []*ast.File, cgo bool) map[string][]string {
	t.Helper()
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	var typeErrs []error
	conf := types.Config{Importer: sc.imports, FakeImportC: cgo, Error: func(err error) { typeErrs = append(typeErrs, err) }}
	_, err := conf.Check(path, sc.fset, files, info)
	if err != nil && !cgo {
		t.Fatalf("%s does not type-check: %v", path, typeErrs[0])
	}
	found := map[string][]string{}
	// bare is whether callee takes a lock with no deadline: one of bareLock, or
	// a method of an interface that answers as the bare forms do, a token (or
	// tokens) first, which hides a Locker behind dispatch.
	bare := func(callee *types.Func) bool {
		if bareLock[short(callee.FullName())] {
			return true
		}
		sig, _ := callee.Type().(*types.Signature)
		if sig == nil || sig.Recv() == nil || !types.IsInterface(sig.Recv().Type()) || sig.Results().Len() == 0 {
			return false
		}
		first := sig.Results().At(0).Type()
		// A map of tokens (LockAll), also behind an alias of the map type.
		if m, ok := types.Unalias(first).(*types.Map); ok {
			first = m.Elem()
		}
		return isHeldSlug(first)
	}
	refs := func(encl string, n ast.Node) {
		// Every reference counts: a call, a method value or a method expression.
		ast.Inspect(n, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if callee, _ := info.Uses[sel.Sel].(*types.Func); callee != nil && bare(callee) {
				found[encl] = append(found[encl], sc.fset.Position(sel.Pos()).String()+" "+short(callee.FullName()))
			}
			if field := longHeldField(info, sel); field != "" {
				sc.longHeldSeen[field] = true
			}
			// x.<long-held field>.Lock(): the wait has no end.
			if inner, ok := sel.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Lock" {
				if field := longHeldField(info, inner); field != "" {
					found[encl] = append(found[encl], sc.fset.Position(sel.Pos()).String()+" bare Lock of "+field)
				}
			}
			return true
		})
	}
	for _, f := range files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				// A package-level var can hold a bare form as a value.
				refs("the file scope of "+short(path), decl)
				continue
			}
			if fn.Body == nil {
				continue
			}
			obj, _ := info.Defs[fn.Name].(*types.Func)
			if obj == nil {
				continue
			}
			refs(short(obj.FullName()), fn.Body)
		}
	}
	return found
}

// longHeldField is the longHeldLock entry sel selects, or "".
func longHeldField(info *types.Info, sel *ast.SelectorExpr) string {
	selection := info.Selections[sel]
	if selection == nil || selection.Kind() != types.FieldVal {
		return ""
	}
	recv := selection.Recv()
	if ptr, ok := recv.(*types.Pointer); ok {
		recv = ptr.Elem()
	}
	named, ok := types.Unalias(recv).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	key := short(named.Obj().Pkg().Path()) + "." + named.Obj().Name() + "." + sel.Sel.Name
	if !longHeldLock[key] {
		return ""
	}
	return key
}

// bareLocksInApp is bareLocks over the app's packages as they build for goos.
func bareLocksInApp(t *testing.T, goos string, seenLongHeld map[string]bool) map[string][]string {
	t.Helper()
	sc := newScanner(t, goos)
	sc.longHeldSeen = seenLongHeld
	all := map[string][]string{}
	for _, pkg := range sc.pkgs {
		if pkg.ImportPath == thisPkg || !strings.HasPrefix(pkg.ImportPath, modPath) {
			continue
		}
		var files []*ast.File
		for _, name := range slices.Concat(pkg.GoFiles, pkg.CgoFiles) {
			f, err := parser.ParseFile(sc.fset, filepath.Join(pkg.Dir, name), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		for k, v := range sc.bareLocks(t, pkg.ImportPath, files, len(pkg.CgoFiles) > 0) {
			all[k] = append(all[k], v...)
		}
	}
	return all
}

// TestEveryLockIsTakenWithinABound fails on a bare lock outside the list,
// and on an entry of the list nothing uses.
func TestEveryLockIsTakenWithinABound(t *testing.T) {
	used := map[string][]string{}
	seenLongHeld := map[string]bool{}
	for _, goos := range []string{"", "linux", "windows"} {
		for k, v := range bareLocksInApp(t, goos, seenLongHeld) {
			for _, at := range v {
				if !slices.Contains(used[k], at) {
					used[k] = append(used[k], at)
				}
			}
		}
	}
	names := make([]string, 0, len(used))
	for k := range used {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if _, ok := bareLockAllowed[k]; !ok {
			t.Errorf("%s takes a service's lock with no deadline:\n\t%s\nuse a Within form (slughold/within.go), or add it to bareLockAllowed with the reason", k, strings.Join(used[k], "\n\t"))
		}
	}
	for k := range bareLockAllowed {
		if _, ok := used[k]; !ok {
			t.Errorf("bareLockAllowed names %s, which takes no bare lock any more; drop it", k)
		}
	}
	// A long-held lock the scan never saw is renamed or gone: its bare Lock
	// would go unseen.
	for field := range longHeldLock {
		if !seenLongHeld[field] {
			t.Errorf("longHeldLock names %s, which the scan never saw; update it", field)
		}
	}
	// A scan that finds no lock proves nothing.
	if len(used) < 10 {
		t.Fatalf("only %d functions take a bare lock; the scan missed the app's code", len(used))
	}
}

// TestTheLockScanFindsEachBareLock runs the scan on planted code: each bare
// lock is found, a Within form is not.
func TestTheLockScanFindsEachBareLock(t *testing.T) {
	const src = `package planted

import (
	"context"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

var l = slughold.New("")

func bare(ctx context.Context) { _, release, _ := l.Lock(ctx, "a"); release() }

func bareTry() { _, release, _ := l.TryLock("a"); release() }

func bareAll(ctx context.Context) { _, release, _ := l.LockAll(ctx, nil); release() }

func methodValue() { take := l.TryLock; _ = take }

func inClosure() func() { return func() { _, release, _ := l.TryLock("a"); release() } }

var sneakyTryLock = (*slughold.Locker).TryLock

var sneakyLock = l.Lock

type locker interface {
	TryLock(slug string) (slughold.HeldSlug, func(), error)
}

func viaInterface(x locker) { _, release, _ := x.TryLock("a"); release() }

type lockerAll interface {
	LockAll(ctx context.Context, slugs []string) (map[string]slughold.HeldSlug, func(), error)
}

func viaInterfaceAll(ctx context.Context, x lockerAll) { _, release, _ := x.LockAll(ctx, nil); release() }

func bounded(ctx context.Context) {
	_, _, release, _ := l.TryLockWithin(ctx, "a", time.Second)
	release()
	_, _, release, _ = l.LockWithin(ctx, "a", time.Second)
	release()
	_, _, release, _ = l.LockAllWithin(ctx, nil, time.Second)
	release()
}
`
	sc := newScanner(t, "")
	f, err := parser.ParseFile(sc.fset, "planted.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := sc.bareLocks(t, "example.com/planted", []*ast.File{f}, false)
	want := map[string]int{
		"example.com/planted.bare":            1,
		"example.com/planted.bareTry":         1,
		"example.com/planted.bareAll":         1,
		"example.com/planted.methodValue":     1,
		"example.com/planted.inClosure":       1,
		"example.com/planted.viaInterface":    1,
		"example.com/planted.viaInterfaceAll": 1,
		// sneakyTryLock and sneakyLock.
		"the file scope of example.com/planted": 2,
	}
	for w, n := range want {
		if len(found[w]) != n {
			t.Errorf("the scan found %d bare locks in %s, want %d: %v", len(found[w]), w, n, found)
		}
	}
	if len(found) != len(want) {
		t.Errorf("the scan found bare locks in %d functions, want %d: %v", len(found), len(want), found)
	}
}

// TestTheLockScanFindsALockThroughAnotherPackage plants a lock behind an
// interface that one package exports, and a caller in a second package that
// never imports slughold: the scan must still find the bare lock.
func TestTheLockScanFindsALockThroughAnotherPackage(t *testing.T) {
	const lib = `package plantedlib

import (
	"context"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

type ExportedLocker interface {
	TryLock(slug string) (slughold.HeldSlug, func(), error)
}

type Token = slughold.HeldSlug

type AliasLocker interface {
	TryLock(slug string) (Token, func(), error)
}

type TokenMap = map[string]slughold.HeldSlug

type AliasMapLocker interface {
	LockAll(ctx context.Context, slugs []string) (TokenMap, func(), error)
}
`
	const src = `package plantedcross

import (
	"context"

	"example.com/plantedlib"
)

func viaAliasMap(ctx context.Context, x plantedlib.AliasMapLocker) { _, release, _ := x.LockAll(ctx, nil); release() }

func viaOtherPackage(x plantedlib.ExportedLocker) { _, release, _ := x.TryLock("a"); release() }

func viaOtherAlias(x plantedlib.AliasLocker) { _, release, _ := x.TryLock("a"); release() }
`
	sc := newScanner(t, "").planted(t, "example.com/plantedlib", lib)
	f, err := parser.ParseFile(sc.fset, "plantedcross.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := sc.bareLocks(t, "example.com/plantedcross", []*ast.File{f}, false)
	for _, w := range []string{"example.com/plantedcross.viaOtherPackage", "example.com/plantedcross.viaOtherAlias", "example.com/plantedcross.viaAliasMap"} {
		if len(found[w]) != 1 {
			t.Errorf("the scan found %d bare locks in %s, want 1: %v", len(found[w]), w, found)
		}
	}
	if len(found) != 3 {
		t.Errorf("the scan found bare locks in %d functions, want 3: %v", len(found), found)
	}
}

// TestTheLockScanFindsABareLockOfALongHeldField plants a long-held lock, a
// plain sync.Mutex field, and takes it bare, through a method value and with
// a context: only the first is a bare lock.
func TestTheLockScanFindsABareLockOfALongHeldField(t *testing.T) {
	const src = `package plantedfield

import (
	"context"
	"sync"
)

type ctxMutex struct{ sync.Mutex }

func (m *ctxMutex) LockCtx(ctx context.Context) error { m.Mutex.Lock(); return nil }

type fence struct {
	reconcileMu sync.Mutex
	boundedMu   ctxMutex
	otherMu     sync.Mutex
}

type provider struct{ fence *fence }

func bare(p *provider) { p.fence.reconcileMu.Lock(); p.fence.reconcileMu.Unlock() }

func bounded(ctx context.Context, p *provider) { _ = p.fence.boundedMu.LockCtx(ctx); p.fence.boundedMu.Unlock() }

func short(p *provider) { p.fence.otherMu.Lock(); p.fence.otherMu.Unlock() }
`
	longHeldLock["example.com/plantedfield.fence.reconcileMu"] = true
	longHeldLock["example.com/plantedfield.fence.boundedMu"] = true
	t.Cleanup(func() {
		delete(longHeldLock, "example.com/plantedfield.fence.reconcileMu")
		delete(longHeldLock, "example.com/plantedfield.fence.boundedMu")
	})
	sc := newScanner(t, "")
	f, err := parser.ParseFile(sc.fset, "plantedfield.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := sc.bareLocks(t, "example.com/plantedfield", []*ast.File{f}, false)
	if len(found["example.com/plantedfield.bare"]) != 1 || len(found) != 1 {
		t.Errorf("the scan found %v, want one bare lock, in bare", found)
	}
	for _, field := range []string{"example.com/plantedfield.fence.reconcileMu", "example.com/plantedfield.fence.boundedMu"} {
		if !sc.longHeldSeen[field] {
			t.Errorf("the scan never saw %s", field)
		}
	}
}

// TestTheLockScanFindsABareLockThroughAnAlias plants a long-held lock of a
// ctx-aware type and takes it bare through a pointer held in a variable,
// where the field is out of sight: its bare Lock method is still a bare lock.
func TestTheLockScanFindsABareLockThroughAnAlias(t *testing.T) {
	const src = `package plantedalias

import "context"

type ctxMutex struct{ ch chan struct{} }

func (m *ctxMutex) Lock()                             { m.ch <- struct{}{} }
func (m *ctxMutex) LockCtx(ctx context.Context) error { return nil }
func (m *ctxMutex) Unlock()                           { <-m.ch }

type fence struct{ reconcileMu ctxMutex }

func aliased(f *fence) { mu := &f.reconcileMu; mu.Lock(); mu.Unlock() }

func bounded(ctx context.Context, f *fence) { mu := &f.reconcileMu; _ = mu.LockCtx(ctx); mu.Unlock() }
`
	bareLock["(*example.com/plantedalias.ctxMutex).Lock"] = true
	t.Cleanup(func() { delete(bareLock, "(*example.com/plantedalias.ctxMutex).Lock") })
	sc := newScanner(t, "")
	f, err := parser.ParseFile(sc.fset, "plantedalias.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := sc.bareLocks(t, "example.com/plantedalias", []*ast.File{f}, false)
	if len(found["example.com/plantedalias.aliased"]) != 1 || len(found) != 1 {
		t.Errorf("the scan found %v, want one bare lock, in aliased", found)
	}
}
