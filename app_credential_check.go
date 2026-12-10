package main

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/collectors"
)

// Test login: the deploy form's button that asks the provider whether the
// values typed in work, before anything is deployed (CashPilot-Desktop-doz).
// It saves nothing, logs nothing and emits nothing; the answer is an outcome
// code (internal/collectors/check.go).

// credentialCheckCooldown is the least time between two tests of one service:
// generous enough that the button is useless for guessing a password, short
// enough that fixing a typo does not mean waiting. The web app uses the same.
const credentialCheckCooldown = 20 * time.Second

// credentialCheckNow is swapped by tests.
var credentialCheckNow = time.Now

// credentialChecker is the optional part of the collector registry that tests
// a login, so test fakes of collectorRegistry need not implement it.
type credentialChecker interface {
	CheckCredentials(ctx context.Context, slug string, creds map[string]string) collectors.CheckResult
}

// credentialChecks holds when each service was last tested.
type credentialChecks struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// claim reserves slug's test now, or says how many seconds remain.
func (c *credentialChecks) claim(slug string, now time.Time) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		c.last = map[string]time.Time{}
	}
	if prev, ok := c.last[slug]; ok {
		if wait := credentialCheckCooldown - now.Sub(prev); wait > 0 && !prev.After(now) {
			return int(math.Ceil(wait.Seconds())), false
		}
	}
	c.last[slug] = now
	return 0, true
}

// TestServiceCredentials asks slug's provider whether values (the deploy form,
// with a blank secret meaning the saved one) are a working login. One request
// path per click, at most one test per service per 20 s, and nothing is kept.
func (a *App) TestServiceCredentials(slug string, values map[string]string) (collectors.CheckResult, error) {
	if err := a.ready(); err != nil {
		return collectors.CheckResult{}, err
	}
	checker, ok := a.collectors.(credentialChecker)
	if !ok || !isCheckable(slug) {
		return collectors.CheckResult{Outcome: collectors.CheckUnsupported}, nil
	}
	creds, err := a.withSavedSecrets(slug, values, false)
	if err != nil {
		return collectors.CheckResult{}, err
	}
	if wait, ok := a.credentialChecks.claim(slug, credentialCheckNow()); !ok {
		return collectors.CheckResult{Outcome: collectors.CheckCooldown, RetryAfter: wait}, nil
	}
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return checker.CheckCredentials(ctx, slug, creds), nil
}

func isCheckable(slug string) bool {
	for _, s := range collectors.CheckSlugs() {
		if s == slug {
			return true
		}
	}
	return false
}
