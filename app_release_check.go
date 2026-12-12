package main

import (
	"context"
	"net/http"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/config"
	"github.com/GeiserX/CashPilot-Desktop/internal/releasecheck"
)

// The release check: once a day the window asks GitHub for the newest
// CashPilotClub Desktop release and, when it is newer than this build, shows a
// note the user can close. It never downloads or installs anything, and the
// request carries nothing about the user (internal/releasecheck).

// releaseCheckURL, releaseCheckTick and releaseHTTP are swapped by tests.
var (
	releaseCheckURL  = releasecheck.LatestURL
	releaseCheckTick = time.Hour
	releaseHTTP      = &http.Client{Timeout: 10 * time.Second}
	releaseNow       = time.Now
)

// announceRelease tells the window the newest release changed; tests replace it.
var announceRelease = func(a *App) { a.emitEvent("release:changed") }

// ReleaseNotice is the note the window shows: the new version and its release page.
type ReleaseNotice struct {
	Version string `json:"version"`
	URL     string `json:"url"`
}

// startReleaseCheck runs the check once now and then on every tick; each run
// asks GitHub only when a day has passed since the last request.
func (a *App) startReleaseCheck(ctx context.Context) {
	go func() {
		a.runReleaseCheck(ctx)
		ticker := time.NewTicker(releaseCheckTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.runReleaseCheck(ctx)
			}
		}
	}()
}

type releaseResult struct {
	claimedAt string
	release   releasecheck.Release
}

// runReleaseCheck asks GitHub when the check is on and due, and reports
// whether it did. The day is claimed under the config lock BEFORE the request,
// so a failed request, a crash or a second process never makes a second one.
func (a *App) runReleaseCheck(ctx context.Context) bool {
	if ctx == nil || a.cfg == nil {
		return false
	}
	a.releaseCheckMu.Lock()
	defer a.releaseCheckMu.Unlock()
	if a.pendingRelease != nil {
		a.saveReleaseResult()
		return false
	}
	claimed := false
	now := releaseNow()
	claimedAt := now.UTC().Format(time.RFC3339)
	err := a.cfg.Update(func(cur *config.AppConfig) {
		if cur.UpdateCheckOff {
			return
		}
		var state config.UpdateCheck
		if cur.UpdateCheck != nil {
			state = *cur.UpdateCheck
		}
		if !releasecheck.Due(state.LastCheck, now) {
			return
		}
		state.LastCheck = claimedAt
		cur.UpdateCheck = &state
		claimed = true
	})
	if err != nil || !claimed {
		return false
	}
	release, err := releasecheck.Fetch(ctx, releaseHTTP, releaseCheckURL)
	if err != nil {
		// Unknown: keep what was seen before and say nothing until tomorrow.
		return true
	}
	a.pendingRelease = &releaseResult{claimedAt: claimedAt, release: release}
	a.saveReleaseResult()
	return true
}

// Called with releaseCheckMu held. Retry a failed write on the next tick.
// A later claim by another window supersedes this result.
func (a *App) saveReleaseResult() {
	pending := a.pendingRelease
	changed := false
	err := a.cfg.Update(func(cur *config.AppConfig) {
		if cur.UpdateCheck == nil || cur.UpdateCheck.LastCheck != pending.claimedAt {
			return
		}
		state := *cur.UpdateCheck
		changed = state.Latest != pending.release.Tag || state.URL != pending.release.URL
		state.Latest = pending.release.Tag
		state.URL = pending.release.URL
		cur.UpdateCheck = &state
	})
	if err != nil {
		return
	}
	a.pendingRelease = nil
	if changed {
		announceRelease(a)
	}
}

// releaseNotice is the note to show, or nil: the check is off, this build does
// not know its version, the newest release is not newer, or the user closed
// the note for that release.
func releaseNotice(cfg config.AppConfig) *ReleaseNotice {
	state := cfg.UpdateCheck
	if cfg.UpdateCheckOff || state == nil || state.Latest == "" {
		return nil
	}
	if !releasecheck.Newer(state.Latest, AppVersion()) || state.Dismissed == state.Latest {
		return nil
	}
	return &ReleaseNotice{
		Version: state.Latest[1:],
		URL:     releasecheck.PageURL(state.Latest, state.URL),
	}
}

// DismissReleaseNotice closes the note for version ("2.4.0" or "v2.4.0"). It
// stays closed until a newer release comes out.
func (a *App) DismissReleaseNotice(version string) error {
	if err := a.ready(); err != nil {
		return err
	}
	tag := version
	if tag != "" && tag[0] != 'v' {
		tag = "v" + tag
	}
	return a.cfg.Update(func(cur *config.AppConfig) {
		var state config.UpdateCheck
		if cur.UpdateCheck != nil {
			state = *cur.UpdateCheck
		}
		state.Dismissed = tag
		cur.UpdateCheck = &state
	})
}
