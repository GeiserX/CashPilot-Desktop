package config

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/zalando/go-keyring"
)

// keyringUserSecureVM keeps the Windows Secure VM's two guest passwords. Setup
// sets them in the guest, and every Repair and proof signs in with them.
const keyringUserSecureVM = "securevm-guest-passwords"

// SecureVMPasswords keeps the Windows Secure VM's guest passwords in the OS
// keychain. It is internal/winvm's PasswordStore.
type SecureVMPasswords struct{}

type secureVMPasswords struct {
	Admin  string `json:"admin"`
	Earner string `json:"earner"`
}

// Get returns the kept passwords, or two empty strings when none are kept.
func (SecureVMPasswords) Get() (admin, earner string, err error) {
	raw, err := credentials.Get(keyringService, keyringUserSecureVM)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("could not read the Secure VM's guest passwords from the keychain: %w", err)
	}
	var p secureVMPasswords
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return "", "", fmt.Errorf("the Secure VM's guest passwords in the keychain are unreadable: %w", err)
	}
	return p.Admin, p.Earner, nil
}

// Set keeps the passwords.
func (SecureVMPasswords) Set(admin, earner string) error {
	raw, err := json.Marshal(secureVMPasswords{Admin: admin, Earner: earner})
	if err != nil {
		return err
	}
	if err := credentials.Set(keyringService, keyringUserSecureVM, string(raw)); err != nil {
		return fmt.Errorf("could not keep the Secure VM's guest passwords in the keychain: %w", err)
	}
	return nil
}

// Delete forgets the passwords. None kept is not an error.
func (SecureVMPasswords) Delete() error {
	if err := credentials.Delete(keyringService, keyringUserSecureVM); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return err
	}
	return nil
}
