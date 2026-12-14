package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// keptName lists, per file, the strings that keep the old name on purpose.
// Each is an identifier that installs, servers or scripts already depend on,
// or a line only a developer reads. exact holds whole literals: only a literal
// equal to one of them is exempt. within holds a specific fragment of a long
// script literal; the rest of that literal is still checked.
type keptName struct{ exact, within []string }

var keptOldName = map[string]keptName{
	// The fleet marker that Desktops released before the rename look for.
	"fleet_server.go": {exact: []string{`CashPilot Desktop`}},
	// The keyring service and the data folder of every install.
	"internal/config/config.go": {exact: []string{`CashPilot Desktop`}},
	// The User-Agent that providers' servers already see.
	"internal/collectors/collectors.go": {exact: []string{`CashPilot Desktop`}},
	// The release asset prefix on GeiserX/CashPilot releases that carry Desktop builds.
	"internal/releasecheck/releasecheck.go": {exact: []string{`CashPilot-Desktop-`}},
	// The Linux binary's file name (wails.json outputfilename).
	"cmd/releasenotes/main.go": {within: []string{`./"CashPilot Desktop"`}},
	// Folder names: the CashPilot server's checkout, the tool cache.
	"internal/catalog/catalog.go": {exact: []string{`CashPilot`}},
	"internal/macvm/engine.go":    {exact: []string{`CashPilot`}},
	// Paths, names and markers of the Secure VM on existing installs.
	"internal/macvm/names.go":            {exact: []string{`CashPilot-VM`, `/Library/Application Support/CashPilot/SecureVM`}},
	"internal/winvm/names.go":            {exact: []string{`CashPilot-VM`, `\CashPilot\VMGuard`, `C:\ProgramData\CashPilot`, `CashPilotVM`}},
	"internal/winvm/engine.go":           {exact: []string{`CashPilot-guard.exe`}},
	"internal/winvm/bootstrap.go":        {exact: []string{`\CashPilot-guard.exe`}},
	"internal/winvm/host_script_dir.go":  {exact: []string{`CashPilot-HostScripts`}},
	"internal/winvm/mutation_windows.go": {exact: []string{`Global\CashPilotVM-Mutation`}},
	"internal/winvm/hyperv_build_ps.go": {
		exact:  []string{`CashPilot Secure VM proof `},
		within: []string{`'CashPilot Secure VM. cashpilot-owner='`, `'CashPilot Secure VM guard. cashpilot-owner='`},
	},
	"internal/winvm/prober_ps.go": {
		exact:  []string{`CashPilot Secure VM proof canary. `, `CashPilot Secure VM proof `},
		within: []string{`'CashPilot Secure VM. cashpilot-owner='`},
	},
	"e2e/harness/hvfake/hyperv.go": {exact: []string{
		`CashPilot Secure VM proof canary. cashpilot-owner=`, `CashPilot Secure VM proof canary`, `CashPilot Secure VM proof `,
	}},
	"internal/winvm/setupsteps.go":        {within: []string{`$CashPilotUserSid`}},
	"internal/runtime/elevated.go":        {exact: []string{`CashPilotUserSid`}},
	"internal/bgservice/agent_windows.go": {exact: []string{`CashPilot\Helper`}},
	"internal/setupresume/resume.go":      {exact: []string{`!CashPilotResumeSetup`}},
	// Firewall rule names that removal finds the rules by.
	"internal/runtime/firewall.go": {exact: []string{`CashPilot: block `}},
	"worker_api_firewall.go":       {exact: []string{`CashPilot: server commands (TCP %d)`, `CashPilot.Desktop.ServerCommands`}},
	// An i18n key.
	"internal/upstream/join.go": {exact: []string{`go.upstream.fail.notCashPilot`}},
	// Log lines and developer tools.
	"docker_guide.go":         {exact: []string{`setup: Windows will not reopen CashPilot by itself: %v`}},
	"docker_setup.go":         {exact: []string{`setup: Windows will not reopen CashPilot by itself: %v`}},
	"heartbeat_traffic.go":    {exact: []string{`upstream: the other CashPilot process did not give up its turn to send; this heartbeat carries no traffic counters`}},
	"upstream_client.go":      {exact: []string{`upstream: %s is too old to accept this machine's earnings history (needs CashPilot v1.16.0 or newer); not retrying until restart`}},
	"internal/winvm/build.go": {exact: []string{`lab settings need a lab build of CashPilot (winvmlab); this build refuses them`}},
	"cmd/catalogsync/main.go": {exact: []string{`local CashPilot checkout to copy from; empty means fetch the tarball`}},
}

// saysOldName reports whether s names the product the old way once the new
// name, the repositories' names and the kept fragments are taken out.
func saysOldName(s string, kept keptName) bool {
	if slices.Contains(kept.exact, s) {
		return false
	}
	s = strings.ReplaceAll(s, "CashPilotClub", "")
	s = strings.ReplaceAll(s, "GeiserX/CashPilot", "")
	for _, k := range kept.within {
		s = strings.ReplaceAll(s, k, "")
	}
	return strings.Contains(s, "CashPilot")
}

// oldNameStrings returns every Go string literal outside tests that still says
// the old name, after the kept text of its file is taken out.
func oldNameStrings(t *testing.T, root string, kept map[string]keptName) []string {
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
			if saysOldName(s, kept[rel]) {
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

// The scan must see a planted string, or it proves nothing. A suffix that
// only starts like Club is still the old name, and an exempt whole literal
// does not exempt other literals that contain it.
func TestTheOldNameScanFindsAPlantedString(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		kept      keptName
		want      []string
	}{
		{"old name", `const a, b = "CashPilotClub Desktop", "Open CashPilot Desktop"`, keptName{}, []string{"Open CashPilot Desktop"}},
		{"suffix that is not Club", `const a = "Open CashPilotCLI"`, keptName{}, []string{"Open CashPilotCLI"}},
		{"exact literal kept", `const a = "Open CashPilot Desktop"`, keptName{exact: []string{"Open CashPilot Desktop"}}, nil},
		{"exact literal inside another", `const a, b = "CashPilot", "CashPilot could not find the catalog"`,
			keptName{exact: []string{"CashPilot"}}, []string{"CashPilot could not find the catalog"}},
		{"fragment kept, rest checked", `const a = "x 'CashPilot VM' and CashPilot"`,
			keptName{within: []string{"'CashPilot VM'"}}, []string{"x 'CashPilot VM' and CashPilot"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte("package x\n\n"+tc.src+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			bad := oldNameStrings(t, dir, map[string]keptName{"x.go": tc.kept})
			if len(bad) != len(tc.want) {
				t.Fatalf("scan found %q, want %q", bad, tc.want)
			}
			for i, w := range tc.want {
				if !strings.Contains(bad[i], w) {
					t.Fatalf("scan found %q, want %q", bad, tc.want)
				}
			}
		})
	}
}

// A within fragment that is the bare name would exempt every literal of its file.
func TestNoKeptFragmentIsTheBareName(t *testing.T) {
	for file, k := range keptOldName {
		for _, w := range k.within {
			if w == "CashPilot" || w == "CashPilot Desktop" {
				t.Errorf("%s keeps the fragment %q, which exempts every literal of the file; keep whole literals instead", file, w)
			}
		}
	}
}
