package releasecheck

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"testing"
	"time"
)

const testDesktopAsset = `[{"name":"CashPilot-Desktop-darwin-arm64.zip"}]`

func TestParseAcceptsAPlainRelease(t *testing.T) {
	r, err := Parse([]byte(`{"tag_name":"v4.0.0","html_url":"https://github.com/GeiserX/CashPilot/releases/tag/v4.0.0","assets":` + testDesktopAsset + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Tag != "v4.0.0" || r.URL != "https://github.com/GeiserX/CashPilot/releases/tag/v4.0.0" {
		t.Fatalf("got %+v", r)
	}
}

func TestParseRefusesAnythingButAPublishedPlainTag(t *testing.T) {
	for _, body := range []string{
		`{"tag_name":"v2.4.0-rc1","assets":` + testDesktopAsset + `}`,
		`{"tag_name":"2.4.0","assets":` + testDesktopAsset + `}`,
		`{"tag_name":"v02.4.0","assets":` + testDesktopAsset + `}`,
		`{"tag_name":"v2.4","assets":` + testDesktopAsset + `}`,
		`{"tag_name":"v1234567890.0.0","assets":` + testDesktopAsset + `}`,
		`{"tag_name":"v2.4.0","draft":true,"assets":` + testDesktopAsset + `}`,
		`{"tag_name":"v2.4.0","prerelease":true,"assets":` + testDesktopAsset + `}`,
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
		"https://github.com/GeiserX/CashPilot/issues/1",
		"https://github.com/GeiserX/CashPilot-Desktop/releases/tag/v4.0.0",
		"https://github.com/GeiserX/CashPilot-evil/releases/",
		"javascript:alert(1)",
		`https://github.com/GeiserX/CashPilot/releases/x" onclick="y`,
		"",
	} {
		r, err := Parse([]byte(`{"tag_name":"v4.0.0","html_url":` + quote(link) + `,"assets":` + testDesktopAsset + `}`))
		if err != nil {
			t.Fatal(err)
		}
		if r.URL != "https://github.com/GeiserX/CashPilot/releases/tag/v4.0.0" {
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
		_, _ = w.Write([]byte(`{"tag_name":"v4.0.0","assets":` + testDesktopAsset + `}`))
	}))
	defer srv.Close()
	r, err := Fetch(context.Background(), srv.Client(), srv.URL+"/latest")
	if err != nil {
		t.Fatal(err)
	}
	if r.Tag != "v4.0.0" {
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

func TestFetchOfflineReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	client := srv.Client()
	addr := srv.URL
	srv.Close()
	if _, err := Fetch(context.Background(), client, addr); err == nil {
		t.Fatal("closed server read as a release")
	}
}

func TestFetchUpdateDetection(t *testing.T) {
	otherPlatformAsset := `[{"name":"CashPilot-Desktop-linux-amd64.tar.gz"}]`
	if runtime.GOOS == "linux" {
		otherPlatformAsset = `[{"name":"CashPilot-Desktop-darwin-arm64.zip"}]`
	}
	allPlatformAssets := `[` +
		`{"name":"CashPilot-Desktop-darwin-arm64.zip"},` +
		`{"name":"CashPilot-Desktop-darwin-amd64.zip"},` +
		`{"name":"CashPilot-Desktop-windows-amd64-setup.exe"},` +
		`{"name":"CashPilot-Desktop-windows-amd64.exe"},` +
		`{"name":"CashPilot-Desktop-linux-amd64.tar.gz"}` +
		`]`

	cases := []struct {
		name        string
		current     string
		status      int
		body        string
		wantErr     bool
		wantNoBuild bool
		wantUpdate  bool
		wantRelease Release
	}{
		{
			name:    "server-only v3.7.0 without desktop assets is unknown, not an update",
			current: "2.3.0",
			status:  http.StatusOK,
			body: `{"tag_name":"v3.7.0","html_url":"https://github.com/GeiserX/CashPilot/releases/tag/v3.7.0",` +
				`"assets":[{"name":"CashPilot-server-linux-amd64.tar.gz"},{"name":"SHA256SUMS"}]}`,
			wantNoBuild: true,
		},
		{
			name:        "server-only v3.7.0 with empty assets is unknown, not an update",
			current:     "2.3.0",
			status:      http.StatusOK,
			body:        `{"tag_name":"v3.7.0","html_url":"https://github.com/GeiserX/CashPilot/releases/tag/v3.7.0","assets":[]}`,
			wantNoBuild: true,
		},
		{
			name:       "v4.0.0 with desktop assets for all platforms detects update",
			current:    "2.3.0",
			status:     http.StatusOK,
			body:       `{"tag_name":"v4.0.0","html_url":"https://github.com/GeiserX/CashPilot/releases/tag/v4.0.0","assets":` + allPlatformAssets + `}`,
			wantUpdate: true,
			wantRelease: Release{
				Tag: "v4.0.0",
				URL: "https://github.com/GeiserX/CashPilot/releases/tag/v4.0.0",
			},
		},
		{
			name:       "v4.0.0 with desktop asset only for another platform opens release page",
			current:    "2.3.0",
			status:     http.StatusOK,
			body:       `{"tag_name":"v4.0.0","html_url":"https://github.com/GeiserX/CashPilot/releases/tag/v4.0.0","assets":` + otherPlatformAsset + `}`,
			wantUpdate: true,
			wantRelease: Release{
				Tag: "v4.0.0",
				URL: "https://github.com/GeiserX/CashPilot/releases/tag/v4.0.0",
			},
		},
		{
			name:       "same version with desktop assets reports no update",
			current:    "2.3.0",
			status:     http.StatusOK,
			body:       `{"tag_name":"v2.3.0","html_url":"https://github.com/GeiserX/CashPilot/releases/tag/v2.3.0","assets":` + allPlatformAssets + `}`,
			wantUpdate: false,
			wantRelease: Release{
				Tag: "v2.3.0",
				URL: "https://github.com/GeiserX/CashPilot/releases/tag/v2.3.0",
			},
		},
		{
			name:       "older version with desktop assets reports no update",
			current:    "2.3.0",
			status:     http.StatusOK,
			body:       `{"tag_name":"v2.2.0","html_url":"https://github.com/GeiserX/CashPilot/releases/tag/v2.2.0","assets":` + allPlatformAssets + `}`,
			wantUpdate: false,
			wantRelease: Release{
				Tag: "v2.2.0",
				URL: "https://github.com/GeiserX/CashPilot/releases/tag/v2.2.0",
			},
		},
		{
			name:    "http error returns error",
			current: "2.3.0",
			status:  http.StatusInternalServerError,
			wantErr: true,
		},
		{
			name:    "malformed json returns error",
			current: "2.3.0",
			status:  http.StatusOK,
			body:    `not json`,
			wantErr: true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.status)
				if c.body != "" {
					_, _ = w.Write([]byte(c.body))
				}
			}))
			defer srv.Close()

			got, err := Fetch(context.Background(), srv.Client(), srv.URL)
			if c.wantNoBuild {
				if !errors.Is(err, ErrNoDesktopBuild) {
					t.Fatalf("Fetch = %+v, %v; want ErrNoDesktopBuild", got, err)
				}
				return
			}
			if c.wantErr {
				if err == nil {
					t.Fatalf("Fetch = %+v, nil; want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Fetch error: %v", err)
			}
			if got != c.wantRelease {
				t.Errorf("Fetch = %+v; want %+v", got, c.wantRelease)
			}
			if newer := Newer(got.Tag, c.current); newer != c.wantUpdate {
				t.Errorf("Newer(%q, %q) = %v; want %v", got.Tag, c.current, newer, c.wantUpdate)
			}
		})
	}
}

type rewriteHostTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt rewriteHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	cloned.URL.Scheme = rt.target.Scheme
	cloned.URL.Host = rt.target.Host
	return rt.base.RoundTrip(cloned)
}

func TestFetchRequestsCashPilotLatestEndpoint(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_, _ = w.Write([]byte(`{"tag_name":"v4.0.0","html_url":"https://github.com/GeiserX/CashPilot/releases/tag/v4.0.0","assets":` + testDesktopAsset + `}`))
	}))
	defer srv.Close()

	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{
		Transport: rewriteHostTransport{target: target, base: srv.Client().Transport},
	}
	if _, err := Fetch(context.Background(), client, LatestURL); err != nil {
		t.Fatal(err)
	}
	const wantPath = "/repos/GeiserX/CashPilot/releases/latest"
	if gotPath != wantPath {
		t.Fatalf("request path = %q; want %q", gotPath, wantPath)
	}
}
