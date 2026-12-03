package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/config"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
	"github.com/GeiserX/CashPilot-Desktop/internal/statebackup"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const keeperEntry = `name: Keeper
slug: keeper
category: depin
status: active
docker:
  image: keeper/node:1.0.0
  volumes:
    - "keeper-data:/var/lib/keeper"
  critical_volumes:
    - target: "/var/lib/keeper/"
      holds: "The node identity. Lose it and the held balance goes with it."
`

const plainEntry = `name: Plain
slug: plain
category: bandwidth
status: active
docker:
  image: plain/client:1.0.0
`

// backupApp is an App with the catalog above, both services recorded as deployed,
// and a save dialog that counts how often it was opened.
func backupApp(t *testing.T, dialogs *int) *App {
	t.Helper()
	t.Setenv("CASHPILOT_DESKTOP_DATA_DIR", t.TempDir())
	cfg, err := config.NewManager()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(cfg.DataDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cat, err := catalog.LoadEmbedded(fstest.MapFS{
		"services/depin/keeper.yml":    {Data: []byte(keeperEntry)},
		"services/bandwidth/plain.yml": {Data: []byte(plainEntry)},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"keeper", "plain"} {
		if err := st.UpsertDeployment(store.Deployment{Slug: slug, Name: "cashpilot-" + slug, Status: "running", Runtime: "existing-docker"}); err != nil {
			t.Fatal(err)
		}
	}
	provider := runtime.NewDockerProvider()
	return &App{
		cfg: cfg, store: st, catalog: cat, runtime: provider,
		services: services.NewManager(provider, cat, st),
		ctx:      context.Background(),
		saveDialog: func(wailsruntime.SaveDialogOptions) (string, error) {
			*dialogs++
			return "", nil
		},
	}
}

// Only the service with critical volumes gets a row, with the catalog's words, and
// it reads "none" until the user confirms, then "confirmed" until they undo it.
func TestStateBackupRowsFollowConfirmations(t *testing.T) {
	var dialogs int
	app := backupApp(t, &dialogs)
	rows := app.stateBackups(app.store.ListDeployments())
	if len(rows) != 1 || rows[0].Slug != "keeper" {
		t.Fatalf("rows = %+v, want keeper only", rows)
	}
	r := rows[0]
	if r.State != statebackup.StateNone || len(r.Volumes) != 1 || r.Volumes[0].Target != "/var/lib/keeper" || !strings.Contains(r.Volumes[0].Holds, "node identity") {
		t.Fatalf("row = %+v", r)
	}
	if err := app.ConfirmStateBackup("keeper"); err != nil {
		t.Fatal(err)
	}
	if got := app.stateBackups(app.store.ListDeployments())[0]; got.State != statebackup.StateConfirmed || got.Method != "manual" {
		t.Fatalf("after confirm = %+v", got)
	}
	if err := app.UndoStateBackup("keeper"); err != nil {
		t.Fatal(err)
	}
	if got := app.stateBackups(app.store.ListDeployments())[0]; got.State != statebackup.StateNone {
		t.Fatalf("after undo = %+v", got)
	}
}

type fingerprintProbe struct {
	*runtime.DockerProvider
	deadline time.Time
}

func (p *fingerprintProbe) StateFingerprint(ctx context.Context, _ string, _ []string) (string, error) {
	p.deadline, _ = ctx.Deadline()
	return "", context.DeadlineExceeded
}

func TestStateBackupRowsBoundFingerprintLookup(t *testing.T) {
	var dialogs int
	app := backupApp(t, &dialogs)
	probe := &fingerprintProbe{DockerProvider: runtime.NewDockerProvider()}
	app.services = services.NewManager(probe, app.catalog, app.store)
	start := time.Now()
	rows := app.stateBackups(app.store.ListDeployments())
	if probe.deadline.IsZero() || probe.deadline.Sub(start) > 6*time.Second {
		t.Fatalf("Docker fingerprint lookup has no short deadline: %v", probe.deadline)
	}
	if len(rows) != 1 || rows[0].TracksChanges {
		t.Fatalf("an unavailable fingerprint should give one row without change tracking: %+v", rows)
	}
}

func TestConfirmRefusesAServiceWithNothingToBackUp(t *testing.T) {
	var dialogs int
	app := backupApp(t, &dialogs)
	if err := app.ConfirmStateBackup("plain"); err == nil {
		t.Fatal("confirmed a backup of a service with no irreplaceable state")
	}
	if err := app.ConfirmStateBackup("absent"); err == nil {
		t.Fatal("confirmed a backup of a service that is not deployed")
	}
}

// A bad secret is refused before the save dialog opens or anything is read.
func TestExportRefusesBadSecretsBeforeAsking(t *testing.T) {
	var dialogs int
	app := backupApp(t, &dialogs)
	for name, args := range map[string][3]string{
		"passphrases differ": {"correct horse battery", "correct horse batterY", ""},
		"too short":          {"short", "short", ""},
		"both given":         {"correct horse battery", "correct horse battery", strings.Repeat("ab", 32)},
		"neither given":      {"", "", ""},
	} {
		if _, err := app.ExportStateBackup("keeper", args[0], args[1], args[2]); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := app.ExportStateBackup("plain", "correct horse battery", "correct horse battery", ""); err == nil {
		t.Error("exported a service with no irreplaceable state")
	}
	if dialogs != 0 {
		t.Errorf("the save dialog opened %d times for a refused export", dialogs)
	}
	// Control: good input reaches the dialog, and dismissing it is not an error.
	if path, err := app.ExportStateBackup("keeper", "correct horse battery", "correct horse battery", ""); err != nil || path != "" || dialogs != 1 {
		t.Fatalf("good input: path %q, err %v, dialogs %d", path, err, dialogs)
	}
	if c, _ := app.store.StateBackup("keeper"); c != nil {
		t.Errorf("a dismissed export was recorded as a backup: %+v", c)
	}
}

// stateStub is the Docker provider with a fixed state archive in place of the
// daemon's.
type stateStub struct {
	*runtime.DockerProvider
	payload []byte
}

func (s stateStub) StateFingerprint(context.Context, string, []string) (string, error) {
	return "fp", nil
}

func (s stateStub) ReadState(context.Context, string, []string, int64) ([]byte, []string, string, error) {
	return s.payload, []string{"/var/lib/keeper"}, "fp", nil
}

// A fake whose method does not match the interface would turn every export test
// into a "cannot export" one without a compile error.
var (
	_ runtime.StateProvider = stateStub{}
	_ runtime.StateProvider = (*movingState)(nil)
)

func dirsTar(t *testing.T, n int) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for i := 0; i < n; i++ {
		if err := w.WriteHeader(&tar.Header{Name: fmt.Sprintf("keeper/%d/", i), Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// An export that restore would refuse (here: past the entry cap) is not saved and
// not recorded as a backup; one that restore accepts is both.
func TestExportRefusesWhatRestoreRefuses(t *testing.T) {
	var dialogs int
	app := backupApp(t, &dialogs)
	dest := filepath.Join(t.TempDir(), "keeper.cpbackup")
	app.saveDialog = func(wailsruntime.SaveDialogOptions) (string, error) { return dest, nil }
	export := func(payload []byte) (string, error) {
		app.services = services.NewManager(stateStub{runtime.NewDockerProvider(), payload}, app.catalog, app.store)
		return app.ExportStateBackup("keeper", "correct horse battery", "correct horse battery", "")
	}

	if _, err := export(dirsTar(t, statebackup.MaxArchiveEntries+1)); err == nil || !strings.Contains(err.Error(), "entry cap") {
		t.Fatalf("exported a backup restore refuses: %v", err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("the refused backup was written: %v", err)
	}
	if c, _ := app.store.StateBackup("keeper"); c != nil {
		t.Fatalf("a refused export was recorded as a backup: %+v", c)
	}

	// Control: a restorable payload is saved and confirmed.
	if path, err := export(dirsTar(t, 3)); err != nil || path != dest {
		t.Fatalf("good payload: path %q, err %v", path, err)
	}
	if c, _ := app.store.StateBackup("keeper"); c == nil || c.Method != "export" {
		t.Fatalf("the export was not recorded: %+v", c)
	}
}

func TestExportReplacesAnExistingFileWithoutChangingItsOtherLink(t *testing.T) {
	var dialogs int
	app := backupApp(t, &dialogs)
	dir := t.TempDir()
	dest := filepath.Join(dir, "keeper.cpbackup")
	older := filepath.Join(dir, "older.cpbackup")
	const original = "previous backup"
	if err := os.WriteFile(older, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(older, dest); err != nil {
		t.Skipf("hard links unavailable on this test filesystem: %v", err)
	}
	app.saveDialog = func(wailsruntime.SaveDialogOptions) (string, error) { return dest, nil }
	app.services = services.NewManager(
		stateStub{runtime.NewDockerProvider(), dirsTar(t, 3)}, app.catalog, app.store,
	)

	if path, err := app.ExportStateBackup("keeper", "correct horse battery", "correct horse battery", ""); err != nil || path != dest {
		t.Fatalf("export returned %q, %v", path, err)
	}
	if got, err := os.ReadFile(older); err != nil || string(got) != original {
		t.Fatalf("the previous backup was modified through its other link: %v", err)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) == original {
		t.Fatalf("the selected file was not replaced: %v", err)
	}
}

// movingState is a fake Docker provider where the container the archive is read
// from and the one the service's name points at can differ, as when a redeploy
// recreates the volume or a container is replaced and put back around the read.
// Each fingerprint is "" when unknown (an error for the name lookup).
type movingState struct {
	*runtime.DockerProvider
	payload   []byte
	read      string // the fingerprint of the container the archive came from
	named     string // what every lookup by name answers
	deadlines []time.Time
}

func (s *movingState) StateFingerprint(ctx context.Context, _ string, _ []string) (string, error) {
	deadline, _ := ctx.Deadline()
	s.deadlines = append(s.deadlines, deadline)
	if s.named == "" {
		return "", errors.New("no such container")
	}
	return s.named, nil
}

func (s *movingState) ReadState(context.Context, string, []string, int64) ([]byte, []string, string, error) {
	return s.payload, []string{"/var/lib/keeper"}, s.read, nil
}

// An export confirms only the state it read. When the service moves to other state
// while the file is sealed and saved, or which state it is on can be told only
// once, the file stays (it holds what was read and restores) but the new state is
// not recorded as backed up, and an earlier confirmation is left as it was.
func TestExportConfirmsOnlyTheStateItRead(t *testing.T) {
	const passphrase = "correct horse battery"
	for _, tc := range []struct {
		name        string
		read, named string
		confirms    bool
		wantStateID string
	}{
		{name: "same state", read: "fp-A", named: "fp-A", confirms: true, wantStateID: "fp-A"},
		// A was replaced by B for the read and put back: every lookup by name
		// sees A, but the file holds B.
		{name: "read B while the name showed A", read: "fp-B", named: "fp-A"},
		{name: "redeployed onto a new volume", read: "fp-A", named: "fp-new"},
		{name: "container gone afterwards", read: "fp-A", named: ""},
		{name: "unknown at the read only", read: "", named: "fp-new"},
		// Nothing known either way: confirmed as unknown, never as a state, so
		// the card asks again as soon as the state can be fingerprinted.
		{name: "unknown throughout", read: "", named: "", confirms: true, wantStateID: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dialogs int
			app := backupApp(t, &dialogs)
			dest := filepath.Join(t.TempDir(), "keeper.cpbackup")
			app.saveDialog = func(wailsruntime.SaveDialogOptions) (string, error) { return dest, nil }
			payload := dirsTar(t, 3)
			fake := &movingState{DockerProvider: runtime.NewDockerProvider(), payload: payload, read: tc.read, named: tc.named}
			app.services = services.NewManager(fake, app.catalog, app.store)

			// An earlier confirmation of the state the name points at.
			earlier := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			if err := app.store.ConfirmStateBackup("keeper", "fp-A", "manual", earlier); err != nil {
				t.Fatal(err)
			}

			path, err := app.ExportStateBackup("keeper", passphrase, passphrase, "")
			if len(fake.deadlines) != 1 || fake.deadlines[0].IsZero() {
				t.Errorf("the export's fingerprint check must have a deadline, got %v", fake.deadlines)
			}
			if path != dest {
				t.Fatalf("path %q, want %q (err %v)", path, dest, err)
			}
			// The saved file is kept whatever happened, and restores what was read.
			bundle, rerr := os.ReadFile(dest)
			if rerr != nil {
				t.Fatalf("the saved backup is gone: %v", rerr)
			}
			if got, oerr := statebackup.Open(bundle, passphrase, ""); oerr != nil || !bytes.Equal(got, payload) {
				t.Fatalf("the saved backup does not open to what was read: %v", oerr)
			}

			c, lookupErr := app.store.StateBackup("keeper")
			if lookupErr != nil {
				t.Fatal(lookupErr)
			}
			if tc.confirms {
				if err != nil {
					t.Fatalf("export failed: %v", err)
				}
				if c == nil || c.Method != "export" || c.StateID != tc.wantStateID {
					t.Fatalf("confirmation = %+v, want export of %q", c, tc.wantStateID)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), dest) {
				t.Fatalf("err = %v, want one naming the saved file", err)
			}
			if c == nil || c.Method != "manual" || c.StateID != "fp-A" || !c.ConfirmedAt.Equal(earlier) {
				t.Fatalf("the export rewrote the confirmation: %+v", c)
			}
			if tc.named != "" && tc.named != "fp-A" {
				if st := statebackup.Judge(c, tc.named, earlier.Add(time.Hour)); st == statebackup.StateConfirmed {
					t.Fatalf("the new state reads as backed up (%s)", st)
				}
			}
		})
	}
}

// The export is recorded and confirmed only after the directory that names the
// new file is synced, and a failed sync leaves it unrecorded and unconfirmed.
func TestExportSyncsTheDirectoryBeforeConfirming(t *testing.T) {
	for _, tc := range []struct {
		name    string
		syncErr error
	}{
		{name: "synced"},
		{name: "sync fails", syncErr: errors.New("input/output error")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dialogs int
			app := backupApp(t, &dialogs)
			dir := t.TempDir()
			dest := filepath.Join(dir, "keeper.cpbackup")
			app.saveDialog = func(wailsruntime.SaveDialogOptions) (string, error) { return dest, nil }
			app.services = services.NewManager(stateStub{runtime.NewDockerProvider(), dirsTar(t, 3)}, app.catalog, app.store)
			var synced []string
			orig := syncBackupDir
			t.Cleanup(func() { syncBackupDir = orig })
			syncBackupDir = func(d string) error {
				synced = append(synced, d)
				// The rename is done; nothing is recorded or confirmed yet.
				if _, err := os.Stat(dest); err != nil {
					t.Errorf("the directory was synced before the file had its name: %v", err)
				}
				if c, _ := app.store.StateBackup("keeper"); c != nil {
					t.Errorf("confirmed before the directory was synced: %+v", c)
				}
				return tc.syncErr
			}

			path, err := app.ExportStateBackup("keeper", "correct horse battery", "correct horse battery", "")
			if len(synced) != 1 || synced[0] != dir {
				t.Fatalf("synced %v, want once %q", synced, dir)
			}
			c, lookupErr := app.store.StateBackup("keeper")
			if lookupErr != nil {
				t.Fatal(lookupErr)
			}
			if tc.syncErr == nil {
				if err != nil || path != dest || c == nil || c.Method != "export" {
					t.Fatalf("path %q, err %v, confirmation %+v", path, err, c)
				}
				return
			}
			if !errors.Is(err, tc.syncErr) || path != "" {
				t.Fatalf("path %q, err %v; want the sync failure", path, err)
			}
			if c != nil {
				t.Fatalf("an export whose directory was not synced was confirmed: %+v", c)
			}
			bundle, rerr := os.ReadFile(dest)
			if rerr != nil {
				t.Fatal(rerr)
			}
			sum := sha256.Sum256(bundle)
			if _, rec, _ := app.store.ExportedBackup(hex.EncodeToString(sum[:])); rec {
				t.Fatal("an export whose directory was not synced was recorded")
			}
		})
	}
}
