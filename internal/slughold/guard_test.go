package slughold

import (
	"encoding/json"
	"errors"
	"go/ast"
	"go/importer"
	"go/parser"
	gotoken "go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The compiler is the first guard: every change of a service in the runtime
// and the proxied copies' store writers take a HeldSlug, so a change with no
// token does not build. This file proves that guard, and adds the two things
// the compiler cannot see: a function that takes a token and never checks it
// or passes it on, and a token made out of nothing (the zero HeldSlug).

const modRoot = "../.."

// goTool is the go command of this toolchain.
func goTool(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("the go command is needed to build the failing examples: %v", err)
	}
	return path
}

// TestAChangeWithoutATokenDoesNotBuild builds testdata/notoken, whose every
// change of a service has no token, and wants each one refused by name.
func TestAChangeWithoutATokenDoesNotBuild(t *testing.T) {
	cmd := exec.Command(goTool(t), "build", "-gcflags=-e", "-o", os.DevNull, "./internal/slughold/testdata/notoken")
	cmd.Dir = modRoot
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("testdata/notoken built: a change of a service compiles without its token")
	}
	for _, call := range []string{"p.Stop", "stop", "prov.Remove", "s.SetProxiedCopyTripped"} {
		if !strings.Contains(string(out), "not enough arguments in call to "+call+"\n") {
			t.Errorf("the build did not refuse %s for its missing token:\n%s", call, out)
		}
	}
	if n := strings.Count(string(out), "not enough arguments"); n != 4 {
		t.Errorf("the build refused %d calls, want the 4 of testdata/notoken:\n%s", n, out)
	}
}

// TestMintForTestPanicsOutsideATest runs testdata/mint, a program that is no
// test binary, and wants MintForTest to stop it.
func TestMintForTestPanicsOutsideATest(t *testing.T) {
	cmd := exec.Command(goTool(t), "run", "./internal/slughold/testdata/mint")
	cmd.Dir = modRoot
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("MintForTest made a token outside a test:\n%s", out)
	}
	if !strings.Contains(string(out), "panic: slughold.MintForTest is for tests only") {
		t.Fatalf("testdata/mint failed, but not on MintForTest's refusal:\n%s", out)
	}
}

// TestEveryTokenIsCheckedOrPassedOn type-checks every package of the app,
// tests left out, and wants each function that takes a HeldSlug to pass it to
// a call whose parameter is a HeldSlug (Check, Verify, held, or a change that
// takes it), and no code but this package's to make a zero HeldSlug. A token
// passed only to a parameter of another type, such as an any, does not count.
//
// It checks the code of the host and of linux and windows, so a function in
// a _windows.go or _linux.go file is checked too (a _darwin.go one on a Mac).
func TestEveryTokenIsCheckedOrPassedOn(t *testing.T) {
	var findings []string
	seen := map[string]bool{}
	checked := 0
	for _, goos := range []string{"", "linux", "windows"} {
		found, n := scanApp(t, goos)
		for _, f := range found {
			if !seen[f] {
				seen[f] = true
				findings = append(findings, f)
			}
		}
		checked = max(checked, n)
	}
	for _, f := range findings {
		t.Error(f)
	}
	t.Logf("%d functions take a HeldSlug", checked)
	// A scan that finds no token to check proves nothing.
	if checked < 40 {
		t.Fatalf("only %d functions take a HeldSlug; the scan missed the app's code", checked)
	}
}

// scanApp scans the app's packages as they build for goos: its misuses of
// the token, and how many functions take one.
func scanApp(t *testing.T, goos string) ([]string, int) {
	t.Helper()
	sc := newScanner(t, goos)
	var findings []string
	checked := 0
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
		found, n := sc.scan(t, pkg.ImportPath, files, len(pkg.CgoFiles) > 0)
		findings = append(findings, found...)
		checked += n
	}
	return findings, checked
}

// TestTheTokenScanFindsEachMisuse runs the scan on planted code: each misuse
// must be found, and the right uses must pass.
func TestTheTokenScanFindsEachMisuse(t *testing.T) {
	const src = `package planted

import (
	"fmt"

	"github.com/GeiserX/CashPilot-Desktop/internal/slughold"
)

type HeldSlug = slughold.HeldSlug

var l = slughold.New("")

func unused(h HeldSlug, slug string) error { return nil }

func blank(_ slughold.HeldSlug, slug string) {}

func unnamed(slughold.HeldSlug, string) {}

func onlyRead(h HeldSlug, slug string) bool { return h.Slug() == slug }

func toAny(h HeldSlug, slug string) { fmt.Println(h, slug) }

func zero(slug string) { _ = change(HeldSlug{}, slug) }

func zeroVar(slug string) {
	var h slughold.HeldSlug
	_ = change(h, slug)
}

func inClosure(slug string) func(HeldSlug) {
	return func(h HeldSlug) {}
}

func change(h HeldSlug, slug string) error { return l.Check(h, slug) }

func passedOn(h HeldSlug, slug string) { _ = change(h, slug) }

func verified(h HeldSlug, slug string) error { return slughold.Verify(h, slug) }

var fileZero slughold.HeldSlug

var fileLit = HeldSlug{}

func namedResult() (h HeldSlug, release func()) { return }
`
	sc := newScanner(t, "")
	f, err := parser.ParseFile(sc.fset, "planted.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	found, n := sc.scan(t, "example.com/planted", []*ast.File{f}, false)
	if n != 9 {
		t.Errorf("the scan counted %d functions that take a token, want 9", n)
	}
	want := []string{
		"unused takes a HeldSlug and never checks it or passes it on",
		"blank takes a HeldSlug and never checks it or passes it on",
		"unnamed takes a HeldSlug and never checks it or passes it on",
		"onlyRead takes a HeldSlug and never checks it or passes it on",
		"toAny takes a HeldSlug and never checks it or passes it on",
		"zero makes a zero HeldSlug",
		"zeroVar makes a zero HeldSlug",
		"a func literal in inClosure takes a HeldSlug and never checks it or passes it on",
		"the file scope makes a zero HeldSlug",
		"the file scope makes a zero HeldSlug",
		"namedResult names a HeldSlug result",
	}
	for _, w := range want {
		if !slices.ContainsFunc(found, func(f string) bool { return strings.Contains(f, w) }) {
			t.Errorf("the scan missed %q; it found:\n%s", w, strings.Join(found, "\n"))
		}
	}
	if len(found) != len(want) {
		t.Errorf("the scan found %d misuses, want %d:\n%s", len(found), len(want), strings.Join(found, "\n"))
	}
}

// TestTheTokenScanFindsAMisuseThroughAnotherPackage plants a token alias in
// one package and its misuse in a second package that never imports
// slughold: the scan must still find each misuse.
func TestTheTokenScanFindsAMisuseThroughAnotherPackage(t *testing.T) {
	const lib = `package plantedlib

import "github.com/GeiserX/CashPilot-Desktop/internal/slughold"

type Token = slughold.HeldSlug

func Change(h Token, slug string) error { return slughold.Verify(h, slug) }
`
	const src = `package plantedcross

import "example.com/plantedlib"

func unused(h plantedlib.Token, slug string) {}

func zero(slug string) { _ = plantedlib.Change(plantedlib.Token{}, slug) }

func passedOn(h plantedlib.Token, slug string) error { return plantedlib.Change(h, slug) }
`
	sc := newScanner(t, "").planted(t, "example.com/plantedlib", lib)
	f, err := parser.ParseFile(sc.fset, "plantedcross.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	found, n := sc.scan(t, "example.com/plantedcross", []*ast.File{f}, false)
	if n != 2 {
		t.Errorf("the scan counted %d functions that take a token, want 2", n)
	}
	want := []string{
		"unused takes a HeldSlug and never checks it or passes it on",
		"zero makes a zero HeldSlug",
	}
	for _, w := range want {
		if !slices.ContainsFunc(found, func(f string) bool { return strings.Contains(f, w) }) {
			t.Errorf("the scan missed %q; it found:\n%s", w, strings.Join(found, "\n"))
		}
	}
	if len(found) != len(want) {
		t.Errorf("the scan found %d misuses, want %d:\n%s", len(found), len(want), strings.Join(found, "\n"))
	}
}

const (
	modPath = "github.com/GeiserX/CashPilot-Desktop"
	thisPkg = modPath + "/internal/slughold"
)

// listedPkg is what go list says of one package.
type listedPkg struct {
	ImportPath string
	Dir        string
	Export     string
	GoFiles    []string
	CgoFiles   []string
}

// scanner type-checks the app's packages from source against the export
// data of their imports, which go list builds.
type scanner struct {
	fset    *gotoken.FileSet
	pkgs    []listedPkg
	imports types.Importer
	// longHeldSeen collects each longHeldLock field the scan meets.
	longHeldSeen map[string]bool
}

// newScanner lists the app's packages for goos, the host's when "".
func newScanner(t *testing.T, goos string) *scanner {
	t.Helper()
	cmd := exec.Command(goTool(t), "list", "-export", "-deps", "-json", "./...")
	cmd.Dir = modRoot
	if goos != "" {
		cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
	}
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	sc := &scanner{fset: gotoken.NewFileSet(), longHeldSeen: map[string]bool{}}
	export := map[string]string{}
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for {
		var p listedPkg
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		export[p.ImportPath] = p.Export
		sc.pkgs = append(sc.pkgs, p)
	}
	sc.imports = importer.ForCompiler(sc.fset, "gc", func(path string) (io.ReadCloser, error) {
		file, ok := export[path]
		if !ok || file == "" {
			return nil, errors.New("no export data for " + path)
		}
		return os.Open(file)
	})
	return sc
}

// scan type-checks one package and returns its misuses of the token, and
// how many functions in it take one. A package with cgo files is checked
// with a fake "C", so type errors there are left to the compiler.
func (sc *scanner) scan(t *testing.T, path string, files []*ast.File, cgo bool) ([]string, int) {
	t.Helper()
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Defs:  map[*ast.Ident]types.Object{},
		Uses:  map[*ast.Ident]types.Object{},
	}
	var typeErrs []error
	conf := types.Config{Importer: sc.imports, FakeImportC: cgo, Error: func(err error) { typeErrs = append(typeErrs, err) }}
	_, _ = conf.Check(path, sc.fset, files, info)
	if len(typeErrs) > 0 && !cgo {
		t.Fatalf("%s does not type-check: %v", path, typeErrs[0])
	}
	isHeld := isHeldSlug

	var found []string
	takers := 0
	at := func(n ast.Node) string { return sc.fset.Position(n.Pos()).String() }
	check := func(what string, typ *ast.FuncType, body *ast.BlockStmt) {
		for _, field := range typ.Params.List {
			if !isHeld(info.TypeOf(field.Type)) {
				continue
			}
			takers++
			if len(field.Names) == 0 {
				found = append(found, at(field)+": "+what+" takes a HeldSlug and never checks it or passes it on")
				continue
			}
			for _, id := range field.Names {
				obj := info.Defs[id]
				if id.Name == "_" || obj == nil || !passedAsToken(info, body, obj, isHeld) {
					found = append(found, at(id)+": "+what+" takes a HeldSlug and never checks it or passes it on")
				}
			}
		}
	}
	// zeros finds a zero token in n, made in where: a composite literal, a
	// var with no value, or a named result, which a bare return gives back
	// as it is.
	zeros := func(where string, n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CompositeLit:
				if isHeld(info.TypeOf(x)) {
					found = append(found, at(x)+": "+where+" makes a zero HeldSlug; only a Locker makes a token")
				}
			case *ast.ValueSpec:
				if x.Type != nil && isHeld(info.TypeOf(x.Type)) && len(x.Values) == 0 {
					found = append(found, at(x)+": "+where+" makes a zero HeldSlug; only a Locker makes a token")
				}
			case *ast.FuncType:
				if x.Results == nil {
					return true
				}
				for _, field := range x.Results.List {
					if len(field.Names) > 0 && isHeld(info.TypeOf(field.Type)) {
						found = append(found, at(field)+": "+where+" names a HeldSlug result, a zero token until it is set")
					}
				}
			}
			return true
		})
	}
	for _, f := range files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				zeros("the file scope", decl)
				continue
			}
			zeros(fn.Name.Name, fn.Type)
			if fn.Body == nil {
				continue
			}
			check(fn.Name.Name, fn.Type, fn.Body)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if x, ok := n.(*ast.FuncLit); ok {
					check("a func literal in "+fn.Name.Name, x.Type, x.Body)
				}
				return true
			})
			zeros(fn.Name.Name, fn.Body)
		}
	}
	return found, takers
}

// isHeldSlug is whether t is slughold.HeldSlug, by the type's identity and
// not by the package's imports: a package can reach the token through another
// package's interface or alias and never import slughold itself.
func isHeldSlug(t types.Type) bool {
	if t == nil {
		return false
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj.Pkg() != nil && obj.Pkg().Path() == thisPkg && obj.Name() == "HeldSlug"
}

// planted is sc with one more package, path built from src, which the code
// checked after it can import: a fixture for a token that crosses packages.
func (sc *scanner) planted(t *testing.T, path, src string) *scanner {
	t.Helper()
	f, err := parser.ParseFile(sc.fset, path+".go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := (&types.Config{Importer: sc.imports}).Check(path, sc.fset, []*ast.File{f}, nil)
	if err != nil {
		t.Fatalf("%s does not type-check: %v", path, err)
	}
	next := *sc
	next.imports = importerFunc(func(p string) (*types.Package, error) {
		if p == path {
			return pkg, nil
		}
		return sc.imports.Import(p)
	})
	return &next
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

// passedAsToken is whether body passes the variable obj to a call, at a
// parameter whose type is the token.
func passedAsToken(info *types.Info, body *ast.BlockStmt, obj types.Object, isHeld func(types.Type) bool) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		fun := info.TypeOf(call.Fun)
		if fun == nil {
			return true // a call the checker could not type, such as one into cgo
		}
		sig, ok := types.Unalias(fun).Underlying().(*types.Signature)
		if !ok {
			return true // a conversion
		}
		params := sig.Params()
		for i, arg := range call.Args {
			id, ok := ast.Unparen(arg).(*ast.Ident)
			if !ok || info.Uses[id] != obj || params.Len() == 0 {
				continue
			}
			var pt types.Type
			switch {
			case sig.Variadic() && i >= params.Len()-1:
				pt = params.At(params.Len() - 1).Type().(*types.Slice).Elem()
			case i < params.Len():
				pt = params.At(i).Type()
			}
			if isHeld(pt) {
				found = true
			}
		}
		return !found
	})
	return found
}
