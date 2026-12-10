package catalog

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func dailyRewardFixture(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "daily_reward.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func loadOne(t *testing.T, service string, extra fstest.MapFS) Service {
	t.Helper()
	fsys := fstest.MapFS{"services/bandwidth/demo-reward.yml": {Data: []byte(service)}}
	for k, v := range extra {
		fsys[k] = v
	}
	cat, err := LoadEmbedded(fsys)
	if err != nil {
		t.Fatalf("LoadEmbedded: %v", err)
	}
	svc, ok := cat.Get("demo-reward")
	if !ok {
		t.Fatal("the service did not load")
	}
	return svc
}

func TestDailyRewardDecodes(t *testing.T) {
	svc := loadOne(t, dailyRewardFixture(t), nil)
	d := svc.DailyReward
	if d == nil {
		t.Fatal("the daily_reward block was dropped")
	}
	if !d.Exists || d.Window != "day" || d.Claim != "dashboard" || d.Hours != 0 ||
		d.URL != "https://dashboard.demo-reward.com/" || d.Checked != "2026-12-09" ||
		!strings.HasPrefix(d.What, "Lucky Pot:") || !strings.HasPrefix(d.How, "Open the Demo Reward") ||
		d.Source != "https://support.demo-reward.com/lucky-pot" {
		t.Errorf("daily_reward decoded as %+v", *d)
	}
	a := d.AutoClaim
	if a == nil || a.Verdict != "forbidden" || a.Source != "https://www.demo-reward.com/terms-of-use/" ||
		!strings.HasPrefix(a.Clause, "access your account") || a.Checked != "2026-12-09" {
		t.Errorf("auto_claim decoded as %+v", a)
	}

	// What the frontend gets: the reward, and never the terms verdict, since
	// Desktop never claims.
	raw, err := json.Marshal(svc)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		DailyReward map[string]any `json:"dailyReward"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.DailyReward["window"] != "day" || out.DailyReward["url"] != "https://dashboard.demo-reward.com/" ||
		out.DailyReward["site"] != "demo-reward.com" {
		t.Errorf("dailyReward in JSON = %v", out.DailyReward)
	}
	for _, key := range []string{"autoClaim", "auto_claim", "problem"} {
		if _, ok := out.DailyReward[key]; ok {
			t.Errorf("dailyReward in JSON carries %s: %v", key, out.DailyReward)
		}
	}
}

func TestDailyRewardRollingAndNone(t *testing.T) {
	rolling := strings.Replace(dailyRewardFixture(t), "  window: day\n", "  window: rolling\n  hours: 8\n", 1)
	rolling = strings.Replace(rolling, "  claim: dashboard\n  url: https://dashboard.demo-reward.com/\n", "  claim: app\n", 1)
	d := loadOne(t, rolling, nil).DailyReward
	if d == nil || d.Window != "rolling" || d.Hours != 8 || d.Claim != "app" || d.URL != "" {
		t.Errorf("a rolling app reward decoded as %+v", d)
	}

	none := strings.SplitN(dailyRewardFixture(t), "daily_reward:", 2)[0] + "daily_reward:\n  exists: false\n  checked: \"2026-12-09\"\n"
	d = loadOne(t, none, nil).DailyReward
	if d == nil || d.Exists || d.Checked != "2026-12-09" || d.What != "" {
		t.Errorf("exists: false decoded as %+v", d)
	}

	absent := strings.SplitN(dailyRewardFixture(t), "daily_reward:", 2)[0]
	if d := loadOne(t, absent, nil).DailyReward; d != nil {
		t.Errorf("no block must stay nil (nobody checked), got %+v", d)
	}
}

// A block the web loader rejects is dropped with a log line, and the service
// still loads. Wrong types never fail the catalog, a list included.
func TestABadDailyRewardIsDroppedAndTheServiceLoads(t *testing.T) {
	cases := []struct {
		name, old, new, logs string
	}{
		{"window as a list", "  window: day\n", "  window: [day, month]\n", "window must be one of"},
		{"window as a mapping", "  window: day\n", "  window: {every: day}\n", "window must be one of"},
		{"claim as a list", "  claim: dashboard\n", "  claim:\n    - dashboard\n", "claim must be one of"},
		{"verdict as a list", "    verdict: forbidden\n", "    verdict: [forbidden]\n", "auto_claim.verdict must be one of"},
		{"unknown verdict", "    verdict: forbidden\n", "    verdict: maybe\n", "auto_claim.verdict must be one of"},
		{"what as a list", "  what: \"Lucky Pot: a random credit prize once a day, on a day you shared at least 1 MB.\"\n", "  what: [a, b]\n", "what must be plain text"},
		{"url off the domain", "  url: https://dashboard.demo-reward.com/\n", "  url: https://demo-reward-claim.com/\n", "url must be https on the domain"},
		{"url over http", "  url: https://dashboard.demo-reward.com/\n", "  url: http://dashboard.demo-reward.com/\n", "url must be https on the domain"},
		{"url as a list", "  url: https://dashboard.demo-reward.com/\n", "  url: [https://dashboard.demo-reward.com/]\n", "url must be https on the domain"},
		{"url missing for a dashboard claim", "  url: https://dashboard.demo-reward.com/\n", "", "url is required"},
		{"exists as a word", "  exists: true\n", "  exists: \"true\"\n", "exists must be true or false"},
		{"unknown key", "  window: day\n", "  window: day\n  streak: 7\n", "does not take streak"},
		{"hours on a day window", "  window: day\n", "  window: day\n  hours: 24\n", "hours goes only with window: rolling"},
		{"rolling with no hours", "  window: day\n", "  window: rolling\n", "hours must be a whole number"},
		{"rolling past a month", "  window: day\n", "  window: rolling\n  hours: 745\n", "hours must be a whole number"},
		{"rolling with hours as text", "  window: day\n", "  window: rolling\n  hours: \"8\"\n", "hours must be a whole number"},
		{"unquoted checked date", "  checked: \"2026-12-09\"\n  auto_claim:", "  checked: 2026-12-09\n  auto_claim:", "checked must be a quoted"},
		{"markup in how", "  how: \"Open the Demo Reward dashboard and press Open Lucky Pot.\"\n", "  how: \"<b>Open</b> it\"\n", "how must be plain text"},
		{"forbidden with no clause", "    clause: \"access your account using any method not established in this Agreement\"\n", "", "clause is required"},
		{"auto_claim renamed", "  auto_claim:\n", "  auto_claim_x:\n", "does not take auto_claim_x"},
		{"no auto_claim", "  auto_claim:\n    verdict: forbidden\n    source: https://www.demo-reward.com/terms-of-use/\n    clause: \"access your account using any method not established in this Agreement\"\n    checked: \"2026-12-09\"\n", "", "auto_claim is required"},
		{"auto_claim as a word", "  auto_claim:\n    verdict: forbidden\n    source: https://www.demo-reward.com/terms-of-use/\n    clause: \"access your account using any method not established in this Agreement\"\n    checked: \"2026-12-09\"\n", "  auto_claim: forbidden\n", "auto_claim must be a mapping"},
		{"block as a list", "daily_reward:\n  exists: true\n", "daily_reward:\n  - exists: true\nignored:\n  exists: true\n", "must be a mapping"},
		{"auto_claim extra key", "    verdict: forbidden\n", "    verdict: forbidden\n    bot: allowed\n", "auto_claim does not take bot"},
		{"auto_claim source over http", "    source: https://www.demo-reward.com/terms-of-use/\n", "    source: http://www.demo-reward.com/terms-of-use/\n", "auto_claim.source must be an https link"},
		{"auto_claim checked unquoted", "    checked: \"2026-12-09\"\n", "    checked: 2026-12-09\n", "auto_claim.checked must be"},
		{"clause with markup", "    clause: \"access your account using any method not established in this Agreement\"\n", "    clause: \"<b>no</b>\"\n", "clause must be the quoted text"},
		{"clause too long", "    clause: \"access your account using any method not established in this Agreement\"\n", "    clause: \"" + strings.Repeat("a", 401) + "\"\n", "clause must be the quoted text"},
		{"source over http", "  source: https://support.demo-reward.com/lucky-pot\n", "  source: http://support.demo-reward.com/lucky-pot\n", "daily_reward.source must be an https link"},
		{"what too long", "  what: \"Lucky Pot: a random credit prize once a day, on a day you shared at least 1 MB.\"\n", "  what: \"" + strings.Repeat("a", 161) + "\"\n", "what must be plain text"},
		{"a key that is not a word", "  window: day\n", "  window: day\n  ? [a, b]\n  : x\n", "must be a mapping"},
		{"exists false with what", "  exists: true\n", "  exists: false\n", "takes only checked and source"},
	}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			buf.Reset()
			src := dailyRewardFixture(t)
			if !strings.Contains(src, c.old) {
				t.Fatalf("the fixture has no %q", c.old)
			}
			src = strings.Replace(src, c.old, c.new, 1)
			// "block as a list" leaves an unknown top-level key the loader ignores.
			svc := loadOne(t, src, nil)
			if svc.DailyReward != nil {
				t.Errorf("the bad block was kept: %+v", *svc.DailyReward)
			}
			if !strings.Contains(buf.String(), "dropped the daily_reward block") || !strings.Contains(buf.String(), c.logs) {
				t.Errorf("the log does not say why: %q", buf.String())
			}
		})
	}
}

// allowed and unknown need no clause, and a null clause is no clause: the web
// keeps all three, and four of the seven real blocks look like this.
func TestAVerdictWithNoClauseIsKept(t *testing.T) {
	clause := "    clause: \"access your account using any method not established in this Agreement\"\n"
	for _, c := range []struct{ verdict, clause string }{
		{"allowed", ""},
		{"unknown", ""},
		{"unknown", "    clause: ~\n"},
		{"allowed", "    clause: null\n"},
	} {
		src := strings.Replace(dailyRewardFixture(t), "    verdict: forbidden\n", "    verdict: "+c.verdict+"\n", 1)
		src = strings.Replace(src, clause, c.clause, 1)
		d := loadOne(t, src, nil).DailyReward
		if d == nil || d.AutoClaim == nil || d.AutoClaim.Verdict != c.verdict || d.AutoClaim.Clause != "" {
			t.Errorf("verdict %s with clause %q decoded as %+v", c.verdict, c.clause, d)
		}
	}
}

func TestRegistrableDomainRefusesARegistrySuffix(t *testing.T) {
	for raw, want := range map[string]string{
		"https://dashboard.Demo-Reward.com./x": "demo-reward.com",
		"https://acme.co.uk/claim":             "",
		"https://evil.co.uk/claim":             "",
		"https://acme.com.br/":                 "",
		"https://acme.io":                      "acme.io",
		"http://acme.io":                       "",
		"https://localhost/":                   "",
		"https://[acme.io":                     "",
		"https://1.2.3.4/":                     "",
		"https://5.6.3.4/":                     "",
		"https://[2001:db8::1]/":               "",
		"https://0x7f.1/":                      "",
		"https://tenant.github.io/":            "tenant.github.io",
		"https://a.tenant.github.io/":          "tenant.github.io",
		"https://github.io/":                   "",
	} {
		if got := RegistrableDomain(raw); got != want {
			t.Errorf("RegistrableDomain(%q) = %q, want %q", raw, got, want)
		}
	}
	// Another tenant of a shared host, and another IP address that shares its
	// last two numbers, are not the provider.
	for _, c := range []struct{ site, claim string }{
		{"https://tenant.github.io", "https://other.github.io/claim"},
		{"https://1.2.3.4", "https://5.6.3.4/claim"},
	} {
		src := strings.Replace(dailyRewardFixture(t), "website: https://www.demo-reward.com", "website: "+c.site, 1)
		src = strings.Replace(src, "  signup_url: https://join.demo-reward.com/r/CODE\n", "  signup_url: "+c.site+"/r/CODE\n", 1)
		src = strings.Replace(src, "  dashboard_url: https://dashboard.demo-reward.com/\n", "  dashboard_url: "+c.site+"/\n", 1)
		src = strings.Replace(src, "  url: https://dashboard.demo-reward.com/\n", "  url: "+c.claim+"\n", 1)
		if d := loadOne(t, src, nil).DailyReward; d != nil {
			t.Errorf("a claim link at %s was kept for %s: %+v", c.claim, c.site, *d)
		}
	}
	tenant := strings.ReplaceAll(dailyRewardFixture(t), "demo-reward.com", "demo-reward.github.io")
	tenant = strings.Replace(tenant, "https://dashboard.demo-reward.github.io/\n  source", "https://claim.demo-reward.github.io/\n  source", 1)
	if d := loadOne(t, tenant, nil).DailyReward; d == nil || d.Site != "demo-reward.github.io" {
		t.Errorf("the provider's own tenant was not kept with its site: %+v", d)
	}

	// A co.uk provider's claim link is refused rather than matched against
	// every other co.uk site.
	src := strings.ReplaceAll(dailyRewardFixture(t), "demo-reward.com", "demo-reward.co.uk")
	if d := loadOne(t, src, nil).DailyReward; d != nil {
		t.Errorf("a claim link under co.uk was kept: %+v", *d)
	}
}

// what and how are translated like the rest of the catalog text; the
// auto-claim clause is a quote and stays as written even if a file has one.
func TestDailyRewardIsTranslatedButTheClauseIsNot(t *testing.T) {
	src := dailyRewardFixture(t)
	what := "Lucky Pot: a random credit prize once a day, on a day you shared at least 1 MB."
	how := "Open the Demo Reward dashboard and press Open Lucky Pot."
	clause := "access your account using any method not established in this Agreement"
	h := sourceHash
	extra := fstest.MapFS{
		"services/_i18n/en.yml": {Data: []byte(`demo-reward.daily_reward.what: "` + what + `"
demo-reward.daily_reward.how: "` + how + `"
demo-reward.daily_reward.auto_claim.clause: "` + clause + `"
`)},
		"services/_i18n/es.yml": {Data: []byte(`demo-reward.daily_reward.what: {text: "Lucky Pot: un premio diario.", source: "` + h(what) + `"}
demo-reward.daily_reward.how: {text: "Abre el panel y pulsa Open Lucky Pot.", source: "` + h(how) + `"}
demo-reward.daily_reward.auto_claim.clause: {text: "acceder a tu cuenta", source: "` + h(clause) + `"}
`)},
	}
	fsys := fstest.MapFS{"services/bandwidth/demo-reward.yml": {Data: []byte(src)}}
	for k, v := range extra {
		fsys[k] = v
	}
	cat, err := LoadEmbedded(fsys)
	if err != nil {
		t.Fatal(err)
	}
	english, _ := cat.Get("demo-reward")
	es := cat.LocalizedOne(english, "es")
	if es.DailyReward.What != "Lucky Pot: un premio diario." || es.DailyReward.How != "Abre el panel y pulsa Open Lucky Pot." {
		t.Errorf("daily_reward was not translated: %+v", *es.DailyReward)
	}
	if es.DailyReward.AutoClaim.Clause != clause {
		t.Errorf("the clause was translated: %q", es.DailyReward.AutoClaim.Clause)
	}
	again, _ := cat.Get("demo-reward")
	for _, s := range []Service{english, again} {
		if s.DailyReward.What != what || s.DailyReward.How != how {
			t.Fatalf("Localized changed the English entry: %+v", *s.DailyReward)
		}
	}
}

// Once a sync brings the blocks in, they decode as the web declares them. Until
// then this checks nothing about them and says so.
func TestEveryVendoredDailyRewardIsKept(t *testing.T) {
	cat := realCatalog(t)
	var raw int
	for _, svc := range cat.List() {
		src, err := os.ReadFile(filepath.Join("..", "..", svc.SourcePath))
		if err != nil {
			src, err = os.ReadFile(svc.SourcePath)
		}
		if err != nil || !bytes.Contains(src, []byte("\ndaily_reward:")) {
			continue
		}
		raw++
		if svc.DailyReward == nil {
			t.Errorf("%s: its daily_reward block was dropped at load", svc.Slug)
		}
	}
	if raw == 0 {
		t.Log("the vendored catalog has no daily_reward block yet; testdata/daily_reward.yml covers the loader")
	}
}
