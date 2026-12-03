package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/statebackup"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// Some services keep a node identity, a keystore or a wallet on this machine's disk
// and nowhere else. The removal guard already refuses to delete those volumes; these
// bindings tell the user to keep a copy, let them say they have one, and save an
// encrypted one. Desktop port of CashPilot's state backups (web PR #530).

// stateBackups is the card's rows: every deployed service whose catalog entry has
// critical volumes, with whether its backup is confirmed.
func (a *App) stateBackups(deployments []store.Deployment) []statebackup.Row {
	rows := []statebackup.Row{}
	base := a.ctx
	if base == nil {
		base = context.Background()
	}
	// Share one deadline across the card so a stalled daemon cannot add a
	// full inspection timeout for every deployed service.
	ctx, cancel := context.WithTimeout(base, driftTimeout)
	defer cancel()
	for _, dep := range deployments {
		volumes := a.services.CriticalVolumes(dep.Slug)
		if len(volumes) == 0 {
			continue
		}
		live, _ := a.services.StateFingerprint(ctx, dep.Slug)
		found, err := a.store.StateBackup(dep.Slug)
		if err != nil {
			// Unknown means "not confirmed", never "confirmed".
			found = nil
		}
		row := statebackup.Row{
			Slug:          dep.Slug,
			Name:          a.serviceName(dep.Slug),
			Volumes:       volumes,
			State:         statebackup.Judge(found, live, time.Now()),
			TracksChanges: live != "",
		}
		if found != nil {
			row.ConfirmedAt = found.ConfirmedAt.Format(time.RFC3339)
			row.Method = found.Method
		}
		rows = append(rows, row)
	}
	return rows
}

// backupTarget refuses a service that is not deployed here or keeps nothing
// irreplaceable: a confirmation of either would be a confirmation of nothing.
func (a *App) backupTarget(slug string) error {
	if len(a.services.CriticalVolumes(slug)) == 0 {
		return errors.New(i18n.T("go.app.backup.error.nothingToBackUp", "slug", slug))
	}
	if _, ok, err := a.store.GetDeployment(slug); err != nil || !ok {
		return errors.New(i18n.T("go.app.backup.error.notDeployed", "slug", slug))
	}
	return nil
}

// ConfirmStateBackup records the user's word that slug's state is backed up, with
// the fingerprint it has now, so a new volume later voids it.
func (a *App) ConfirmStateBackup(slug string) error {
	if err := a.ready(); err != nil {
		return err
	}
	if err := a.backupTarget(slug); err != nil {
		return err
	}
	live, _ := a.services.StateFingerprint(a.ctx, slug)
	return a.store.ConfirmStateBackup(slug, live, "manual", time.Now())
}

// UndoStateBackup takes a confirmation back.
func (a *App) UndoStateBackup(slug string) error {
	if err := a.ready(); err != nil {
		return err
	}
	return a.store.ClearStateBackup(slug)
}

// syncBackupDir is syncDir, replaced in tests.
var syncBackupDir = syncDir

// Write beside the chosen file so a failed write leaves an earlier backup intact.
// The file and then its directory entry are synced before this returns: the
// export is recorded and confirmed only once the file is on disk under its name.
func writeStateBackupFile(path string, bundle []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".cashpilot-backup-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(bundle); err != nil {
		_ = f.Close()
		return err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if err := errors.Join(syncErr, closeErr); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncBackupDir(filepath.Dir(path))
}

var unsafeFileChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// ExportStateBackup saves an encrypted backup of slug's critical volumes where the
// user chooses, and counts as a confirmation. Exactly one of passphrase (12+
// characters, typed twice) or recipientPublicKey (X25519, hex) is given. Neither is
// kept or logged. Returns the path written, or "" when the dialog was dismissed.
func (a *App) ExportStateBackup(slug, passphrase, passphraseRepeat, recipientPublicKey string) (string, error) {
	if err := a.ready(); err != nil {
		return "", err
	}
	recipientPublicKey = strings.TrimSpace(recipientPublicKey)
	if (passphrase == "") == (recipientPublicKey == "") {
		return "", errors.New(i18n.T("go.app.backup.error.oneSecret"))
	}
	if passphrase != "" {
		// A typo gives a file nobody can open, and the export marks the service
		// as backed up. Compared, never echoed.
		if subtle.ConstantTimeCompare([]byte(passphrase), []byte(passphraseRepeat)) != 1 {
			return "", errors.New(i18n.T("go.app.backup.error.passphrasesDiffer"))
		}
		if len([]rune(passphrase)) < statebackup.MinPassphraseLength {
			return "", errors.New(i18n.T("go.app.backup.error.passphraseShort", "n", statebackup.MinPassphraseLength))
		}
	}
	if err := a.backupTarget(slug); err != nil {
		return "", err
	}

	host := strings.Trim(unsafeFileChars.ReplaceAllString(runtime.DeviceHostname(), "-"), "-")
	if host == "" {
		host = "desktop"
	}
	path, err := a.askWhereToSave(wailsruntime.SaveDialogOptions{
		Title:                i18n.T("go.app.backup.saveTitle"),
		DefaultFilename:      fmt.Sprintf("cashpilot-%s-%s-%s.cpbackup", slug, host, time.Now().UTC().Format("20060102")),
		CanCreateDirectories: true,
		Filters: []wailsruntime.FileFilter{
			{DisplayName: i18n.T("go.app.backup.filter", "pattern", "*.cpbackup"), Pattern: "*.cpbackup"},
		},
	})
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(path) == "" {
		return "", nil
	}

	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// read is the fingerprint of the container the archive was copied from. A
	// lookup by name before or after the read can see another container: one
	// replaced and put back around the read looks unchanged to both.
	payload, targets, read, err := a.services.ReadState(ctx, slug)
	if err != nil {
		return "", err
	}
	// Run the restore's own checks now, while the user can still act: a backup
	// that cpbackup would refuse must not be saved and counted as one.
	if _, err := statebackup.SplitArchives(payload); err != nil {
		return "", fmt.Errorf("%s: %w", i18n.T("go.app.backup.error.wouldRefuse"), err)
	}
	bundle, err := statebackup.Seal(payload, passphrase, recipientPublicKey, map[string]any{
		"slug":    slug,
		"worker":  runtime.DeviceHostname(),
		"targets": targets,
	})
	if err != nil {
		return "", err
	}
	if err := writeStateBackupFile(path, bundle); err != nil {
		return "", fmt.Errorf("%s: %w", i18n.T("go.app.backup.error.saveFailed"), err)
	}
	// A restore of this exact file needs no typed service name: this app made it,
	// so it knows whose identity is inside (restore_binding.go).
	sum := sha256.Sum256(bundle)
	if err := a.store.RecordExportedBackup(hex.EncodeToString(sum[:]), slug, time.Now()); err != nil {
		return path, fmt.Errorf("%s: %w", i18n.T("go.app.backup.error.recordFailed", "path", path), err)
	}
	probe, cancel := context.WithTimeout(ctx, driftTimeout)
	now, nowErr := a.services.StateFingerprint(probe, slug)
	cancel()
	stateID, confirmable := exportedStateID(read, now, nowErr)
	if !confirmable {
		// The file is good and stays: it holds the state that was read. But the
		// service now runs on other state, so confirming would vouch for state
		// nobody has a copy of. The card keeps asking for a backup.
		return path, errors.New(i18n.T("go.app.backup.error.confirmFailed", "path", path))
	}
	if err := a.store.ConfirmStateBackup(slug, stateID, "export", time.Now()); err != nil {
		return path, fmt.Errorf("%s: %w", i18n.T("go.app.backup.error.confirmFailed", "path", path), err)
	}
	return path, nil
}

// exportedStateID decides what an export may confirm, from the fingerprint of the
// container the archive came from ("" when unknown) and the one the service has
// once the file was saved. Known and equal:
// that fingerprint. Neither known: "" (unknown), which Judge asks about again as
// soon as the state can be fingerprinted, so it never vouches for a specific
// state. Different, or known only once: the read cannot be tied to what runs now,
// so nothing is confirmed.
func exportedStateID(read string, now string, nowErr error) (string, bool) {
	readKnown := read != ""
	nowKnown := nowErr == nil && now != ""
	switch {
	case readKnown && nowKnown:
		return read, read == now
	case !readKnown && !nowKnown:
		return "", true
	default:
		return "", false
	}
}
