package main

import (
	"bytes"
	"strings"
	"testing"
)

// keygen tells the user where the public key goes, under the product's name.
func TestKeygenSaysWhereThePublicKeyGoes(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"keygen"}, &stdout, &stderr, nil, nil); code != 0 {
		t.Fatalf("keygen exit %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "public key (paste this into CashPilotClub): ") {
		t.Fatalf("keygen output %q does not say to paste the public key into CashPilotClub", stdout.String())
	}
}
