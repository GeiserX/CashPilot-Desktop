package releasecheck

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseAcceptsAPlainRelease(t *testing.T) {
	r, err := Parse([]byte(`{"tag_name":"v2.4.0","html_url":"https://github.com/GeiserX/CashPilot-Desktop/releases/tag/v2.4.0"}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Tag != "v2.4.0" || r.URL != "https://github.com/GeiserX/CashPilot-Desktop/releases/tag/v2.4.0" {
		t.Fatalf("got %+v", r)
	}
}

func TestParseRefusesAnythingButAPublishedPlainTag(t *testing.T) {
	for _, body := range []string{
		`{"tag_name":"v2.4.0-rc1"}`,
		`{"tag_name":"2.4.0"}`,
		`{"tag_name":"v02.4.0"}`,
		`{"tag_name":"v2.4"}`,
		`{"tag_name":"v1234567890.0.0"}`,
		`{"tag_name":"v2.4.0","draft":true}`,
		`{"tag_name":"v2.4.0","prerelease":true}`,
		`{"tag_name":123}`,
		`not json`,
	} {
		if r, err := Parse([]byte(body)); err == nil {
			t.Errorf("Parse(%s) = %+v; want an error", body, r)
		}
	}
}

func TestParseNeverKeepsALinkOutsideTheReleases(t *testing.T) {
	for _, link := range []string{
		"https://evil.example/releases/",
		"https://github.com/GeiserX/CashPilot-Desktop/issues/1",
		"https://github.com/GeiserX/CashPilot-Desktop-evil/releases/",
		"javascript:alert(1)",
		`https://github.com/GeiserX/CashPilot-Desktop/releases/x" onclick="y`,
		"",
	} {
		r, err := Parse([]byte(`{"tag_name":"v2.4.0","html_url":` + quote(link) + `}`))
		if err != nil {
			t.Fatal(err)
		}
		if r.URL != "https://github.com/GeiserX/CashPilot-Desktop/releases/tag/v2.4.0" {
			t.Errorf("html_url %q kept as %q", link, r.URL)
		}
	}
}

func quote(s string) string {
	out := []byte{'"'}
	for _, c := range []byte(s) {
		if c == '"' || c == '\\' {
			out = append(out, '\\')
		}
		out = append(out, c)
	}
	return string(append(out, '"'))
}

func TestNewer(t *testing.T) {
	cases := []struct {
		latest, current string
		want            bool
	}{
		{"v2.10.0", "2.9.0", true},
		{"v2.4.0", "2.3.0", true},
		{"v3.0.0", "2.99.99", true},
		{"v2.3.1", "2.3.0", true},
		{"v2.3.0", "2.3.0", false},
		{"v2.3.0", "2.4.0", false},
		{"v2.4.0", "", false},
		{"v2.4.0", "dev", false},
		{"", "2.3.0", false},
		{"v2.4.0-rc1", "2.3.0", false},
	}
	for _, c := range cases {
		if got := Newer(c.latest, c.current); got != c.want {
			t.Errorf("Newer(%q, %q) = %v; want %v", c.latest, c.current, got, c.want)
		}
	}
}

func TestDue(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	stamp := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	cases := []struct {
		last string
		want bool
	}{
		{"", true},
		{"garbage", true},
		{stamp(-23*time.Hour - 59*time.Minute), false},
		{stamp(-24 * time.Hour), true},
		{stamp(-48 * time.Hour), true},
		{stamp(time.Hour), true},
		{stamp(0), false},
	}
	for _, c := range cases {
		if got := Due(c.last, now); got != c.want {
			t.Errorf("Due(%q) = %v; want %v", c.last, got, c.want)
		}
	}
}

func TestFetchSendsOnlyTheTwoHeaders(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(context.Background())
		_, _ = w.Write([]byte(`{"tag_name":"v2.4.0"}`))
	}))
	defer srv.Close()
	r, err := Fetch(context.Background(), srv.Client(), srv.URL+"/latest")
	if err != nil {
		t.Fatal(err)
	}
	if r.Tag != "v2.4.0" {
		t.Fatalf("got %+v", r)
	}
	if got.Header.Get("User-Agent") != "CashPilotClub-Desktop" {
		t.Errorf("User-Agent %q", got.Header.Get("User-Agent"))
	}
	for name := range got.Header {
		switch name {
		case "User-Agent", "Accept", "Accept-Encoding":
		default:
			t.Errorf("unexpected header %s: %q", name, got.Header.Get(name))
		}
	}
	if got.URL.RawQuery != "" || got.ContentLength > 0 || got.Method != http.MethodGet {
		t.Errorf("request %s %s carried a query or body", got.Method, got.URL)
	}
}

func TestFetchTreatsAnyOtherStatusAsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	if _, err := Fetch(context.Background(), srv.Client(), srv.URL); err == nil {
		t.Fatal("a 403 read as a release")
	}
}
