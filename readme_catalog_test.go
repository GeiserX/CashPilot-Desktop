package main

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
)

func readmeBody(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	return string(raw)
}

func repoCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	cat, err := catalog.LoadEmbedded(os.DirFS("."))
	if err != nil {
		t.Fatalf("load catalog: %v", err)
	}
	return cat
}

// THE RULE: every live service's referral link is in the README.
//
// A referral link is revenue. A service that ships in the catalog but whose signup
// link is missing from the README sends every reader who finds it there to the
// provider's bare front page instead, and that signup pays nothing. Bytebenefit was
// exactly that: active in the catalog with code Brl4z3, absent from the README.
//
// The assertion is on the URL the catalog declares, character for character, because
// a link that survives as a bare domain is the same lost revenue as no link at all.
func TestEveryLiveReferralLinkIsInTheReadme(t *testing.T) {
	readme := readmeBody(t)
	for _, svc := range repoCatalog(t).ListVisible() {
		url := strings.TrimSpace(svc.Referral.SignupURL)
		if url == "" {
			continue
		}
		if !strings.Contains(readme, url) {
			t.Errorf("%s (%s) ships signup_url %q, which the README does not link", svc.Slug, svc.Status, url)
		}
	}
}

// A referral code the catalog carries must survive into the README's link, so a
// rewritten or "cleaned up" URL that drops the code is caught.
func TestReadmeReferralLinksCarryTheirCode(t *testing.T) {
	readme := readmeBody(t)
	for _, svc := range repoCatalog(t).ListVisible() {
		code := strings.TrimSpace(svc.Referral.Code)
		url := strings.TrimSpace(svc.Referral.SignupURL)
		if code == "" || url == "" || !catalog.CodeAttributesURL(code, url) {
			continue
		}
		for _, link := range regexp.MustCompile(`https?://[^\s)|]+`).FindAllString(readme, -1) {
			if strings.HasPrefix(link, url) || !strings.HasPrefix(link, strings.SplitN(url, "?", 2)[0]) {
				continue
			}
			t.Errorf("%s: the README links %q, which drops the referral code %q that %q carries",
				svc.Slug, link, code, url)
		}
	}
}

// THE RULE, for docs/services.md: a service row that links a provider with a referral
// code links the catalog's own signup_url, character for character.
//
// The page is kept by hand and shows a representative selection, so it does not have
// to list every service. But a row it does show is a signup path, and a row that links
// the provider's front page pays nothing. Repocket and Deeper Network sat there with
// bare links while the catalog and the README carried their codes.
//
// Every visible entry with a code needs a row too, so a coded service cannot drop off
// the page unnoticed. Wipter was missing that way.
func TestServicesPageRowsLinkTheCatalogSignupURL(t *testing.T) {
	raw, err := os.ReadFile("docs/services.md")
	if err != nil {
		t.Fatalf("read docs/services.md: %v", err)
	}
	cat := repoCatalog(t)
	byName := map[string]catalog.Service{}
	for _, svc := range cat.List() {
		byName[svc.Name] = svc
	}

	row := regexp.MustCompile(`^\|\s*\[([^\]]+)\]\(([^)\s]+)\)\s*\|`)
	listed := map[string]bool{}
	rows := 0
	for i, line := range strings.Split(string(raw), "\n") {
		m := row.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		rows++
		name, url := m[1], m[2]
		svc, ok := byName[name]
		if !ok {
			t.Errorf("docs/services.md:%d links %q, which matches no catalog entry by name, so its link cannot be checked", i+1, name)
			continue
		}
		listed[svc.Slug] = true
		want := strings.TrimSpace(svc.Referral.SignupURL)
		if strings.TrimSpace(svc.Referral.Code) != "" && url != want {
			t.Errorf("docs/services.md:%d links %s to %q; the catalog's signup_url is %q", i+1, name, url, want)
		}
	}
	if rows < 20 {
		t.Fatalf("found only %d service rows in docs/services.md; the table format changed, so this check proves nothing", rows)
	}

	for _, svc := range cat.ListVisible() {
		if strings.TrimSpace(svc.Referral.Code) != "" && !listed[svc.Slug] {
			t.Errorf("%s carries referral code %q but has no row in docs/services.md", svc.Name, svc.Referral.Code)
		}
	}
}

// The README and docs/services.md state how many services ship. Retired entries stay
// in the catalog (the sync vendors the web catalog whole) but the app hides them and
// refuses to deploy them, so the headline number is the visible one. The visible ones
// are active or beta, and the text says how many of each: calling every visible
// service "active" overstated the beta ones. A count written by hand goes stale on
// the next sync unless something checks it.
func TestReadmeServiceCountsMatchTheCatalog(t *testing.T) {
	cat := repoCatalog(t)
	visible := cat.ListVisible()
	retired := len(cat.List()) - len(visible)
	byStatus := map[string]int{}
	for _, svc := range visible {
		byStatus[strings.ToLower(strings.TrimSpace(svc.Status))]++
	}
	if byStatus["active"]+byStatus["beta"] != len(visible) {
		t.Fatalf("visible services are not all active or beta (%v); the stated split no longer covers them", byStatus)
	}

	split := regexp.MustCompile(`catalog of (\d+) (?:passive-income )?services, (\d+) active and (\d+) in beta`)
	retiredRe := regexp.MustCompile(`carries (\d+) retired`)
	for _, file := range []string{"README.md", "docs/services.md"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		text := string(raw)
		for _, tc := range []struct {
			what  string
			re    *regexp.Regexp
			group int
			count int
		}{
			{"visible", split, 1, len(visible)},
			{"active", split, 2, byStatus["active"]},
			{"beta", split, 3, byStatus["beta"]},
			{"retired", retiredRe, 1, retired},
		} {
			match := tc.re.FindStringSubmatch(text)
			if match == nil {
				t.Fatalf("%s no longer states its %s service count (pattern %s)", file, tc.what, tc.re)
			}
			stated, err := strconv.Atoi(match[tc.group])
			if err != nil {
				t.Fatalf("%s: parse %s count %q: %v", file, tc.what, match[tc.group], err)
			}
			if stated != tc.count {
				t.Errorf("%s says %d %s services; the catalog has %d", file, stated, tc.what, tc.count)
			}
		}
	}
}
