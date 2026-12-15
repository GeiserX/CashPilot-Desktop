package health

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
)

// secretRun is a last run whose error line carries a secret, and the pieces of that
// secret that must never reach a Report. Every value is made at run time from the
// test's name, so no literal in this file looks like a credential to a scanner.
type secretRun struct {
	name   string
	logs   string
	pieces []string
}

func secretRuns(t *testing.T) []secretRun {
	t.Helper()
	sum := sha256.Sum256([]byte(t.Name()))
	hex := fmt.Sprintf("%x", sum)
	token := "tk" + hex[:30]
	password := "pw" + hex[30:46]
	keyBody := base64.StdEncoding.EncodeToString(sum[:]) + base64.StdEncoding.EncodeToString([]byte(hex))
	pemHead, pemTail := "-----BEGIN "+"PRIVATE KEY-----", "-----END "+"PRIVATE KEY-----"
	phrase := func(n int) []string {
		words := make([]string, n)
		for i := range words {
			// Lower-case letters only, like a recovery phrase's words.
			words[i] = string(rune('a'+int(sum[i%len(sum)])%26)) + string(rune('a'+i%26)) + strings.Repeat(string(rune('a'+int(sum[(i+7)%len(sum)])%26)), 3)
		}
		return words
	}
	twelve, twentyFour := phrase(12), phrase(24)
	return []secretRun{
		{"token", "starting\npanic: login failed: Authorization: Bearer " + token + "\n", []string{token}},
		{"password", "fatal: invalid password " + password + " for user someone\n", []string{password}},
		{"private key", "error: could not load key " + pemHead + " " + keyBody + " " + pemTail + "\n", []string{pemHead, keyBody}},
		{"twelve words", "Mnemonic (SAVE THIS SECURELY):\nerror: wallet phrase rejected: " + strings.Join(twelve, " ") + "\n", twelve},
		{"twenty-four words", "panic: recovery phrase " + strings.Join(twentyFour, " ") + " failed\n", twentyFour},
	}
}

// A third-party container's log is the container's, not ours: a token, a password, a
// private key or a wallet's recovery phrase can sit on the very line it prints as it
// gives up. The dashboard row, its tooltip, the Needs attention item and the bell are
// all drawn from Report.Reasons, so nothing read from a log may reach them: only an
// explanation written here, picked by what kind of error it was.
func TestALoopsLastErrorNeverCarriesLogTextIntoTheReport(t *testing.T) {
	for _, run := range secretRuns(t) {
		t.Run(run.name, func(t *testing.T) {
			got := Collect(context.Background(), &fakeRunLogs{lastRun: run.logs}, fakeCatalog{}, []Deployed{loopingDeployed("urnetwork")})["urnetwork"]
			if got.State != StateFailing {
				t.Fatalf("a crash loop must be failing, got %+v", got)
			}
			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			for _, piece := range run.pieces {
				if strings.Contains(string(encoded), piece) {
					t.Errorf("the report carries %q from the log: %s", piece, encoded)
				}
			}
			for _, reason := range got.Reasons {
				if !predefinedReason(reason) {
					t.Errorf("reason %q is not one of the explanations written for it", reason)
				}
			}
		})
	}
}

// What a loop's last run printed still picks the explanation: a refused login, a
// provider that limits sign-ins, a network it cannot reach, and anything else.
func TestALoopsLastErrorPicksAWrittenExplanation(t *testing.T) {
	cases := map[string]string{
		urnetworkRun: "go.health.exit.login",
		"panic: 429 Too Many Requests: Too many recent sign-in attempts for this account from your network address\n": "go.health.exit.rateLimited",
		"level=error msg=\"dial tcp: lookup api.example.net: no such host\"\n":                                        "go.health.exit.network",
		"FATAL: could not open /data/state.db\n":                                                                      "go.health.exit.other",
	}
	for logs, key := range cases {
		got := Collect(context.Background(), &fakeRunLogs{lastRun: logs}, fakeCatalog{}, []Deployed{loopingDeployed("urnetwork")})["urnetwork"]
		if !strings.Contains(reasonText(got), i18n.T(key)) {
			t.Errorf("last run %q: want the %s explanation, got %q", logs, key, reasonText(got))
		}
	}
	// A run that printed no error line adds nothing beyond "it keeps restarting".
	got := Collect(context.Background(), &fakeRunLogs{lastRun: "all good\nshutting down\n"}, fakeCatalog{}, []Deployed{loopingDeployed("urnetwork")})["urnetwork"]
	for _, key := range []string{"go.health.exit.login", "go.health.exit.rateLimited", "go.health.exit.network", "go.health.exit.other"} {
		if strings.Contains(reasonText(got), i18n.T(key)) {
			t.Errorf("a run with no error line must add no cause, got %q", reasonText(got))
		}
	}
}

// predefinedReason says reason is one of the explanations this package writes, never
// text taken from elsewhere.
func predefinedReason(reason string) bool {
	for _, key := range []string{
		"go.health.restarting", "go.health.noSignals", "go.health.noHits", "go.health.logsUnread",
		"go.health.exit.login", "go.health.exit.rateLimited", "go.health.exit.network", "go.health.exit.other",
	} {
		if reason == i18n.T(key) {
			return true
		}
	}
	return false
}

// loopingDeployed is a first copy the runtime keeps starting again, up for two seconds.
func loopingDeployed(slug string) Deployed {
	now := time.Now()
	return Deployed{Slug: slug, ContainerState: "running", Runtime: "docker", ContainerID: "c1", Run: &RunFacts{
		ContainerID: "c1", Status: "running", StartedAt: now.Add(-2 * time.Second),
		Restarts: []time.Time{now.Add(-time.Minute), now.Add(-30 * time.Second), now.Add(-2 * time.Second)},
	}}
}
