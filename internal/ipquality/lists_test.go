package ipquality

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/activity"
)

// testSpecs are the real list shapes with tiny minimums, served from base.
func testSpecs(base string) []Spec {
	return []Spec{
		{ID: "dc", URLs: []string{base + "/dc4.txt", base + "/dc6.txt"}, Kind: kindNets, parse: parseNet, MaxAge: day, MinRows: 2, Source: "dc_list"},
		{ID: "dc_asn", URLs: []string{base + "/dc_asn.txt"}, Kind: kindASNs, parse: parseASN, MaxAge: day, MinRows: 1, Source: "dc_list"},
		{ID: "vpn", URLs: []string{base + "/vpn.txt"}, Kind: kindNets, parse: parseNet, MaxAge: day, MinRows: 1, Source: "dc_list"},
		{ID: "vpn_asn", URLs: []string{base + "/vpn_asn.txt"}, Kind: kindASNs, parse: parseASN, MaxAge: day, MinRows: 1, Source: "dc_list"},
		{ID: "tor", URLs: []string{base + "/tor.txt"}, Kind: kindNets, parse: parseNet, MaxAge: 6 * time.Hour, MinRows: 1, Source: "tor_list"},
		{ID: "drop", URLs: []string{base + "/drop_v4.json"}, Kind: kindNets, parse: parseDropNet, MaxAge: day, MinRows: 1, Source: "drop_list"},
		{ID: "drop_asn", URLs: []string{base + "/asndrop.json"}, Kind: kindASNs, parse: parseDropASN, MaxAge: day, MinRows: 1, Source: "drop_list"},
		{ID: "ipsum", URLs: []string{base + "/ipsum.txt"}, Kind: kindNets, parse: parseNet, MaxAge: day, MinRows: 1, Source: "ipsum"},
	}
}

// Invented lists, in each real list's own format, with documentation addresses.
var bodies = map[string]string{
	"/dc4.txt":      "# datacenter ranges\n198.51.100.0/25\n198.51.100.128/25\n203.0.113.200/29 # a comment\n",
	"/dc6.txt":      "2001:db8:dc::/48\n",
	"/dc_asn.txt":   "AS64501 # Example Cloud\nAS64502\n",
	"/vpn.txt":      "192.0.2.80/28\n",
	"/vpn_asn.txt":  "AS64503\n",
	"/tor.txt":      "192.0.2.66\n192.0.2.67\n",
	"/drop_v4.json": `{"cidr":"203.0.113.96/31","sblid":"SBL000001","rir":"ripencc"}` + "\n" + `{"type":"metadata","timestamp":1765300000,"size":1,"records":1}` + "\n",
	"/asndrop.json": `{"asn":64504,"rir":"arin","domain":"example.invalid","cc":"US","asname":"EXAMPLE-BAD"}` + "\n" + `{"type":"metadata","timestamp":1765300000,"size":1,"records":1}` + "\n",
	"/ipsum.txt":    "# IPsum level 3\n203.0.113.98\n",
}

// listServer serves bodies over TLS and counts requests.
func listServer(t *testing.T, override map[string]http.HandlerFunc) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if h, ok := override[r.URL.Path]; ok {
			h(w, r)
			return
		}
		body, ok := bodies[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// fakeTable is an invented network table.
type fakeTable map[string]activity.ASRow

func (f fakeTable) ASRows(ips []string) map[string]activity.ASRow {
	out := map[string]activity.ASRow{}
	for _, ip := range ips {
		if row, ok := f[ip]; ok {
			out[ip] = row
		}
	}
	return out
}

func engine(t *testing.T, srv *httptest.Server) *Engine {
	t.Helper()
	return &Engine{Dir: t.TempDir(), Specs: testSpecs(srv.URL), Transport: srv.Client().Transport}
}

func TestRefreshBuildsEveryListAndScoresFromThem(t *testing.T) {
	srv, _ := listServer(t, nil)
	e := engine(t, srv)
	e.Geo = fakeTable{
		"203.0.113.7":    {ASN: 64500, Name: "EXAMPLE-BROADBAND", CC: "DE"},
		"198.51.100.9":   {ASN: 64500, Name: "EXAMPLE-BROADBAND", CC: "DE"},
		"203.0.113.50":   {ASN: 64501, Name: "Example Cloud", CC: "NL"},
		"203.0.113.60":   {ASN: 64503, Name: "EXAMPLE-VPN", CC: "SE"},
		"203.0.113.70":   {ASN: 64504, Name: "EXAMPLE-BAD", CC: "US"},
		"2001:db8:dc::5": {ASN: 64500, Name: "EXAMPLE-BROADBAND", CC: "DE"},
	}
	if got := e.Due(); len(got) != 8 {
		t.Fatalf("due before any download: %v", got)
	}
	rows, errs, err := e.Refresh(context.Background(), e.Due())
	if err != nil || len(errs) != 0 {
		t.Fatalf("refresh: %v %v", err, errs)
	}
	// The two /25s and the /29 collapse into two ranges, plus the IPv6 one.
	if rows["dc"] != 3 || rows["dc_asn"] != 2 || rows["tor"] != 1 || rows["drop"] != 1 || rows["drop_asn"] != 1 {
		t.Fatalf("rows %v", rows)
	}
	if due := e.Due(); len(due) != 0 {
		t.Fatalf("due right after a refresh: %v", due)
	}
	for _, st := range e.Status() {
		if !st.Present || st.Rows == nil || st.AgeSeconds == nil {
			t.Fatalf("status %+v", st)
		}
	}

	scores := e.Scores([]string{"203.0.113.7", "198.51.100.9", "203.0.113.50", "203.0.113.60", "203.0.113.70", "192.0.2.66", "192.0.2.81", "203.0.113.97", "203.0.113.98", "203.0.113.203", "2001:db8:dc::5", "10.0.0.1", "192.0.2.1"}, ModeLocal)
	want := map[string]struct {
		verdict string
		reasons string
	}{
		"203.0.113.7":    {"fair", "residential_asn"},
		"198.51.100.9":   {"poor", "hosting_list"},
		"203.0.113.50":   {"poor", "hosting_list"}, // its ASN is on the datacentre ASN list
		"203.0.113.60":   {"poor", "vpn"},
		"203.0.113.70":   {"poor", "residential_asn,drop_listed"},
		"192.0.2.66":     {"poor", "tor_exit"},
		"192.0.2.81":     {"poor", "vpn"},
		"203.0.113.97":   {"poor", "drop_listed"},
		"203.0.113.98":   {"poor", "ipsum_listed"},
		"203.0.113.203":  {"poor", "hosting_list"},
		"2001:db8:dc::5": {"poor", "hosting_list"},
		"10.0.0.1":       {"unknown", ""},
		"192.0.2.1":      {"unknown", "no_data"},
	}
	for ip, w := range want {
		got := scores[ip]
		if got.Verdict != w.verdict || strings.Join(got.Reasons, ",") != w.reasons {
			t.Errorf("%s: %s %v, want %s %s", ip, got.Verdict, got.Reasons, w.verdict, w.reasons)
		}
	}
	if scores["10.0.0.1"].State != "not_public" {
		t.Errorf("private address state %q", scores["10.0.0.1"].State)
	}
	if a := scores["203.0.113.7"].ASN; a == nil || a.Number != 64500 || a.Country != "DE" {
		t.Errorf("asn %+v", a)
	}
}

func TestLocalSignalsWithoutListsIsNotChecked(t *testing.T) {
	e := &Engine{Dir: t.TempDir(), Geo: fakeTable{"203.0.113.7": {ASN: 64500, Name: "EXAMPLE-BROADBAND", CC: "DE"}}}
	got := e.LocalSignals([]string{"203.0.113.7"})["203.0.113.7"]
	if got.ASN == nil || got.ASN.Number != 64500 {
		t.Fatalf("asn %+v", got.ASN)
	}
	if len(got.In) != len(Lists) {
		t.Fatalf("in %v", got.In)
	}
	for id, v := range got.In {
		if v != nil {
			t.Fatalf("%s is %v without a file; want nil (not checked)", id, *v)
		}
	}
	for _, st := range e.Status() {
		if st.Present || st.Rows != nil || st.AgeSeconds != nil {
			t.Fatalf("status %+v without a file", st)
		}
	}
	// No table either: nothing to go on.
	if s := (&Engine{Dir: t.TempDir()}).Scores([]string{"203.0.113.7"}, ModeLocal)["203.0.113.7"]; s.Verdict != "unknown" || s.Reasons[0] != "no_data" {
		t.Fatalf("score %+v", s)
	}
}

// Off reads nothing: no list file is opened, so a table that fails the test
// on any call proves it.
type failTable struct{ t *testing.T }

func (f failTable) ASRows([]string) map[string]activity.ASRow {
	f.t.Fatal("the table was read in off mode")
	return nil
}

func TestScoresOffReadsNothing(t *testing.T) {
	e := &Engine{Dir: t.TempDir(), Geo: failTable{t}}
	s := e.Scores([]string{"203.0.113.7", "10.0.0.1"}, ModeOff)
	if s["203.0.113.7"].State != "off" || s["10.0.0.1"].State != "off" {
		t.Fatalf("%+v", s)
	}
}

func TestRefreshRefusesARedirectToPlainHTTP(t *testing.T) {
	var plainHits atomic.Int64
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plainHits.Add(1)
		fmt.Fprint(w, bodies["/tor.txt"])
	}))
	defer plain.Close()
	srv, _ := listServer(t, map[string]http.HandlerFunc{
		"/tor.txt": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, plain.URL+"/tor.txt", http.StatusFound)
		},
	})
	e := engine(t, srv)
	_, errs, _ := e.Refresh(context.Background(), []string{"tor"})
	if !errors.Is(errs["tor"], errOffHTTPS) {
		t.Fatalf("err %v, want off-https refusal", errs["tor"])
	}
	if plainHits.Load() != 0 {
		t.Fatalf("the plain-http host was asked %d times; the redirect must be refused before sending", plainHits.Load())
	}
	if _, err := os.Stat(e.listPath("tor")); err == nil {
		t.Fatal("a refused download wrote a list")
	}
}

func TestRefreshFollowsAnHTTPSRedirect(t *testing.T) {
	srv, _ := listServer(t, map[string]http.HandlerFunc{
		"/moved.txt": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/tor.txt", http.StatusMovedPermanently)
		},
	})
	e := engine(t, srv)
	e.Specs[4].URLs = []string{srv.URL + "/moved.txt"}
	if rows, errs, _ := e.Refresh(context.Background(), []string{"tor"}); errs["tor"] != nil || rows["tor"] != 1 {
		t.Fatalf("rows %v errs %v", rows, errs)
	}
}

func TestRefreshRefusesAPlainHTTPURL(t *testing.T) {
	var hits atomic.Int64
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer plain.Close()
	e := &Engine{Dir: t.TempDir(), Specs: testSpecs(plain.URL)}
	_, errs, _ := e.Refresh(context.Background(), []string{"tor"})
	if !errors.Is(errs["tor"], errNotHTTPS) || hits.Load() != 0 {
		t.Fatalf("err %v hits %d", errs["tor"], hits.Load())
	}
}

func TestRefreshKeepsTheOldCopyWhenADownloadFails(t *testing.T) {
	bad := map[string]http.HandlerFunc{}
	srv, _ := listServer(t, bad)
	e := engine(t, srv)
	if _, errs, _ := e.Refresh(context.Background(), []string{"tor", "dc", "ipsum", "vpn_asn"}); len(errs) != 0 {
		t.Fatalf("first refresh: %v", errs)
	}
	big := strings.Repeat("192.0.2.1\n", maxListBytes/10+10)
	bad["/tor.txt"] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, big) }
	bad["/dc6.txt"] = func(w http.ResponseWriter, r *http.Request) { http.Error(w, "gone", http.StatusInternalServerError) }
	bad["/ipsum.txt"] = func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "203.0.113.98\n"+strings.Repeat("x", maxListLine+1)+"\n")
	}
	bad["/vpn_asn.txt"] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "AS0\nAS4294967296\n# none left\n") }
	_, errs, _ := e.Refresh(context.Background(), []string{"tor", "dc", "ipsum", "vpn_asn"})
	if !errors.Is(errs["tor"], errTooLarge) {
		t.Errorf("oversized body: %v", errs["tor"])
	}
	if errs["dc"] == nil || !strings.Contains(errs["dc"].Error(), "500") {
		t.Errorf("HTTP 500: %v", errs["dc"])
	}
	if !errors.Is(errs["ipsum"], errLongListRow) {
		t.Errorf("long line: %v", errs["ipsum"])
	}
	if errs["vpn_asn"] == nil || !strings.Contains(errs["vpn_asn"].Error(), "fewer than any real list") {
		t.Errorf("ASNs out of range leave too few rows: %v", errs["vpn_asn"])
	}
	// Each list still answers from its first copy.
	in := e.LocalSignals([]string{"192.0.2.66", "198.51.100.1", "203.0.113.98"})
	if !isTrue(in["192.0.2.66"].In["tor"]) || !isTrue(in["198.51.100.1"].In["dc"]) || !isTrue(in["203.0.113.98"].In["ipsum"]) {
		t.Fatalf("old copies lost: %+v", in)
	}
}

func TestBuildRefusesWhatNoRealListHolds(t *testing.T) {
	e := &Engine{Dir: t.TempDir()}
	spec := Spec{ID: "dc", Kind: kindNets, parse: parseNet, MinRows: 1}
	// 0.0.0.0/0 and the other too-short networks are bad lines: never stored.
	n, err := e.Build(spec, []string{"0.0.0.0/0\n10.0.0.0/7\n::/0\n2001::/15\n::/16\n::ffff:0:0/96\n198.51.100.0/24\n"})
	if err != nil || n != 1 {
		t.Fatalf("n %d err %v", n, err)
	}
	in := e.LocalSignals([]string{"203.0.113.7", "198.51.100.200", "2001:db8::1"})
	if isTrue(in["203.0.113.7"].In["dc"]) || isTrue(in["2001:db8::1"].In["dc"]) || !isTrue(in["198.51.100.200"].In["dc"]) {
		t.Fatalf("a refused line was stored: %+v", in)
	}

	// A list below its minimum keeps the old copy.
	spec.MinRows = 3
	if _, err := e.Build(spec, []string{"192.0.2.0/24\n"}); err == nil || !strings.Contains(err.Error(), "fewer than any real list") {
		t.Fatalf("below min rows: %v", err)
	}
	if in := e.LocalSignals([]string{"198.51.100.200"}); !isTrue(in["198.51.100.200"].In["dc"]) {
		t.Fatal("a refused build replaced the old copy")
	}
	if _, err := os.Stat(e.listPath("dc") + ".tmp"); err == nil {
		t.Fatal("a refused build left its temp file")
	}

	// More bad lines than any real list has.
	spec.MinRows = 1
	if _, err := e.Build(spec, []string{strings.Repeat("not an address\n", maxBadLines+1) + "192.0.2.0/24\n"}); err == nil || !strings.Contains(err.Error(), "too many lines") {
		t.Fatalf("too many bad lines: %v", err)
	}
}

func TestBuildASNs(t *testing.T) {
	e := &Engine{Dir: t.TempDir()}
	spec := Spec{ID: "dc_asn", Kind: kindASNs, parse: parseASN, MinRows: 2}
	n, err := e.Build(spec, []string{"AS64500 # one\nas64501\n64502\nAS0\nAS4294967296\nASX\n\n# comment\nAS64500\n"})
	if err != nil || n != 3 {
		t.Fatalf("n %d err %v", n, err)
	}
	e.Geo = fakeTable{"203.0.113.1": {ASN: 64501}, "203.0.113.2": {ASN: 4294967295}}
	in := e.LocalSignals([]string{"203.0.113.1", "203.0.113.2", "203.0.113.3"})
	if !isTrue(in["203.0.113.1"].In["dc_asn"]) || isTrue(in["203.0.113.2"].In["dc_asn"]) {
		t.Fatalf("%+v", in)
	}
	// No ASN row: the ASN list cannot hold it, which is a "no", not "not checked".
	if v := in["203.0.113.3"].In["dc_asn"]; v == nil || *v {
		t.Fatalf("no ASN row: %v", v)
	}
}

func TestParsers(t *testing.T) {
	for _, tc := range []struct {
		parse func(string) (string, error)
		line  string
		item  string
		bad   bool
	}{
		{parseNet, "  198.51.100.0/24 # x ", "198.51.100.0/24", false},
		{parseNet, "# only a comment", "", false},
		{parseASN, "AS64500 # Example", "64500", false},
		{parseASN, "as64500", "64500", false},
		{parseASN, "64500", "64500", false},
		{parseASN, "ASX", "", true},
		{parseASN, "AS", "", true},
		{parseASN, "", "", false},
		{parseDropNet, `{"cidr":"192.0.2.0/24","sblid":"SBL1"}`, "192.0.2.0/24", false},
		{parseDropNet, `{"type":"metadata","records":1}`, "", false},
		{parseDropNet, "garbage", "garbage", false}, // counted bad by the network parse
		{parseDropASN, `{"asn":64500,"cc":"US"}`, "64500", false},
		{parseDropASN, `{"type":"metadata"}`, "", false},
		{parseDropASN, `{"asn": 64500 }`, "64500", false},
		{parseDropASN, `{"asn":"64500"}`, `"64500"`, false}, // refused by rows()
		{parseDropASN, "garbage", "", true},
	} {
		item, err := tc.parse(tc.line)
		if item != tc.item || (err != nil) != tc.bad {
			t.Errorf("%q: %q %v, want %q bad=%v", tc.line, item, err, tc.item, tc.bad)
		}
	}
}

func TestCollapse(t *testing.T) {
	e := &Engine{Dir: t.TempDir()}
	spec := Spec{ID: "ipsum", Kind: kindNets, parse: parseNet, MinRows: 1}
	// Overlapping, nested, adjacent and duplicate networks, out of order.
	n, err := e.Build(spec, []string{"192.0.2.10\n192.0.2.0/24\n198.51.100.0/25\n198.51.100.128/25\n192.0.2.10\n203.0.113.5\n203.0.113.4\n2001:db8:1::/48\n2001:db8:1:2::/64\n"})
	if err != nil {
		t.Fatal(err)
	}
	// 192.0.2.0/24, 198.51.100.0/24, 203.0.113.4-5 and 2001:db8:1::/48.
	if n != 4 {
		t.Fatalf("n %d", n)
	}
	in := e.LocalSignals([]string{"192.0.2.255", "198.51.100.200", "203.0.113.6", "2001:db8:1::9", "2001:db8:ffff::1"})
	if !isTrue(in["192.0.2.255"].In["ipsum"]) || !isTrue(in["198.51.100.200"].In["ipsum"]) || isTrue(in["203.0.113.6"].In["ipsum"]) || !isTrue(in["2001:db8:1::9"].In["ipsum"]) || isTrue(in["2001:db8:ffff::1"].In["ipsum"]) {
		t.Fatalf("%+v", in)
	}
}

func TestRefreshOneAtATime(t *testing.T) {
	e := &Engine{Dir: t.TempDir()}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, _, err := e.Refresh(context.Background(), []string{"tor"}); !errors.Is(err, ErrBusy) {
		t.Fatalf("err %v", err)
	}
}

func TestDueFollowsEachListsAge(t *testing.T) {
	srv, _ := listServer(t, nil)
	e := engine(t, srv)
	if _, errs, _ := e.Refresh(context.Background(), e.Due()); len(errs) != 0 {
		t.Fatal(errs)
	}
	now := time.Now()
	e.Now = func() time.Time { return now.Add(7 * time.Hour) }
	if got := strings.Join(e.Due(), ","); got != "tor" {
		t.Fatalf("after 7 hours: %s", got)
	}
	e.Now = func() time.Time { return now.Add(25 * time.Hour) }
	if got := len(e.Due()); got != 8 {
		t.Fatalf("after 25 hours: %d due", got)
	}
}

// The real list specs: https only, and the server's URLs and periods.
func TestRealListsMatchTheServer(t *testing.T) {
	want := map[string]struct {
		urls    string
		age     time.Duration
		minRows int
	}{
		"dc":       {x4b + "/output/datacenter/ipv4.txt " + x4b + "/output/datacenter/ipv6.txt", day, 1000},
		"dc_asn":   {x4b + "/input/datacenter/ASN.txt", day, 100},
		"vpn":      {x4b + "/output/vpn/ipv4.txt " + x4b + "/output/vpn/ipv6.txt", day, 100},
		"vpn_asn":  {x4b + "/input/vpn/ASN.txt", day, 5},
		"tor":      {"https://check.torproject.org/torbulkexitlist", 6 * time.Hour, 100},
		"drop":     {"https://www.spamhaus.org/drop/drop_v4.json https://www.spamhaus.org/drop/drop_v6.json", day, 100},
		"drop_asn": {"https://www.spamhaus.org/drop/asndrop.json", day, 50},
		"ipsum":    {"https://raw.githubusercontent.com/stamparm/ipsum/master/levels/3.txt", day, 100},
	}
	if len(Lists) != len(want) {
		t.Fatalf("%d lists", len(Lists))
	}
	for _, s := range Lists {
		w := want[s.ID]
		if strings.Join(s.URLs, " ") != w.urls || s.MaxAge != w.age || s.MinRows != w.minRows {
			t.Errorf("%s: %v %v %d", s.ID, s.URLs, s.MaxAge, s.MinRows)
		}
		for _, u := range s.URLs {
			if !strings.HasPrefix(u, "https://") {
				t.Errorf("%s: %s is not https", s.ID, u)
			}
		}
	}
	if filepath.Base((&Engine{Dir: "x"}).listPath("dc")) != "ipq-dc.sqlite" {
		t.Fatal("list file name")
	}
}

// An ASN-DROP line whose "asn" is anything but a JSON integer in 1..4294967295
// is a bad line, as the server counts it, so a feed that turns its numbers into
// strings or fractions fails on the bad-line cap, not on a silent empty list.
func TestDropASNCountsEveryValueThatIsNotAnASNAsBad(t *testing.T) {
	e := &Engine{Dir: t.TempDir()}
	spec := Spec{ID: "drop_asn", Kind: kindASNs, parse: parseDropASN, MinRows: 1}
	n, err := e.Build(spec, []string{`{"asn":64500,"cc":"US"}` + "\n" + `{"type":"metadata","records":1}` + "\n"})
	if err != nil || n != 1 {
		t.Fatalf("n %d err %v", n, err)
	}
	for _, v := range []string{`-1`, `0`, `4294967296`, `"64500"`, `64500.0`, `1e3`, `null`, `true`, `99999999999999999999`} {
		lines := strings.Repeat(`{"asn":`+v+"}\n", maxBadLines+1) + `{"asn":64501}` + "\n"
		if _, err := e.Build(spec, []string{lines}); err == nil || !strings.Contains(err.Error(), "too many lines") {
			t.Errorf("asn %s: %v, want too many bad lines", v, err)
		}
	}
	// Up to the cap, the bad lines are dropped and the good ones kept.
	n, err = e.Build(spec, []string{`{"asn":"64500"}` + "\n" + `{"asn":64500.5}` + "\n" + `{"asn":64502}` + "\n"})
	if err != nil || n != 1 {
		t.Fatalf("n %d err %v", n, err)
	}
}
