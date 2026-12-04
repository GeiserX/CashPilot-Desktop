package config

import (
	"errors"
	"testing"

	"github.com/zalando/go-keyring"
)

func TestSecureVMPasswordsAreKeptAndForgotten(t *testing.T) {
	keyring.MockInit()
	var p SecureVMPasswords
	if a, e, err := p.Get(); err != nil || a != "" || e != "" {
		t.Fatalf("none kept: %q %q %v", a, e, err)
	}
	if err := p.Delete(); err != nil {
		t.Errorf("forgetting none kept: %v", err)
	}
	if err := p.Set("admin-pw", "earner-pw"); err != nil {
		t.Fatal(err)
	}
	if a, e, err := p.Get(); err != nil || a != "admin-pw" || e != "earner-pw" {
		t.Fatalf("kept: %q %q %v", a, e, err)
	}
	if err := p.Delete(); err != nil {
		t.Fatal(err)
	}
	if a, _, err := p.Get(); err != nil || a != "" {
		t.Errorf("after Delete: %q %v", a, err)
	}
}

func TestSecureVMPasswordsReportAKeychainThatFails(t *testing.T) {
	keyring.MockInit()
	if err := keyring.Set(keyringService, keyringUserSecureVM, "not json"); err != nil {
		t.Fatal(err)
	}
	var p SecureVMPasswords
	if _, _, err := p.Get(); err == nil {
		t.Error("an unreadable entry gave no error")
	}
	keyring.MockInitWithError(errors.New("locked"))
	defer keyring.MockInit()
	if _, _, err := p.Get(); err == nil {
		t.Error("Get: a keychain that refuses gave no error")
	}
	if err := p.Set("a", "b"); err == nil {
		t.Error("Set: a keychain that refuses gave no error")
	}
	if err := p.Delete(); err == nil {
		t.Error("Delete: a keychain that refuses gave no error")
	}
}
