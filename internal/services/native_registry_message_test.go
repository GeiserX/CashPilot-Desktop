package services

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
)

// The native registry cannot be read. A Start the person asks for fails, and
// both what the window shows (the error) and the service's history (the
// start_error event) name the file and say what to do.
func TestAStartOnAnUnreadableNativeRegistrySaysWhichFileAndWhatToDo(t *testing.T) {
	dir, st := newTestStoreInDir(t)
	appDir := t.TempDir()
	m := NewManager(runtime.NewNativeProcessProvider(appDir), newTestCatalog(t), st)
	state := filepath.Join(appDir, "native", "state.json")
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := m.Start(context.Background(), "example")
	if err == nil {
		t.Fatal("Start succeeded on a registry that does not decode")
	}
	event, ok := eventDetail(t, dir, "example", "start_error")
	if !ok {
		t.Fatal("no start_error event")
	}
	for _, got := range []string{err.Error(), event} {
		for _, want := range []string{state, "move that file aside", "redeploy your programs"} {
			if !strings.Contains(got, want) {
				t.Fatalf("%q does not say %q", got, want)
			}
		}
	}
}
