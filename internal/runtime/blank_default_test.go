package runtime

import (
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
)

// A value the catalog constrains with a pattern falls back to its default when
// left blank: validateRequired lets the blank through on that promise. Clearing
// Traffmonetizer's Data folder must keep HOME=/var/lib/tm, the folder its
// device-id volume is mounted on, or every recreate registers a new device.
func TestABlankConstrainedValueKeepsItsDefault(t *testing.T) {
	svc := catalog.Service{Docker: catalog.DockerConfig{Env: []catalog.EnvVar{
		{Key: "HOME", Default: "/var/lib/tm", Pattern: "/var/lib/tm"},
		{Key: "NOTE", Default: "hello"},
	}}}
	for _, blank := range []string{"", "  "} {
		env := buildEnv(svc, map[string]string{"HOME": blank, "NOTE": ""})
		if env["HOME"] != "/var/lib/tm" {
			t.Errorf("HOME=%q left blank became %q, want the default /var/lib/tm", blank, env["HOME"])
		}
		// A value with no pattern is the user's to clear, as before.
		if env["NOTE"] != "" {
			t.Errorf("an unconstrained value cleared by the user became %q", env["NOTE"])
		}
	}
	if env := buildEnv(svc, nil); env["HOME"] != "/var/lib/tm" {
		t.Errorf("HOME omitted became %q", env["HOME"])
	}
	if env := buildEnv(svc, map[string]string{"HOME": "/var/lib/tm"}); env["HOME"] != "/var/lib/tm" {
		t.Errorf("HOME as displayed became %q", env["HOME"])
	}
}
