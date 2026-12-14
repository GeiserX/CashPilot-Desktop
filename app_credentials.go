package main

import (
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/collectors"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/services"
)

// CredentialView contains ordinary settings and the presence of saved secrets.
type CredentialView struct {
	Values       map[string]string `json:"values"`
	SavedSecrets map[string]bool   `json:"savedSecrets"`
}

func (a *App) GetCredentials(slug string) (CredentialView, error) {
	if err := a.ready(); err != nil {
		return CredentialView{}, err
	}
	stored, err := a.store.GetCredentials(slug)
	if err != nil {
		return CredentialView{}, err
	}
	view := CredentialView{Values: map[string]string{}, SavedSecrets: map[string]bool{}}
	for key, private := range a.credentialFields(slug) {
		value, ok := stored[key]
		if private {
			if strings.TrimSpace(value) != "" {
				view.SavedSecrets[key] = true
			}
		} else if ok {
			view.Values[key] = value
		}
	}
	return view, nil
}

// credentialFields lists the known fields and whether they are secret. A
// seed-file variable is handled by the wallet flow and excluded altogether.
func (a *App) credentialFields(slug string) map[string]bool {
	svc, ok := a.catalog.Get(slug)
	if !ok || catalog.IsCustomSlug(slug) {
		return nil
	}
	fields := map[string]bool{}
	for _, env := range [][]catalog.EnvVar{svc.Docker.Env, svc.Native.Env} {
		for _, field := range env {
			fields[field.Key] = fields[field.Key] || field.Secret
		}
	}
	for _, field := range collectors.Fields(slug) {
		fields[field.Key] = fields[field.Key] || field.Secret
	}
	if seed, ok := svc.SeedVar(); ok {
		delete(fields, seed.Key)
	}
	return fields
}

func (a *App) SaveCredentials(slug string, values map[string]string) error {
	if err := a.ready(); err != nil {
		return err
	}
	lock := a.deployCredentialsLock(slug)
	a.credentialsMu.Lock()
	defer a.credentialsMu.Unlock()
	if err := a.saveSubmittedCredentials(slug, values); err != nil {
		return err
	}
	lock.explicitSaves++
	// Saved from the form: the user added the service again (store.MarkRemoved).
	a.services.ClearRemovedMark(slug)
	return nil
}

// saveSubmittedCredentials merges a form submission under credentialsMu.
func (a *App) saveSubmittedCredentials(slug string, values map[string]string) error {
	creds, err := a.withSavedSecrets(slug, values, false)
	if err != nil {
		return err
	}
	return a.saveCredentials(slug, creds)
}

// withSavedSecrets keeps omitted or blank secrets and any stored keys the current
// forms don't list. Older collectors may still read those keys. An empty deploy
// request reuses every saved setting. Known public fields follow the form.
func (a *App) withSavedSecrets(slug string, values map[string]string, deploy bool) (map[string]string, error) {
	stored, err := a.store.GetCredentials(slug)
	if err != nil {
		return nil, err
	}
	if deploy && len(values) == 0 {
		return stored, nil
	}
	merged := make(map[string]string, len(values))
	maps.Copy(merged, values)
	fields := a.credentialFields(slug)
	for key, private := range fields {
		if private && strings.TrimSpace(merged[key]) == "" {
			delete(merged, key)
		}
	}
	for key, value := range stored {
		private, listed := fields[key]
		if (!listed || private) && strings.TrimSpace(merged[key]) == "" {
			merged[key] = value
		}
	}
	return merged, nil
}

// saveCredentials stores the prepared settings, keeping any legacy seed
// atomically inside the store's write transaction until its migration to the
// wallet file has finished.
func (a *App) saveCredentials(slug string, values map[string]string) error {
	toSave, keepKey := a.services.CredentialsToSave(slug, values)
	return a.store.SaveCredentialsKeeping(slug, toSave, keepKey)
}

func (a *App) prepareDeployCredentials(slug string, values map[string]string, image *string) (map[string]string, error) {
	if a.onDeployCredentialRead != nil {
		a.onDeployCredentialRead()
	}
	// Custom services deploy their saved definition without a credential form.
	var creds map[string]string
	if !catalog.IsCustomSlug(slug) {
		var err error
		creds, err = a.withSavedSecrets(slug, values, true)
		if err != nil {
			return nil, err
		}
	}
	// A rejected deploy must leave saved credentials as they were.
	if err := a.services.ValidateDeploy(slug, creds); err != nil {
		a.emitError("deploy", err)
		return nil, err
	}
	if image != nil {
		if err := services.ValidateImage(*image); err != nil {
			a.emitError("deploy", err)
			return nil, err
		}
	}
	return creds, nil
}

// Save only after a copy starts. A later explicit save takes precedence over
// the deploy's settings, including while the deploy waits in the queue.
func (a *App) saveLocalDeployCredentials(slug string, values map[string]string, lock *deployCredentialsLock, startSaves uint64) (bool, error) {
	if len(values) == 0 || catalog.IsCustomSlug(slug) {
		return false, nil
	}
	a.credentialsMu.Lock()
	defer a.credentialsMu.Unlock()
	if lock.explicitSaves != startSaves {
		return false, nil
	}
	if err := a.saveSubmittedCredentials(slug, values); err != nil {
		return false, fmt.Errorf("%s: %w", i18n.T("go.app.credentials.deployedNotSaved"), err)
	}
	return true, nil
}

type savedPartialDeployError struct{ cause error }

func (e savedPartialDeployError) Error() string {
	return i18n.T("go.app.credentials.savedForRetry", "error", e.cause.Error())
}

func (e savedPartialDeployError) Unwrap() error { return e.cause }

// Wails turns the error into a JavaScript Error. Prefix its message with a
// code so Setup can clear the draft when the new credentials were saved.
func formatBindingError(err error) any {
	var partial savedPartialDeployError
	if errors.As(err, &partial) {
		return "[deploy_credentials_saved] " + err.Error()
	}
	return err.Error()
}

// A worker deploy saves the nonblank fields supplied for the successful attempt.
// The current stored values fill the other fields, as they do for the worker spec.
// Like Save Credentials, it is a later save than a local deploy already running,
// so that deploy keeps it instead of saving its own form over it.
func (a *App) saveWorkerCredentials(slug string, values map[string]string) error {
	typed := map[string]string{}
	for key, value := range values {
		if strings.TrimSpace(value) != "" {
			typed[key] = value
		}
	}
	if len(typed) == 0 {
		// Deployed on a worker with saved credentials: added again (store.MarkRemoved).
		if a.services != nil {
			a.services.ClearRemovedMark(slug)
		}
		return nil
	}
	lock := a.deployCredentialsLock(slug)
	a.credentialsMu.Lock()
	defer a.credentialsMu.Unlock()
	stored, err := a.store.GetCredentials(slug)
	if err != nil {
		return err
	}
	merged := make(map[string]string, len(stored)+len(typed))
	maps.Copy(merged, stored)
	maps.Copy(merged, typed)
	if err := a.saveCredentials(slug, merged); err != nil {
		return err
	}
	lock.explicitSaves++
	// Deployed on a worker: added again (store.MarkRemoved).
	a.services.ClearRemovedMark(slug)
	return nil
}
