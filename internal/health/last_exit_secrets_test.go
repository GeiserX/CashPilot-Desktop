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
			got := Collect(context.Background(), &fakeWindowLogs{run: run.logs}, fakeCatalog{}, []Deployed{loopingDeployed("urnetwork")})["urnetwork"]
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

// What a loop's run printed still picks the explanation: a refused login, a provider
// that limits sign-ins, a network it cannot reach, and anything else. A run that
// ended is explained as the cause of its exit; the current run, still running, only
// as something it printed while running.
func TestALoopsLastErrorPicksAWrittenExplanation(t *testing.T) {
	cases := map[string]string{
		urnetworkRun: "login",
		"panic: 429 Too Many Requests: Too many recent sign-in attempts for this account from your network address\n": "rateLimited",
		"level=error msg=\"dial tcp: lookup api.example.net: no such host\"\n":                                        "network",
		"FATAL: could not open /data/state.db\n":                                                                      "other",
	}
	for logs, cause := range cases {
		for prefix, dep := range map[string]Deployed{"go.health.running.": loopingDeployed("urnetwork"), "go.health.exit.": endedLoopDeployed("urnetwork")} {
			got := Collect(context.Background(), &fakeWindowLogs{run: logs}, fakeCatalog{}, []Deployed{dep})["urnetwork"]
			if !strings.Contains(reasonText(got), i18n.T(prefix+cause)) {
				t.Errorf("run %q (%s): want the %s explanation, got %q", logs, dep.Run.Status, prefix+cause, reasonText(got))
			}
		}
	}
	// A run that printed no error line adds nothing beyond "it keeps restarting".
	got := Collect(context.Background(), &fakeWindowLogs{run: "all good\nshutting down\n"}, fakeCatalog{}, []Deployed{loopingDeployed("urnetwork")})["urnetwork"]
	for _, key := range explanationKeys {
		if strings.Contains(reasonText(got), i18n.T(key)) {
			t.Errorf("a run with no error line must add no cause, got %q", reasonText(got))
		}
	}
}

// explanationKeys is every written explanation of a loop's error.
var explanationKeys = []string{
	"go.health.exit.login", "go.health.exit.rateLimited", "go.health.exit.network", "go.health.exit.other",
	"go.health.running.login", "go.health.running.rateLimited", "go.health.running.network", "go.health.running.other",
}

// predefinedReason says reason is one of the explanations this package writes, never
// text taken from elsewhere.
func predefinedReason(reason string) bool {
	for _, key := range append([]string{"go.health.restarting", "go.health.noSignals", "go.health.noHits", "go.health.logsUnread"}, explanationKeys...) {
		if reason == i18n.T(key) {
			return true
		}
	}
	return false
}

// loopingDeployed is a first copy the runtime started again nine times, up for two
// seconds now.
func loopingDeployed(slug string) Deployed {
	now := time.Now()
	return Deployed{Slug: slug, ContainerState: "running", Runtime: "docker", ContainerID: "c1", Run: &RunFacts{
		ContainerID: "c1", Status: "running", RestartCount: 9, StartedAt: now.Add(-2 * time.Second), ReadAt: now,
	}}
}

// endedLoopDeployed is a first copy the runtime started again nine times, restarting
// now after a run of one second that ended a second ago.
func endedLoopDeployed(slug string) Deployed {
	now := time.Now()
	return Deployed{Slug: slug, ContainerState: "running", Runtime: "docker", ContainerID: "c1", Run: &RunFacts{
		ContainerID: "c1", Status: "restarting", RestartCount: 9, StartedAt: now.Add(-2 * time.Second), FinishedAt: now.Add(-time.Second), ReadAt: now,
	}}
}
