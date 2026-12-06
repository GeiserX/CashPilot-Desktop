package main

import (
	"crypto/rand"
	"encoding/hex"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
)

// repocketSpec is a server's deploy of repocket, with settings made at run
// time.
func repocketSpec(t *testing.T, app *appUnderTest) map[string]any {
	t.Helper()
	svc, ok := app.catalog.Get("repocket")
	if !ok {
		t.Fatal("repocket is not in the catalog")
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	key := hex.EncodeToString(b)
	return map[string]any{
		"image": imageRepository(svc.Docker.Image) + ":1.0.0",
		"env": map[string]string{
			"RP_EMAIL":   "someone@example.test",
			"RP_API_KEY": key[:8] + "-" + key[8:12] + "-4" + key[13:16] + "-8" + key[17:20] + "-" + key[20:32],
		},
		"ports": map[string]any{}, "volumes": map[string]any{}, "instance": 1,
	}
}

// A joined server's deploys, starts and restarts of repocket meet the Secure
// VM gate too: each answers 409 with the gate's own words, and nothing
// reaches Docker.
func TestGateRefusesEveryHostStartWorkerAPI(t *testing.T) {
	app := joinedApp(t)
	install := filepath.Join(t.TempDir(), "install.json")
	t.Cleanup(runtime.SetSecureVMGateForTest(install))
	spec := repocketSpec(t, app)
	if w := call(t, app, "POST", "/api/containers/repocket/deploy", testWorkerKey, spec); w.Code != http.StatusOK {
		t.Fatalf("deploy with the gate open: %d %s", w.Code, w.Body.String())
	}
	app.Docker.SetState("cashpilot-repocket", "exited")
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	doc := `{"schema":1,"install_id":"` + hex.EncodeToString(b) + `","owner_uid":` + strconv.Itoa(os.Getuid()) + `,"phase":"ready"}`
	if err := os.WriteFile(install, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	want := i18n.T("go.runtime.inSecureVM", "name", "cashpilot-repocket")
	for _, c := range []struct{ path string }{
		{"/api/containers/repocket/deploy"},
		{"/api/containers/repocket/deploy-checked"},
		{"/api/containers/repocket/start"},
		{"/api/containers/repocket/restart"},
	} {
		app.Docker.ResetCalls()
		var body any
		if strings.Contains(c.path, "deploy") {
			body = spec
		}
		if strings.HasSuffix(c.path, "deploy-checked") {
			// The checked deploy replaces only the container it names.
			live, _ := app.Docker.Container("cashpilot-repocket")
			checked := maps.Clone(spec)
			checked["expected_container"] = live.ID
			body = checked
		}
		w := call(t, app, "POST", c.path, testWorkerKey, body)
		if w.Code != http.StatusConflict || detailText(t, w) != want {
			t.Errorf("%s: %d %q, want 409 %q", c.path, w.Code, detailText(t, w), want)
		}
		for _, got := range app.Docker.CallsWithQuery() {
			if strings.HasPrefix(got, "POST /containers/create?name=cashpilot-repocket") ||
				(strings.HasPrefix(got, "POST /containers/") && (strings.HasSuffix(got, "/start") || strings.HasSuffix(got, "/restart")) && !strings.HasPrefix(got, "FENCE")) {
				t.Errorf("%s: %s reached Docker", c.path, got)
			}
		}
	}
}

// The window's own buttons show the gate's words too, without the Docker
// client's "error during connect".
func TestGateTextAtTheEdges(t *testing.T) {
	app := joinedApp(t)
	install := filepath.Join(t.TempDir(), "install.json")
	t.Cleanup(runtime.SetSecureVMGateForTest(install))
	spec := repocketSpec(t, app)
	if w := call(t, app, "POST", "/api/containers/repocket/deploy", testWorkerKey, spec); w.Code != http.StatusOK {
		t.Fatalf("deploy with the gate open: %d %s", w.Code, w.Body.String())
	}
	app.Docker.SetState("cashpilot-repocket", "exited")
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	doc := `{"schema":1,"install_id":"` + hex.EncodeToString(b) + `","owner_uid":` + strconv.Itoa(os.Getuid()) + `,"phase":"installing"}`
	if err := os.WriteFile(install, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	want := i18n.T("go.runtime.inSecureVM", "name", "cashpilot-repocket")
	if err := app.StartService("repocket"); err == nil || err.Error() != want {
		t.Errorf("StartService = %v, want %q", err, want)
	}
	if err := app.RestartService("repocket"); err == nil || err.Error() != want {
		t.Errorf("RestartService = %v, want %q", err, want)
	}
	env := spec["env"].(map[string]string)
	if _, err := app.DeployService("repocket", env, nil, nil); err == nil || err.Error() != want {
		t.Errorf("DeployService = %v, want %q", err, want)
	}
	two := 2
	if _, err := app.DeployService("repocket", env, nil, &two); err == nil || err.Error() != want {
		t.Errorf("DeployService with two copies = %v, want %q", err, want)
	}
	// Copy 2, made while the gate was open, refused by its own name.
	os.Remove(install)
	if _, err := app.DeployService("repocket", env, nil, &two); err != nil {
		t.Fatalf("deploy of two copies with the gate open: %v", err)
	}
	app.Docker.SetState("cashpilot-repocket-2", "exited")
	if err := os.WriteFile(install, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := app.StartServiceCopy("repocket", 2); err == nil || err.Error() != i18n.T("go.runtime.inSecureVM", "name", "cashpilot-repocket-2") {
		t.Errorf("StartServiceCopy = %v", err)
	}
}
