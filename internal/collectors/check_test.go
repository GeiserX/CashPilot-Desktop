package collectors

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// fullForm fills every key a checkable collector reads, so a check gets as far
// as the network.
var fullForm = map[string]string{
	"BITPING_EMAIL": "a@example.com", "BITPING_PASSWORD": "hunter2-secret",
	"GRASS_ACCESS_TOKEN": "grass-secret",
	"HONEYGAIN_EMAIL":    "a@example.com", "HONEYGAIN_PASSWORD": "hunter2-secret",
	"IDLEPAY_EMAIL": "a@example.com", "IDLEPAY_PASSWORD": "hunter2-secret",
	"API_KEY": "proxyrack-secret", "UUID": "device-uuid",
	"TRAFFMONETIZER_TOKEN": "traff-secret",
	"VAST_API_KEY":         "vast-secret",
}

// fixedTransport answers every request with one status and body, or with a
// transport error, and counts the requests.
type fixedTransport struct {
	mu     sync.Mutex
	status int
	body   string
	fail   error
	calls  int
	urls   []string
}

func (f *fixedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.urls = append(f.urls, req.Method+" "+req.URL.String())
	if f.fail != nil {
		return nil, f.fail
	}
	return &http.Response{StatusCode: f.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(f.body)), Request: req}, nil
}

func checkRegistry(rt http.RoundTripper) *Registry {
	return &Registry{http: &http.Client{Transport: rt}}
}

func TestCheckOutcomesByStatus(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		fail   error
		want   string
	}{
		{"401", http.StatusUnauthorized, `{"error":"bad password hunter2-secret"}`, nil, CheckRejected},
		{"403", http.StatusForbidden, `{}`, nil, CheckRejected},
		{"429", http.StatusTooManyRequests, `{}`, nil, CheckProviderBusy},
		{"503", http.StatusServiceUnavailable, `{}`, nil, CheckProviderDown},
		{"transport", 0, "", errors.New("dial tcp: lookup host?key=vast-secret"), CheckUnreachable},
		{"404", http.StatusNotFound, `{}`, nil, CheckUnexpected},
	}
	for _, slug := range CheckSlugs() {
		for _, c := range cases {
			rt := &fixedTransport{status: c.status, body: c.body, fail: c.fail}
			got := checkRegistry(rt).CheckCredentials(context.Background(), slug, fullForm)
			if got.Outcome != c.want {
				t.Errorf("%s %s: outcome %q, want %q", slug, c.name, got.Outcome, c.want)
			}
		}
	}
}

func TestCheckMakesOneAttemptOnABusyProvider(t *testing.T) {
	for _, slug := range CheckSlugs() {
		for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway} {
			rt := &fixedTransport{status: status, body: `{}`}
			checkRegistry(rt).CheckCredentials(context.Background(), slug, fullForm)
			if rt.calls != 1 {
				t.Errorf("%s on %d: %d requests, want 1", slug, status, rt.calls)
			}
		}
	}
}

func TestCheckWithAnEmptyFormAsksNothing(t *testing.T) {
	for _, slug := range CheckSlugs() {
		rt := &fixedTransport{status: http.StatusOK, body: `{}`}
		got := checkRegistry(rt).CheckCredentials(context.Background(), slug, map[string]string{})
		if got.Outcome != CheckMissing || rt.calls != 0 {
			t.Errorf("%s: outcome %q after %d requests; want missing after 0", slug, got.Outcome, rt.calls)
		}
	}
}

func TestCheckAcceptsAGoodLoginThroughTheCollectorsOwnRequests(t *testing.T) {
	stub := &stubTransport{routes: map[string]stubResponse{
		"POST https://dashboard.honeygain.com/api/v1/users/tokens":  {body: `{"data":{"access_token":"t"}}`},
		"GET https://dashboard.honeygain.com/api/v1/users/balances": {body: `{"data":{"payout":{"usd_cents":123}}}`},
	}}
	got := checkRegistry(stub).CheckCredentials(context.Background(), "honeygain", fullForm)
	if got.Outcome != CheckOK {
		t.Fatalf("outcome %q, want ok", got.Outcome)
	}
	// A 200 without a token is a step the check cannot finish (2FA, captcha), never "refused".
	stub.routes["POST https://dashboard.honeygain.com/api/v1/users/tokens"] = stubResponse{body: `{"data":{}}`}
	if got := checkRegistry(stub).CheckCredentials(context.Background(), "honeygain", fullForm); got.Outcome != CheckUnexpected {
		t.Fatalf("200 without a token: outcome %q, want unexpected", got.Outcome)
	}
}

func TestCheckNeverTellsTheProvidersDeviceCheck(t *testing.T) {
	// The collector would also ask ProxyRack about the device and record the
	// answer; the check reads the balance and nothing else.
	rt := &fixedTransport{status: http.StatusOK, body: `{"data":{"balance":"$1.00"}}`}
	got := checkRegistry(rt).CheckCredentials(context.Background(), "proxyrack", fullForm)
	if got.Outcome != CheckOK || len(rt.urls) != 1 || rt.urls[0] != "POST https://peer.proxyrack.com/api/balance" {
		t.Fatalf("outcome %q after %v; want ok after the balance read alone", got.Outcome, rt.urls)
	}
}

func TestCheckSlugsAreSafe(t *testing.T) {
	for _, slug := range CheckSlugs() {
		if _, ok := collectorDispatch[slug]; !ok {
			t.Errorf("%s has a check but no collector", slug)
		}
		if checkShapes[slug] == nil {
			t.Errorf("%s has a check but no reply shape", slug)
		}
	}
	for _, slug := range []string{"iproyal", "repocket", "earnfm", "earnapp", "mysterium", "packetstream", "salad", "bytelixir", "storj"} {
		if credentialChecks[slug] {
			t.Errorf("%s must not have a login test", slug)
		}
		if got := checkRegistry(&fixedTransport{status: 200}).CheckCredentials(context.Background(), slug, fullForm); got.Outcome != CheckUnsupported {
			t.Errorf("%s: outcome %q, want unsupported", slug, got.Outcome)
		}
	}
}

func TestCheckNeverEchoesTheCredentials(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(io.Discard)
	for _, slug := range CheckSlugs() {
		for _, rt := range []*fixedTransport{
			{status: http.StatusUnauthorized, body: `{"message":"wrong password hunter2-secret for a@example.com"}`},
			{fail: errors.New("Get https://x/?key=vast-secret&token=traff-secret: dial tcp")},
		} {
			got := checkRegistry(rt).CheckCredentials(context.Background(), slug, fullForm)
			out, _ := json.Marshal(got)
			for _, secret := range []string{"hunter2-secret", "a@example.com", "vast-secret", "traff-secret", "grass-secret", "proxyrack-secret", "dial tcp"} {
				if strings.Contains(string(out), secret) || strings.Contains(logs.String(), secret) {
					t.Errorf("%s: %q leaked (result %s, log %q)", slug, secret, out, logs.String())
				}
			}
		}
	}
}

// checkReplies answers a check of slug with the steps before the balance read
// and with balance as the body of that read.
func checkReplies(slug, balance string) map[string]stubResponse {
	switch slug {
	case "bitping":
		return map[string]stubResponse{
			"POST https://nodes.bitping.com/auth/login":             {body: `{"token":"t"}`},
			"GET https://nodes.bitping.com/api/v2/payouts/earnings": {body: balance},
		}
	case "grass":
		return map[string]stubResponse{
			"GET https://api.getgrass.io/retrieveUser":  {body: balance},
			"GET https://api.getgrass.io/activeDevices": {body: `{"result":{"data":[]}}`},
		}
	case "honeygain":
		return map[string]stubResponse{
			"POST https://dashboard.honeygain.com/api/v1/users/tokens":  {body: `{"data":{"access_token":"t"}}`},
			"GET https://dashboard.honeygain.com/api/v1/users/balances": {body: balance},
		}
	case "proxyrack":
		return map[string]stubResponse{"POST https://peer.proxyrack.com/api/balance": {body: balance}}
	case "traffmonetizer":
		return map[string]stubResponse{"GET https://data.traffmonetizer.io/api/app_user/get_balance": {body: balance}}
	case "vast-ai":
		return map[string]stubResponse{"GET https://console.vast.ai/api/v0/users/me/machine-earnings": {body: balance}}
	}
	return nil
}

func TestCheckNeedsTheBalanceInTheReply(t *testing.T) {
	zero := map[string]string{
		"bitping":        `{"usdEarnings":0}`,
		"grass":          `{"result":{"data":{"totalPoints":0}}}`,
		"honeygain":      `{"data":{"payout":{"usd_cents":0}}}`,
		"idlepay":        `{"balance":{"available":0,"estimated":0}}`,
		"proxyrack":      `{"data":{"balance":"$0.00"}}`,
		"traffmonetizer": `{"data":{"balance":0}}`,
		"vast-ai":        `{"current":{"balance":0,"total":0,"credit":0},"per_machine":[],"per_day":[]}`,
	}
	missing := map[string][]string{
		"bitping":        {`{}`, `{"earnings":1}`},
		"grass":          {`{}`, `{"result":{"data":{}}}`},
		"honeygain":      {`{}`, `{"data":{"payout":{}}}`},
		"idlepay":        {`{}`, `{"balance":{"available":0}}`},
		"proxyrack":      {`{}`, `{"data":{}}`},
		"traffmonetizer": {`{}`, `{"data":{}}`},
		"vast-ai":        {`{}`, `{"per_day":[]}`},
	}
	for _, slug := range CheckSlugs() {
		bodies := append([]string{zero[slug]}, missing[slug]...)
		for i, body := range bodies {
			want := CheckUnexpected
			if i == 0 {
				want = CheckOK
			}
			var r *Registry
			if slug == "idlepay" {
				var requests []*http.Request
				r = checkRegistry(idlePayDashboard(t, body, http.StatusOK, true, &requests))
			} else {
				r = checkRegistry(&stubTransport{routes: checkReplies(slug, body)})
			}
			if got := r.CheckCredentials(context.Background(), slug, fullForm); got.Outcome != want {
				t.Errorf("%s with %s: outcome %q, want %q", slug, body, got.Outcome, want)
			}
		}
	}
}

func TestCollectStillBooksAZeroForAReplyWithoutTheBalance(t *testing.T) {
	// The dashboard path keeps its old reading; only the check is strict.
	r := checkRegistry(&stubTransport{routes: checkReplies("traffmonetizer", `{}`)})
	res, err := r.collectTraffmonetizer(context.Background(), fullForm)
	if err != nil || res.Balance != 0 {
		t.Fatalf("collect = %+v, %v; want a zero balance", res, err)
	}
}

func TestCheckCallsABrokenBodyAConnectionProblem(t *testing.T) {
	cut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":{"bal`))
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer cut.Close()
	garbled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<html>not json</html>`))
	}))
	defer garbled.Close()
	for _, c := range []struct {
		name string
		srv  *httptest.Server
		want string
	}{{"cut mid-body", cut, CheckUnreachable}, {"complete non-JSON", garbled, CheckUnexpected}} {
		r := checkRegistry(redirectTo(c.srv))
		if got := r.CheckCredentials(context.Background(), "traffmonetizer", fullForm); got.Outcome != c.want {
			t.Errorf("%s: outcome %q, want %q", c.name, got.Outcome, c.want)
		}
	}
}

// redirectTo sends every request to srv, whatever host it names.
func redirectTo(srv *httptest.Server) http.RoundTripper {
	target, _ := url.Parse(srv.URL)
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.URL.Scheme, req.URL.Host = target.Scheme, target.Host
		return srv.Client().Transport.RoundTrip(req)
	})
}

func TestCheckRequiresNumericAmounts(t *testing.T) {
	for _, tc := range []struct{ slug, body, want string }{
		{"proxyrack", `{"data":{"balance":"abc"}}`, CheckUnexpected},
		{"proxyrack", `{"data":{"balance":""}}`, CheckUnexpected},
		{"proxyrack", `{"data":{"balance":"$  "}}`, CheckUnexpected},
		{"proxyrack", `{"data":{"balance":"NaN"}}`, CheckUnexpected},
		{"proxyrack", `{"data":{"balance":"$+Inf"}}`, CheckUnexpected},
		{"proxyrack", `{"data":{"balance":"$0.00"}}`, CheckOK},
		{"vast-ai", `{"summary":{}}`, CheckUnexpected},
		{"vast-ai", `{"summary":{"total_gpu":null}}`, CheckUnexpected},
		{"vast-ai", `{"summary":{"total_gpu":0}}`, CheckOK},
		{"vast-ai", `{"per_machine":[{}]}`, CheckUnexpected},
		{"vast-ai", `{"machine_earnings":[{"total":1},{"machine_id":3}]}`, CheckUnexpected},
		{"vast-ai", `{"per_machine":[{"gpu_earn":null}]}`, CheckUnexpected},
		{"vast-ai", `{"per_machine":[{"gpu_earn":0},{"total_earn":0}]}`, CheckOK},
		{"vast-ai", `{"machine_earnings":[{"total":0}]}`, CheckOK},
		{"vast-ai", `{"per_machine":[]}`, CheckOK},
		{"vast-ai", `{"machine_earnings":[]}`, CheckOK},
	} {
		r := checkRegistry(&stubTransport{routes: checkReplies(tc.slug, tc.body)})
		if got := r.CheckCredentials(context.Background(), tc.slug, fullForm); got.Outcome != tc.want {
			t.Errorf("%s %s: got %s, want %s", tc.slug, tc.body, got.Outcome, tc.want)
		}
	}
}
