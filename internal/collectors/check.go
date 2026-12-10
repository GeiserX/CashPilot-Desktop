package collectors

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"
)

// Testing a login before deploy (CashPilot-Desktop-doz). The check runs the
// service's own collector once, on the values in the deploy form, and keeps
// nothing: no earnings row, no device record, no log line. It answers with an
// outcome code only. Neither the provider's reply nor any error text leaves
// this file, because a refused login often echoes what was sent and a
// transport error can carry the URL.

// Check outcomes. The window turns each one into a sentence.
const (
	CheckOK           = "ok"
	CheckRejected     = "rejected"
	CheckMissing      = "missing"
	CheckUnreachable  = "unreachable"
	CheckProviderBusy = "providerBusy"
	CheckProviderDown = "providerDown"
	CheckUnexpected   = "unexpected"
	CheckCooldown     = "cooldown"
	CheckUnsupported  = "unsupported"
)

// CheckResult is what the window gets: an outcome and, for a cooldown, the
// seconds to wait.
type CheckResult struct {
	Outcome    string `json:"outcome"`
	RetryAfter int    `json:"retryAfter,omitempty"`
}

// CheckTimeout bounds one check.
const CheckTimeout = 15 * time.Second

// credentialChecks are the services whose login is cheap to test and safe to
// repeat: one read-only request with a token, or one ordinary login. Left out
// on purpose: IPRoyal (repeated logins bring a captcha and can lock the
// account), Repocket and EarnFM (the collector logs in with a password the
// deploy does not use), EarnApp (the read rotates session state), Mysterium
// (its collector records each node), cookie logins (they expire in hours and
// the deploy does not use them), and the pools (an address, not a login).
var credentialChecks = map[string]bool{
	"bitping":        true,
	"grass":          true,
	"honeygain":      true,
	"idlepay":        true,
	"proxyrack":      true,
	"traffmonetizer": true,
	"vast-ai":        true,
}

// checkDrops are form keys a check must not pass on, because the collector
// would record something with them (ProxyRack's device check).
var checkDrops = map[string][]string{
	"proxyrack": {"UUID"},
}

// CheckSlugs lists the services with a Test login button, sorted.
func CheckSlugs() []string {
	return slices.Sorted(maps.Keys(credentialChecks))
}

// checkProbe rides in the context of a check: the send path makes a single
// attempt and records what it saw, so the outcome comes from status codes and
// never from text.
type checkProbe struct {
	mu        sync.Mutex
	requests  int
	status    int
	transport bool
}

type checkProbeKey struct{}

func probeFrom(ctx context.Context) *checkProbe {
	p, _ := ctx.Value(checkProbeKey{}).(*checkProbe)
	return p
}

func (p *checkProbe) saw(resp *http.Response, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests++
	if err != nil {
		p.transport = true
		p.status = 0
		return
	}
	p.status = resp.StatusCode
	p.transport = false
}

// CheckCredentials tests slug's login with creds once and saves nothing.
func (r *Registry) CheckCredentials(ctx context.Context, slug string, creds map[string]string) CheckResult {
	collect, ok := collectorDispatch[slug]
	if !ok || !credentialChecks[slug] {
		return CheckResult{Outcome: CheckUnsupported}
	}
	values := maps.Clone(creds)
	for _, key := range checkDrops[slug] {
		delete(values, key)
	}
	probe := &checkProbe{}
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, checkProbeKey{}, probe), CheckTimeout)
	defer cancel()
	// A collector runs on a Registry with no store, so nothing it does can be
	// written down.
	isolated := &Registry{http: r.http}
	_, err := collect(isolated, ctx, values)
	probe.mu.Lock()
	defer probe.mu.Unlock()
	return CheckResult{Outcome: classifyCheck(err, probe.requests, probe.status, probe.transport)}
}

// classifyCheck maps the last answer to an outcome. requests is 0 when the
// collector stopped before asking anything, which only a missing value does.
func classifyCheck(err error, requests, status int, transport bool) string {
	switch {
	case err == nil:
		return CheckOK
	case requests == 0:
		return CheckMissing
	case transport:
		return CheckUnreachable
	case status == http.StatusTooManyRequests:
		return CheckProviderBusy
	case status >= 500:
		return CheckProviderDown
	case status == http.StatusBadRequest || status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusUnprocessableEntity:
		return CheckRejected
	default:
		// A 2xx the collector could not use (a 2FA step, a captcha, a new
		// shape), or a status that says nothing about the login.
		return CheckUnexpected
	}
}
