package collectors

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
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
	// cutBody is set when the headers came but the body did not finish: a
	// connection problem, not a reply the collector could not read.
	cutBody bool
	// bodies holds the last body read from each URL, for the shape check.
	// It never leaves this file.
	bodies map[string][]byte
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
	p.cutBody = false
}

// read records the body of a reply, or that reading it failed.
func (p *checkProbe) read(url string, body []byte, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.cutBody = true
		return
	}
	if p.bodies == nil {
		p.bodies = map[string][]byte{}
	}
	p.bodies[url] = body
}

// checkShapes says, per service, whether the replies of a check carry the
// balance a working login returns. The collectors read a missing field as
// zero, which the dashboard keeps; a check must not call that a working
// login. An explicit zero passes.
var checkShapes = map[string]func(bodies map[string][]byte) bool{
	"bitping": func(b map[string][]byte) bool {
		return jsonNumberAt(b["https://nodes.bitping.com/api/v2/payouts/earnings"], "usdEarnings")
	},
	"grass": func(b map[string][]byte) bool {
		return jsonNumberAt(b["https://api.getgrass.io/retrieveUser"], "result", "data", "totalPoints")
	},
	"honeygain": func(b map[string][]byte) bool {
		return jsonNumberAt(b["https://dashboard.honeygain.com/api/v1/users/balances"], "data", "payout", "usd_cents")
	},
	// IdlePay's collector already refuses a reply without both amounts.
	"idlepay": func(map[string][]byte) bool { return true },
	"proxyrack": func(b map[string][]byte) bool {
		v, ok := jsonAt(b["https://peer.proxyrack.com/api/balance"], "data", "balance")
		amount, isString := v.(string)
		if !ok || !isString {
			return false
		}
		n, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(amount, "$")), 64)
		return err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
	},
	"traffmonetizer": func(b map[string][]byte) bool {
		return jsonNumberAt(b["https://data.traffmonetizer.io/api/app_user/get_balance"], "data", "balance")
	},
	"vast-ai": func(b map[string][]byte) bool {
		body := b["https://console.vast.ai/api/v0/users/me/machine-earnings"]
		var data map[string]any
		if json.Unmarshal(body, &data) != nil {
			return false
		}
		found := false
		for _, key := range []string{"per_machine", "machine_earnings"} {
			if rows, ok := data[key].([]any); ok {
				// A new host can have no machines. Every actual row needs an amount.
				for _, row := range rows {
					if !hasAmount(row, "total", "total_earn", "gpu_earn", "sto_earn", "bwu_earn", "bwd_earn") {
						return false
					}
				}
				found = true
			}
		}
		return found || hasAmount(data["summary"], "total_gpu", "total_stor", "total_bwu", "total_bwd") ||
			hasAmount(data["current"], "total", "balance") || hasAmount(data, "total")
	},
}

func hasAmount(value any, keys ...string) bool {
	obj, _ := value.(map[string]any)
	for _, key := range keys {
		if _, ok := obj[key].(float64); ok {
			return true
		}
	}
	return false
}

// jsonAt returns the value at path in a JSON object body.
func jsonAt(body []byte, path ...string) (any, bool) {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return nil, false
	}
	for _, key := range path {
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = obj[key]; !ok {
			return nil, false
		}
	}
	return v, true
}

func jsonNumberAt(body []byte, path ...string) bool {
	v, ok := jsonAt(body, path...)
	_, isNumber := v.(float64)
	return ok && isNumber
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
	if shape := checkShapes[slug]; err == nil && (shape == nil || !shape(probe.bodies)) {
		return CheckResult{Outcome: CheckUnexpected}
	}
	return CheckResult{Outcome: classifyCheck(err, probe.requests, probe.status, probe.transport || probe.cutBody)}
}

// classifyCheck maps the last answer to an outcome. requests is 0 when the
// collector stopped before asking anything, which only a missing value does.
// transport covers a reply whose body was cut off as well as one that never
// came.
func classifyCheck(err error, requests, status int, transport bool) string {
	var classified collectorError
	switch {
	case err == nil:
		return CheckOK
	case requests == 0:
		return CheckMissing
	case transport:
		return CheckUnreachable
	case errors.As(err, &classified) && classified.kind == "shape":
		return CheckUnexpected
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
