package runtime

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// dockerClientPackages are the Docker client packages whose constructors
// make a client without the Secure VM gate.
var dockerClientPackages = map[string]bool{
	"github.com/moby/moby/client":     true,
	"github.com/docker/docker/client": true,
}

var dockerConstructors = map[string]bool{"NewClientWithOpts": true, "New": true}

// allowedConstructors are the functions that may build a Docker client:
// dockerClient, which adds the gate, the Windows-only ping of Docker
// Desktop's pipes, where the gate is off anyway, and enginesession.Open,
// which refuses to build one without its request hook (the gate).
var allowedConstructors = map[string]bool{
	"internal/runtime/runtime.go:dockerClient":                       true,
	"internal/runtime/engine_local_windows.go:pingDockerDesktopPipe": true,
	"internal/enginesession/session.go:Open":                         true,
}

// enginesessionPackage builds a session's client (enginesession.Open).
const enginesessionPackage = "github.com/GeiserX/CashPilot-Desktop/internal/enginesession"

// sessionOpeners are the functions that may open an engine session: each
// passes the gate's g.check as the request hook, and binds the gate to the
// session's client.
var sessionOpeners = map[string]bool{
	"internal/runtime/session.go:openSession": true,
	"internal/runtime/session.go:openPinned":  true,
}

// Every Docker client in the code comes from dockerClient, on every branch
// with the gate bound to it, or from an engine session that runtime's
// openSession or openPinned opens with the gate as its hook. A source scan
// of every non-test file fails on any other constructor, on a constructor in
// dockerClient that is not wrapped in g.bind, and on a session opened
// anywhere else or with another hook. Test files build their own clients
// and are skipped.
func TestOneDockerConstructor(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	var inDockerClient, bound, opened int
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "frontend", ".git", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		files++
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		aliases := map[string]bool{}
		sessions := map[string]bool{}
		for _, imp := range file.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if p == enginesessionPackage {
				name := "enginesession"
				if imp.Name != nil {
					name = imp.Name.Name
				}
				sessions[name] = true
				continue
			}
			if !dockerClientPackages[p] {
				continue
			}
			name := "client"
			if imp.Name != nil {
				name = imp.Name.Name
			}
			if name == "." {
				t.Errorf("%s dot-imports %s, so its constructors cannot be found", rel, p)
			}
			aliases[name] = true
		}
		if len(sessions) > 0 {
			opened += checkSessionOpens(t, fset, rel, file, sessions)
		}
		if len(aliases) == 0 {
			return nil
		}
		for _, decl := range file.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			owner := ""
			if fn != nil {
				owner = rel + ":" + fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				x, ok := sel.X.(*ast.Ident)
				if !ok || !aliases[x.Name] || !dockerConstructors[sel.Sel.Name] {
					return true
				}
				if !allowedConstructors[owner] {
					t.Errorf("%s: %s.%s outside dockerClient builds a Docker client without the Secure VM gate", fset.Position(sel.Pos()), x.Name, sel.Sel.Name)
				}
				if owner == "internal/runtime/runtime.go:dockerClient" {
					inDockerClient++
				}
				return true
			})
			if owner == "internal/runtime/runtime.go:dockerClient" {
				bound += boundConstructors(fn, aliases)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 100 {
		t.Fatalf("scanned only %d files; the walk is wrong", files)
	}
	if inDockerClient != 3 || bound != 3 {
		t.Fatalf("dockerClient has %d constructor calls, %d of them inside g.bind; want 3 and 3", inDockerClient, bound)
	}
	if opened != 2 {
		t.Fatalf("%d sessions opened in openSession and openPinned, want 2", opened)
	}
}

// checkSessionOpens fails on a call of enginesession.Open or OpenPinned in
// file outside sessionOpeners, and on one there whose hook is not g.check
// or whose function does not bind the gate to the session's client
// (g.cli = s.Client()). It returns the calls it found in sessionOpeners.
func checkSessionOpens(t *testing.T, fset *token.FileSet, rel string, file *ast.File, sessions map[string]bool) int {
	t.Helper()
	opened := 0
	for _, decl := range file.Decls {
		fn, _ := decl.(*ast.FuncDecl)
		owner := ""
		if fn != nil {
			owner = rel + ":" + fn.Name.Name
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			x, ok := sel.X.(*ast.Ident)
			if !ok || !sessions[x.Name] {
				return true
			}
			hook := map[string]int{"Open": 2, "OpenPinned": 3}
			at, ok := hook[sel.Sel.Name]
			if !ok {
				return true
			}
			pos := fset.Position(call.Pos())
			if !sessionOpeners[owner] {
				t.Errorf("%s: %s.%s outside openSession and openPinned opens a session without the Secure VM gate", pos, x.Name, sel.Sel.Name)
				return true
			}
			if len(call.Args) <= at || !isSelector(call.Args[at], "g", "check") {
				t.Errorf("%s: %s.%s with a hook other than g.check", pos, x.Name, sel.Sel.Name)
			}
			if !bindsGate(fn) {
				t.Errorf("%s: %s never sets g.cli to the session's client", pos, owner)
			}
			opened++
			return true
		})
	}
	return opened
}

// isSelector reports e as x.sel.
func isSelector(e ast.Expr, x, sel string) bool {
	s, ok := e.(*ast.SelectorExpr)
	if !ok || s.Sel.Name != sel {
		return false
	}
	id, ok := s.X.(*ast.Ident)
	return ok && id.Name == x
}

// bindsGate reports an assignment g.cli = s.Client() in fn.
func bindsGate(fn *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fn, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 || !isSelector(as.Lhs[0], "g", "cli") {
			return true
		}
		if call, ok := as.Rhs[0].(*ast.CallExpr); ok && isSelector(call.Fun, "s", "Client") {
			found = true
		}
		return true
	})
	return found
}

// boundRoots are the bound view's methods (bound.go): the removal steps
// that must ride the client they are given.
var boundRoots = []string{"Bound.Remove", "Bound.Copies", "Bound.RemoveCopy", "Bound.CopyIDs", "Bound.RemoveCopyByID", "Bound.RemoveAllProxied"}

// clientBuilders are the functions that build a client of their own.
var clientBuilders = map[string]bool{"dockerClient": true, "NewDockerClient": true, "withTunnelDocker": true, "openSession": true, "openPinned": true, "OpenEngine": true}

// The bound view never builds a client of its own: nothing its methods
// reach calls dockerClient, NewDockerClient, withTunnelDocker or a session
// opener. The scan follows every call by name in the runtime package's own
// files: a plain function, and a method called on p, b.p, b or d (the
// provider, the bound view and the tunnel Docker), by its name on any type,
// which can only find more than the real calls.
func TestBoundNeverBuildsAClient(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi fs.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string]*ast.FuncDecl{}
	methods := map[string][]string{}
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				key := fn.Name.Name
				if fn.Recv != nil && len(fn.Recv.List) == 1 {
					typ := fn.Recv.List[0].Type
					if star, ok := typ.(*ast.StarExpr); ok {
						typ = star.X
					}
					if id, ok := typ.(*ast.Ident); ok {
						key = id.Name + "." + fn.Name.Name
						methods[fn.Name.Name] = append(methods[fn.Name.Name], key)
					}
				}
				funcs[key] = fn
			}
		}
	}
	receivers := map[string]bool{"p": true, "b": true, "d": true, "b.p": true}
	seen := map[string]bool{}
	var walk func(key string, path []string)
	walk = func(key string, path []string) {
		if seen[key] {
			return
		}
		seen[key] = true
		fn := funcs[key]
		if fn == nil {
			t.Fatalf("the scan found no %s", key)
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var next []string
			switch f := call.Fun.(type) {
			case *ast.Ident:
				next = []string{f.Name}
			case *ast.IndexExpr:
				if id, ok := f.X.(*ast.Ident); ok {
					next = []string{id.Name}
				}
			case *ast.SelectorExpr:
				if receivers[recvText(f.X)] {
					next = methods[f.Sel.Name]
				}
			}
			for _, k := range next {
				name := k[strings.LastIndex(k, ".")+1:]
				if clientBuilders[name] && !strings.Contains(k, ".") {
					t.Errorf("%s reaches %s, which builds a client of its own: %s", path[0], k, strings.Join(append(path, k), " -> "))
					continue
				}
				if _, ok := funcs[k]; ok {
					walk(k, append(path, k))
				}
			}
			return true
		})
	}
	for _, root := range boundRoots {
		walk(root, []string{root})
	}
	for _, want := range []string{"DockerProvider.removeWith", "copiesWith", "DockerProvider.removeCopyWith", "copyIDsWith", "DockerProvider.removeCopyByIDWith", "removeAllProxied", "dropGate", "liveTunnelDocker.remove"} {
		if !seen[want] {
			t.Errorf("the scan never reached %s; it is not following the bound view's calls", want)
		}
	}
}

// recvText is the receiver expression e as text, such as "p" or "b.p".
func recvText(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok {
			return id.Name + "." + x.Sel.Name
		}
	}
	return ""
}

// boundConstructors counts the calls g.bind(<constructor>(...)) in fn.
func boundConstructors(fn *ast.FuncDecl, aliases map[string]bool) int {
	n := 0
	ast.Inspect(fn, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "bind" {
			return true
		}
		if recv, ok := sel.X.(*ast.Ident); !ok || recv.Name != "g" {
			return true
		}
		inner, ok := call.Args[0].(*ast.CallExpr)
		if !ok {
			return true
		}
		if isel, ok := inner.Fun.(*ast.SelectorExpr); ok {
			if x, ok := isel.X.(*ast.Ident); ok && aliases[x.Name] && dockerConstructors[isel.Sel.Name] {
				n++
			}
		}
		return true
	})
	return n
}
