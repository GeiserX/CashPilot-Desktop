// Package releasecheck asks GitHub, at most once a day, for the newest
// CashPilotClub Desktop release, so the window can say that one is out. It
// only reads: it never downloads or installs anything.
//
// The request names nothing about the user. It is one unauthenticated GET of
// the public "latest release" endpoint with a fixed User-Agent (GitHub refuses
// requests without one) and the Accept header. It has no version, no ID, no
// cookie and no query. The web app does the same (CashPilot app/update_check.py).
package releasecheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// LatestURL is GitHub's latest-release endpoint for GeiserX/CashPilot, where
// Desktop builds ship alongside server releases from v4.0.0 on. It leaves out
// drafts and pre-releases.
const LatestURL = "https://api.github.com/repos/GeiserX/CashPilot/releases/latest"

// ReleasesPrefix is the only place a "what's new" link may point to.
const ReleasesPrefix = "https://github.com/GeiserX/CashPilot/releases/"

// DesktopAssetPrefix marks a release asset as a CashPilotClub Desktop build.
// Server-only releases on GeiserX/CashPilot carry no asset with this prefix
// and are ignored by the Desktop update check.
const DesktopAssetPrefix = "CashPilot-Desktop-"

// UserAgent is the whole User-Agent the request sends. It carries no version.
const UserAgent = "CashPilotClub-Desktop"

// Interval is the least time between two requests.
const Interval = 24 * time.Hour

// maxBody caps how much of the answer is read.
const maxBody = 1 << 20

// tagPattern is the web app's tag rule: vMAJOR.MINOR.PATCH, no leading zeros,
// no suffix. A pre-release tag such as v2.4.0-rc1 never matches.
var tagPattern = regexp.MustCompile(`^v(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})$`)

// ErrNoDesktopBuild is returned for a published release that carries no
// CashPilot-Desktop-* asset, such as a server-only release. It means "unknown",
// not "nothing new": the caller keeps the release it saw before.
var ErrNoDesktopBuild = errors.New("releasecheck: release carries no Desktop build")

// Release is the newest published release: its tag and the page that says
// what changed.
type Release struct {
	Tag string
	URL string
}

// Parse reads GitHub's answer. It refuses a draft, a pre-release and any tag
// that is not a plain vX.Y.Z. A published release with no CashPilot-Desktop-*
// asset returns ErrNoDesktopBuild, so a server-only release never replaces a
// Desktop release the user was already told about. A release
// page outside GeiserX/CashPilot's releases is replaced by the tag's own page,
// because the window opens the link as it is.
func Parse(body []byte) (Release, error) {
	var raw struct {
		TagName    string `json:"tag_name"`
		HTMLURL    string `json:"html_url"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			Name string `json:"name"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Release{}, fmt.Errorf("releasecheck: read answer: %w", err)
	}
	if raw.Draft || raw.Prerelease {
		return Release{}, fmt.Errorf("releasecheck: %q is not a published release", raw.TagName)
	}
	if !tagPattern.MatchString(raw.TagName) {
		return Release{}, fmt.Errorf("releasecheck: %q is not a release tag", raw.TagName)
	}
	hasDesktop := false
	for _, asset := range raw.Assets {
		if strings.HasPrefix(asset.Name, DesktopAssetPrefix) {
			hasDesktop = true
			break
		}
	}
	if !hasDesktop {
		return Release{}, ErrNoDesktopBuild
	}
	return Release{Tag: raw.TagName, URL: PageURL(raw.TagName, raw.HTMLURL)}, nil
}

// PageURL is htmlURL when it is a page of GeiserX/CashPilot's releases, else
// the tag's own release page.
func PageURL(tag, htmlURL string) string {
	if strings.HasPrefix(htmlURL, ReleasesPrefix) && !strings.ContainsAny(htmlURL, " \t\r\n\"'<>") {
		return htmlURL
	}
	return ReleasesPrefix + "tag/" + tag
}

// version reads "v1.2.3" or "1.2.3"; ok is false for anything else.
func version(s string) (v [3]int, ok bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "v") {
		s = "v" + s
	}
	m := tagPattern.FindStringSubmatch(s)
	if m == nil {
		return v, false
	}
	for i := range 3 {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

// Newer is true only when both versions are known and latest is above current.
// An unknown side ("" on a development build) is never newer.
func Newer(latest, current string) bool {
	l, ok := version(latest)
	if !ok {
		return false
	}
	c, ok := version(current)
	if !ok {
		return false
	}
	for i := range 3 {
		if l[i] != c[i] {
			return l[i] > c[i]
		}
	}
	return false
}

// Due is true when no check is recorded, the record does not parse, the clock
// went back past it, or a full Interval has passed.
func Due(last string, now time.Time) bool {
	t, err := time.Parse(time.RFC3339, last)
	if err != nil {
		return true
	}
	if t.After(now) {
		return true
	}
	return now.Sub(t) >= Interval
}

// Fetch asks url for the latest release. Any answer other than 200 is an error.
func Fetch(ctx context.Context, client *http.Client, url string) (Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return Release{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		return Release{}, fmt.Errorf("releasecheck: GitHub answered %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return Release{}, err
	}
	return Parse(body)
}
