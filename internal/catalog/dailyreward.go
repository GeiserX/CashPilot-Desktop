package catalog

// The web catalog's `daily_reward:` block (services/_schema.yml): a recurring
// reward the user must act to collect, such as a daily pot, a check-in, a boost
// every few hours or a monthly pool claim. Port of validate_daily_reward in the
// web repository's app/catalog.py.
//
// The web app offers a Claim button and, where the terms allow it, an opt-in
// auto-claim. Desktop has no claim adapters. It shows what the reward is, how
// often it comes, how to claim it and a link to the claim page, and it never
// claims anything itself.
//
// A bad block is dropped with a log line and the service still loads, as on the
// web. The block is read from the YAML node by hand, never decoded into typed
// fields, so a list or a mapping where one word belongs is a dropped block and
// not a yaml error that fails the whole catalog.

import (
	"fmt"
	"log"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/publicsuffix"
	"gopkg.in/yaml.v3"
)

// DailyReward is a service's `daily_reward:` block. Exists false means someone
// checked and the provider has no such reward; an absent block (nil) means
// nobody checked.
type DailyReward struct {
	Exists bool `json:"exists" yaml:"exists"`
	// What and How are plain text, translated in services/_i18n.
	What string `json:"what,omitempty" yaml:"what"`
	How  string `json:"how,omitempty" yaml:"how"`
	// Window is day, month (both from 00:00 UTC) or rolling, which comes back
	// Hours after the last claim.
	Window string `json:"window,omitempty" yaml:"window"`
	Hours  int    `json:"hours,omitempty" yaml:"hours"`
	// Claim is where the user claims it: dashboard, app or extension.
	Claim string `json:"claim,omitempty" yaml:"claim"`
	// URL is the claim page: https on the service's own domain, because fake
	// claim sites exist. Required for claim: dashboard.
	URL     string `json:"url,omitempty" yaml:"url"`
	Source  string `json:"source,omitempty" yaml:"source"`
	Checked string `json:"checked" yaml:"checked"`
	// Site is the registrable domain that URL shares with one of the service's
	// own links, set when the block is checked. The frontend checks the claim
	// button against it, because it has no public-suffix list of its own.
	Site string `json:"site,omitempty" yaml:"-"`
	// AutoClaim is the verdict on the provider's terms for a tool that claims
	// with the user's own login. Desktop never claims, so the verdict is read
	// to keep parity with the web and never reaches the frontend.
	AutoClaim *AutoClaim `json:"-" yaml:"auto_claim"`

	// problem is what makes the block invalid, found while reading it; ""
	// when the shape is right. normalize drops a block that has one.
	problem string
}

// AutoClaim is the terms verdict of a daily reward.
type AutoClaim struct {
	// Verdict is allowed, forbidden or unknown. unknown is never allowed.
	Verdict string `json:"verdict" yaml:"verdict"`
	Source  string `json:"source" yaml:"source"`
	// Clause is a verbatim quote of the terms. It is never translated.
	Clause  string `json:"clause,omitempty" yaml:"clause"`
	Checked string `json:"checked" yaml:"checked"`
}

// The closed sets of services/_schema.yml `daily_reward:`.
var (
	dailyRewardKeys     = []string{"exists", "what", "how", "window", "hours", "claim", "url", "source", "checked", "auto_claim"}
	dailyRewardNoneKeys = []string{"exists", "source", "checked"}
	dailyRewardWindows  = []string{"day", "month", "rolling"}
	dailyRewardClaims   = []string{"app", "dashboard", "extension"}
	autoClaimKeys       = []string{"verdict", "source", "clause", "checked"}
	autoClaimVerdicts   = []string{"allowed", "forbidden", "unknown"}
)

const dailyRewardOffDomain = "daily_reward.url must be https on the domain of the service's website, dashboard or signup link"

// dailyRewardMaxHours is a month, the longest window a rolling reward can have.
const dailyRewardMaxHours = 744

var isoDateShape = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// UnmarshalYAML reads the block and notes the first thing wrong with its shape.
// It never returns an error: one bad block must not fail the catalog.
func (d *DailyReward) UnmarshalYAML(n *yaml.Node) error {
	*d = DailyReward{}
	d.problem = d.read(n)
	return nil
}

// read fills d from n and returns the web loader's message for the first
// problem, or "". The checks run in the web's order. The one check that needs
// the rest of the service, the url's domain, runs in dailyRewardProblem.
func (d *DailyReward) read(n *yaml.Node) string {
	fields, keys, bad := mapping(n)
	if bad {
		return "daily_reward must be a mapping"
	}
	exists, ok := boolean(fields["exists"])
	if !ok {
		return "daily_reward.exists must be true or false"
	}
	d.Exists = exists
	allowed := dailyRewardKeys
	if !exists {
		allowed = dailyRewardNoneKeys
	}
	if extra := extraKeys(keys, allowed); len(extra) > 0 {
		if !exists {
			return "daily_reward with exists: false takes only checked and source, not " + strings.Join(extra, ", ")
		}
		return "daily_reward does not take " + strings.Join(extra, ", ")
	}
	if d.Checked, ok = date(fields["checked"]); !ok {
		return "daily_reward.checked must be a quoted YYYY-MM-DD date"
	}
	if node, has := fields["source"]; has {
		if d.Source, ok = httpsLink(node); !ok {
			return "daily_reward.source must be an https link"
		}
	}
	if !exists {
		return ""
	}
	if d.What, ok = plainText(fields["what"], 160); !ok {
		return "daily_reward.what must be plain text of 160 characters or fewer, with no { or <"
	}
	if node, has := fields["how"]; has {
		if d.How, ok = plainText(node, 240); !ok {
			return "daily_reward.how must be plain text of 240 characters or fewer, with no { or <"
		}
	}
	if d.Window, ok = oneOf(fields["window"], dailyRewardWindows); !ok {
		return "daily_reward.window must be one of " + strings.Join(dailyRewardWindows, ", ")
	}
	hours, hasHours := fields["hours"]
	if d.Window == "rolling" {
		if d.Hours, ok = wholeNumber(hours); !ok || d.Hours < 1 || d.Hours > dailyRewardMaxHours {
			d.Hours = 0
			return fmt.Sprintf("daily_reward.hours must be a whole number of hours from 1 to %d", dailyRewardMaxHours)
		}
	} else if hasHours {
		return "daily_reward.hours goes only with window: rolling"
	}
	if d.Claim, ok = oneOf(fields["claim"], dailyRewardClaims); !ok {
		return "daily_reward.claim must be one of " + strings.Join(dailyRewardClaims, ", ")
	}
	urlNode, hasURL := fields["url"]
	if d.Claim == "dashboard" && !hasURL {
		return "daily_reward.url is required when the reward is claimed on the dashboard"
	}
	if hasURL {
		// The domain is checked in dailyRewardProblem, which has the service's
		// own links. Anything but a string fails that check too.
		if d.URL, ok = str(urlNode); !ok || d.URL == "" {
			d.URL = ""
			return dailyRewardOffDomain
		}
	}
	autoNode, has := fields["auto_claim"]
	if !has {
		return "daily_reward.auto_claim is required when a reward exists: the terms verdict, even if unknown"
	}
	d.AutoClaim = &AutoClaim{}
	if problem := d.AutoClaim.read(autoNode); problem != "" {
		return "daily_reward." + problem
	}
	return ""
}

func (a *AutoClaim) read(n *yaml.Node) string {
	fields, keys, bad := mapping(n)
	if bad {
		return "auto_claim must be a mapping with verdict, source, clause and checked"
	}
	if extra := extraKeys(keys, autoClaimKeys); len(extra) > 0 {
		return "auto_claim does not take " + strings.Join(extra, ", ")
	}
	var ok bool
	if a.Verdict, ok = oneOf(fields["verdict"], autoClaimVerdicts); !ok {
		return "auto_claim.verdict must be one of " + strings.Join(autoClaimVerdicts, ", ")
	}
	if a.Source, ok = httpsLink(fields["source"]); !ok {
		return "auto_claim.source must be an https link to the provider's terms"
	}
	if a.Checked, ok = date(fields["checked"]); !ok {
		return "auto_claim.checked must be a quoted YYYY-MM-DD date"
	}
	// YAML null is the web's None: no clause at all.
	clause, has := fields["clause"]
	if has && clause.Tag == "!!null" {
		has = false
	}
	if a.Verdict == "forbidden" && !has {
		return "auto_claim.clause is required when the verdict is forbidden"
	}
	if has {
		if a.Clause, ok = plainText(clause, 400); !ok {
			return "auto_claim.clause must be the quoted text, 400 characters or fewer, with no { or <"
		}
	}
	return ""
}

// dailyRewardProblem is the web loader's message for what is wrong with svc's
// block, or "" when it is valid or absent.
func dailyRewardProblem(svc Service) string {
	d := svc.DailyReward
	if d == nil {
		return ""
	}
	if d.problem != "" {
		return d.problem
	}
	if d.Exists && d.URL != "" {
		own := false
		domain := RegistrableDomain(d.URL)
		for _, u := range []string{svc.Website, svc.Cashout.DashboardURL, svc.Referral.SignupURL} {
			if mine := RegistrableDomain(u); domain != "" && mine == domain {
				own = true
			}
		}
		if !own {
			return dailyRewardOffDomain
		}
		d.Site = domain
	}
	return ""
}

// normalizeDailyReward drops a block the web loader would refuse, with a log
// line, and keeps the service.
func normalizeDailyReward(svc *Service) {
	if problem := dailyRewardProblem(*svc); problem != "" {
		log.Printf("catalog: %s: dropped the daily_reward block, which the web catalog rejects: %s", svc.Slug, problem)
		svc.DailyReward = nil
	}
}

// registrySecondLevels are the second-level labels of a registry suffix such as
// co.uk or com.br, as in the web loader's _REGISTRY_SECOND_LEVELS.
var registrySecondLevels = map[string]bool{
	"ac": true, "co": true, "com": true, "edu": true, "gob": true, "go": true, "gov": true,
	"ne": true, "net": true, "nom": true, "or": true, "org": true,
}

// RegistrableDomain is the domain an https URL's host was registered under, by
// the public-suffix list (so tenant.github.io, not github.io), or "" when the URL
// is not https, its host is an IP address or a public suffix itself, or it sits
// under a second-level registry suffix such as acme.co.uk or acme.com.br. The
// web loader's _registrable_domain refuses those last ones, and so does this.
func RegistrableDomain(raw string) string {
	if !strings.HasPrefix(raw, "https://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	var labels []string
	for _, l := range strings.Split(strings.TrimRight(strings.ToLower(u.Hostname()), "."), ".") {
		if l != "" {
			labels = append(labels, l)
		}
	}
	if len(labels) < 2 {
		return ""
	}
	host := strings.Join(labels, ".")
	last, second := labels[len(labels)-1], labels[len(labels)-2]
	// Two different addresses share their last two numbers, so an IP address
	// never matches; no top-level domain is all digits (0x7f.1 included).
	if net.ParseIP(host) != nil || strings.Trim(last, "0123456789") == "" || strings.HasPrefix(last, "0x") {
		return ""
	}
	if utf8.RuneCountInString(last) == 2 && registrySecondLevels[second] {
		return ""
	}
	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return ""
	}
	return domain
}

// mapping returns a mapping node's values by key and its keys in order. bad is
// true when n is not a mapping or has a key that is not a plain scalar.
func mapping(n *yaml.Node) (fields map[string]*yaml.Node, keys []string, bad bool) {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, nil, true
	}
	fields = map[string]*yaml.Node{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if k.Kind != yaml.ScalarNode {
			return nil, nil, true
		}
		fields[k.Value] = n.Content[i+1]
		keys = append(keys, k.Value)
	}
	return fields, keys, false
}

// extraKeys are the keys not in allowed, sorted.
func extraKeys(keys, allowed []string) []string {
	var extra []string
	for _, k := range keys {
		known := false
		for _, a := range allowed {
			known = known || k == a
		}
		if !known {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	return extra
}

// str is a YAML string: a scalar that is not a number, a bool, null or an
// unquoted date. A list or a mapping is never one.
func str(n *yaml.Node) (string, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" {
		return "", false
	}
	return n.Value, true
}

func boolean(n *yaml.Node) (bool, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.ShortTag() != "!!bool" {
		return false, false
	}
	var b bool
	if n.Decode(&b) != nil {
		return false, false
	}
	return b, true
}

// wholeNumber is a YAML int. A bool, a float or a quoted number is not one, as
// on the web, where isinstance(hours, int) refuses all three.
func wholeNumber(n *yaml.Node) (int, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.ShortTag() != "!!int" {
		return 0, false
	}
	var v int64
	if n.Decode(&v) != nil {
		return 0, false
	}
	if v < -1<<31 || v > 1<<31-1 {
		return 0, false
	}
	return int(v), true
}

func oneOf(n *yaml.Node, set []string) (string, bool) {
	s, ok := str(n)
	if !ok {
		return "", false
	}
	for _, v := range set {
		if s == v {
			return s, true
		}
	}
	return "", false
}

// date is a quoted YYYY-MM-DD that names a real day. An unquoted date is a
// timestamp to YAML, and the web refuses it the same way.
func date(n *yaml.Node) (string, bool) {
	s, ok := str(n)
	if !ok || !isoDateShape.MatchString(s) {
		return "", false
	}
	if _, err := time.Parse("2006-01-02", s); err != nil {
		return "", false
	}
	return s, true
}

func httpsLink(n *yaml.Node) (string, bool) {
	s, ok := str(n)
	if !ok || !strings.HasPrefix(s, "https://") {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	return s, true
}

// plainText is the web's _plain_text: non-blank, no { or <, at most limit
// characters.
func plainText(n *yaml.Node, limit int) (string, bool) {
	s, ok := str(n)
	if !ok || strings.TrimSpace(s) == "" || strings.ContainsAny(s, "{<") || utf8.RuneCountInString(s) > limit {
		return "", false
	}
	return s, true
}
