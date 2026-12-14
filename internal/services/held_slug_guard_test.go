package services

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// changesAService are the calls that change a service: its containers, its
// deployment row, its route, its proxied copies' records or a restore's hold.
// A call of one of them on the Manager itself (m.Stop) is a public entry
// point, which takes the lock; every other one goes to a runtime or the store.
var changesAService = []string{
	// runtime
	"Deploy", "Stop", "Start", "Restart", "Remove", "RemoveCopy", "StopCopy",
	"StartCopy", "RestartCopy", "DeployProxied", "StopProxied", "StartProxied",
	"RestartProxied", "RemoveProxied", "RemoveAllProxied", "RestoreState",
	"DiscardRestore",
	// store
	"UpsertDeployment", "RecordDeployment", "DeleteDeployment",
	"RemoveDeploymentGeneration", "SetInstances", "SetCustomImage", "SetRoute",
	"DeleteRoute", "AddProxiedCopy", "SaveProxiedCopy", "DeleteProxiedCopy",
	"DeleteProxiedCopiesOf", "SetProxiedCopyOwnerStopped",
	"SetProxiedCopyCapped", "SetProxiedCopyTripped", "ClearProxiedCopyStops", "HoldRestore",
	"ReleaseRestore", "DeleteCustomService",
}

// Every function of this package that changes a service takes the HeldSlug
// of that service: an unlocked change does not compile, and this test finds a
// new function that makes one without taking a token. A call inside a func
// literal counts for the function that holds the literal.
func TestEveryChangeOfAServiceTakesItsHeldSlug(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			recv := ""
			if fn.Recv != nil && len(fn.Recv.List) == 1 && len(fn.Recv.List[0].Names) == 1 {
				recv = fn.Recv.List[0].Names[0].Name
			}
			var changes []string
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !slices.Contains(changesAService, sel.Sel.Name) {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == recv {
					return true // the Manager's own entry point
				}
				changes = append(changes, fset.Position(call.Pos()).String()+" "+sel.Sel.Name)
				return true
			})
			if len(changes) == 0 {
				continue
			}
			checked++
			if !takesHeldSlug(fn) {
				t.Errorf("%s changes a service without its HeldSlug: %s", fn.Name.Name, strings.Join(changes, ", "))
			}
		}
	}
	// A check that finds nothing to check proves nothing.
	if checked < 10 {
		t.Fatalf("only %d functions change a service; the list of changes is stale", checked)
	}
}

func takesHeldSlug(fn *ast.FuncDecl) bool {
	for _, field := range fn.Type.Params.List {
		if id, ok := field.Type.(*ast.Ident); ok && id.Name == "HeldSlug" {
			return true
		}
	}
	return false
}
