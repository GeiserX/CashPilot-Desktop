package enginesession

import (
	"os/exec"
	"strings"
	"testing"
)

// #26. The session and the identity it names stand apart from what uses
// them: enginesession and engineid never import internal/runtime,
// internal/services or internal/store, and engineid imports only the
// standard library.
func TestPackageDeps(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command:", err)
	}
	const module = "github.com/GeiserX/CashPilot-Desktop/"
	deps := func(pkg string) map[string]bool {
		t.Helper()
		out, err := exec.Command(gobin, "list", "-deps", "-f", "{{.ImportPath}} {{.Standard}}", pkg).Output()
		if err != nil {
			t.Fatalf("go list %s: %v", pkg, err)
		}
		got := map[string]bool{}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			path, std, _ := strings.Cut(line, " ")
			got[path] = std == "true"
		}
		if _, ok := got[pkg]; !ok {
			t.Fatalf("go list -deps %s did not name the package itself: %s", pkg, out)
		}
		return got
	}
	for _, pkg := range []string{module + "internal/enginesession", module + "internal/engineid"} {
		for path := range deps(pkg) {
			for _, banned := range []string{"internal/runtime", "internal/services", "internal/store"} {
				if path == module+banned || strings.HasPrefix(path, module+banned+"/") {
					t.Errorf("%s imports %s", pkg, path)
				}
			}
		}
	}
	for path, std := range deps(module + "internal/engineid") {
		if !std && path != module+"internal/engineid" {
			t.Errorf("engineid imports %s, outside the standard library", path)
		}
	}
}
