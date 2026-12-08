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

// Every Docker client in the code comes from dockerClient, on every branch
// with the gate bound to it. A source scan of every non-test file fails on
// any other constructor, and on a constructor in dockerClient that is not
// wrapped in g.bind. Test files build their own clients and are skipped.
func TestOneDockerConstructor(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	var inDockerClient, bound int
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
		for _, imp := range file.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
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
