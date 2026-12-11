package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// oldName matches the product's old name: CashPilot not followed by Club.
var oldName = regexp.MustCompile(`CashPilot($|[^C])`)

// keptOldName lists, per file, the text that keeps the old name on purpose.
// Each is an identifier that installs, servers or scripts already depend on,
// or a line only a developer reads. Every other string says CashPilotClub.
var keptOldName = map[string][]string{
	// The fleet marker that Desktops released before the rename look for.
	"fleet_server.go": {`CashPilot Desktop`},
	// The keyring service and the data folder of every install.
	"internal/config/config.go": {`CashPilot Desktop`},
	// The User-Agent that providers' servers already see.
	"internal/collectors/collectors.go": {`CashPilot Desktop`},
	// The Linux binary's file name (wails.json outputfilename).
	"cmd/releasenotes/main.go": {`./"CashPilot Desktop"`},
	// Folder names: the CashPilot server's checkout, the tool cache.
	"internal/catalog/catalog.go": {`CashPilot`},
	"internal/macvm/engine.go":    {`CashPilot`},
	// Paths, names and markers of the Secure VM on existing installs.
	"internal/macvm/names.go":             {`/Library/Application Support/CashPilot/`, `CashPilot-VM`},
	"internal/winvm/names.go":             {`CashPilot-VM`, `\CashPilot\VMGuard`, `C:\ProgramData\CashPilot`, `CashPilotVM`},
	"internal/winvm/engine.go":            {`CashPilot-guard.exe`},
	"internal/winvm/bootstrap.go":         {`\CashPilot-guard.exe`},
	"internal/winvm/host_script_dir.go":   {`CashPilot-HostScripts`},
	"internal/winvm/mutation_windows.go":  {`Global\CashPilotVM-Mutation`},
	"internal/winvm/hyperv_build_ps.go":   {`CashPilot Secure VM`},
	"internal/winvm/prober_ps.go":         {`CashPilot Secure VM`},
	"e2e/harness/hvfake/hyperv.go":        {`CashPilot Secure VM`},
	"internal/winvm/setupsteps.go":        {`$CashPilotUserSid`},
	"internal/runtime/elevated.go":        {`CashPilotUserSid`},
	"internal/bgservice/agent_windows.go": {`CashPilot\Helper`},
	"internal/setupresume/resume.go":      {`!CashPilotResumeSetup`},
	// Firewall rule names that removal finds the rules by.
	"internal/runtime/firewall.go": {`CashPilot: block `},
	"worker_api_firewall.go":       {`CashPilot: server commands`, `CashPilot.Desktop.ServerCommands`},
	// An i18n key.
	"internal/upstream/join.go": {`notCashPilot`},
	// Log lines and developer tools.
	"docker_guide.go":         {`reopen CashPilot by itself`},
	"docker_setup.go":         {`reopen CashPilot by itself`},
	"heartbeat_traffic.go":    {`the other CashPilot process`},
	"upstream_client.go":      {`needs CashPilot v1.16.0`},
	"internal/winvm/build.go": {`a lab build of CashPilot`},
	"cmd/catalogsync/main.go": {`local CashPilot checkout`},
}

// oldNameStrings returns every Go string literal outside tests that still says
// the old name, after the kept text of its file is taken out.
func oldNameStrings(t *testing.T, root string, kept map[string][]string) []string {
	t.Helper()
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "frontend", "node_modules", "testdata", "build":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if _, ok := n.(*ast.ImportSpec); ok {
				return false
			}
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			// The repositories keep their names.
			s = strings.ReplaceAll(s, "GeiserX/CashPilot", "")
			for _, k := range kept[rel] {
				s = strings.ReplaceAll(s, k, "")
			}
			if oldName.MatchString(s) {
				bad = append(bad, fset.Position(lit.Pos()).String()+": "+lit.Value)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return bad
}

// The product is CashPilotClub. A new string that says CashPilot fails here:
// rename it, or add it to keptOldName with the reason it must stay.
func TestUserVisibleStringsSayCashPilotClub(t *testing.T) {
	for _, s := range oldNameStrings(t, ".", keptOldName) {
		t.Errorf("says the old name; write CashPilotClub, or keep it in keptOldName with a reason: %s", s)
	}
}

// The scan must see a planted string, or it proves nothing.
func TestTheOldNameScanFindsAPlantedString(t *testing.T) {
	dir := t.TempDir()
	src := "package x\n\nconst ok = \"CashPilotClub Desktop\"\nconst bad = \"Open CashPilot Desktop\"\n"
	if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := oldNameStrings(t, dir, nil)
	if len(bad) != 1 || !strings.Contains(bad[0], "Open CashPilot Desktop") {
		t.Fatalf("scan found %q, want only the planted string", bad)
	}
	if got := oldNameStrings(t, dir, map[string][]string{"x.go": {"Open CashPilot Desktop"}}); len(got) != 0 {
		t.Fatalf("scan found %q, though the string is kept", got)
	}
}
