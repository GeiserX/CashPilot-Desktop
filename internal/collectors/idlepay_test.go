package collectors

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

const idlePayCSRF = "csrf-value-123"

// idlePaySample is the web contract fixture (tests/fixtures/collectors/idlepay.json
// in the web repository): the overview's shape, amounts in millionths of a dollar.
const idlePaySample = `{"balance":{"available":4250000,"estimated":500000,"paid":0},"min_payout":10000000}`

// idlePayDashboard answers like app.idlepay.io: the sign-in page sets the CSRF
// cookie, the login checks the header and sets the session, the overview needs both.
func idlePayDashboard(t *testing.T, overview string, loginStatus int, csrf bool, requests *[]*http.Request) http.RoundTripper {
	t.Helper()
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		*requests = append(*requests, req)
		reply := func(status int, body string, header http.Header) (*http.Response, error) {
			if header == nil {
				header = http.Header{}
			}
			return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
		}
		hasCookie := func(name, value string) bool {
			c, err := req.Cookie(name)
			return err == nil && c.Value == value
		}
		switch req.Method + " " + req.URL.Path {
		case "GET /auth/login":
			h := http.Header{}
			if csrf {
				h.Add("Set-Cookie", "ipaycsrf="+idlePayCSRF+"; Path=/; Secure")
			}
			return reply(http.StatusOK, "<form id=authForm>", h)
		case "POST /api/auth/login":
			if req.Header.Get("X-CSRF-Token") != idlePayCSRF || !hasCookie("ipaycsrf", idlePayCSRF) {
				return reply(http.StatusBadRequest, `{"message":"missing csrf token in request header"}`, nil)
			}
			if loginStatus != http.StatusOK {
				return reply(loginStatus, `{"message":"Invalid email or password."}`, nil)
			}
			h := http.Header{}
			h.Add("Set-Cookie", "_nnsid=session; Path=/; HttpOnly; Secure")
			return reply(http.StatusOK, `{"redirect":"/"}`, h)
		case "GET /api/overview":
			if !hasCookie("_nnsid", "session") {
				return reply(http.StatusUnauthorized, `{"message":"Please sign in."}`, nil)
			}
			return reply(http.StatusOK, overview, nil)
		}
		return reply(http.StatusNotFound, `{"message":"Not Found"}`, nil)
	})
}

func idlePayCredentials() map[string]string {
	return map[string]string{"IDLEPAY_EMAIL": "owner@example.test", "IDLEPAY_PASSWORD": "Secret123"}
}

func TestIdlePaySignsInWithTheCSRFCookieAndReadsAvailablePlusEstimated(t *testing.T) {
	var requests []*http.Request
	registry := newTestRegistry(t, &stubTransport{})
	registry.http = &http.Client{Transport: idlePayDashboard(t, idlePaySample, http.StatusOK, true, &requests)}

	record, err := registry.Collect(context.Background(), "idlepay", idlePayCredentials())
	if err != nil || record.Error != "" || record.Platform != "idlepay" || record.Currency != "USD" || record.Balance != 4.75 {
		t.Fatalf("collect = %+v, %v; want 4.75 USD", record, err)
	}
	var paths []string
	for _, r := range requests {
		paths = append(paths, r.Method+" "+r.URL.Path)
	}
	if strings.Join(paths, ", ") != "GET /auth/login, POST /api/auth/login, GET /api/overview" {
		t.Fatalf("requests = %v", paths)
	}
	var login map[string]string
	body, _ := io.ReadAll(requests[1].Body)
	if json.Unmarshal(body, &login) != nil || login["email"] != "owner@example.test" || login["password"] != "Secret123" {
		t.Fatalf("login body = %s", body)
	}
}

func TestIdlePayFailuresAreNeverAZeroBalance(t *testing.T) {
	fastRetries(t)
	tests := []struct {
		name        string
		overview    string
		loginStatus int
		csrf        bool
		kind        string
	}{
		{name: "wrong password", overview: idlePaySample, loginStatus: http.StatusUnauthorized, csrf: true, kind: "auth"},
		{name: "no CSRF cookie", overview: idlePaySample, loginStatus: http.StatusOK, csrf: false, kind: "shape"},
		{name: "renamed balance field", overview: `{"wallet":{"available":4250000}}`, loginStatus: http.StatusOK, csrf: true, kind: "shape"},
		{name: "not JSON", overview: `<html>`, loginStatus: http.StatusOK, csrf: true, kind: "shape"},
		{name: "estimated as text", overview: `{"balance":{"available":4250000,"estimated":"500000"}}`, loginStatus: http.StatusOK, csrf: true, kind: "shape"},
		{name: "top-level list", overview: `[]`, loginStatus: http.StatusOK, csrf: true, kind: "shape"},
		{name: "estimated missing", overview: `{"balance":{"available":4250000,"paid":0}}`, loginStatus: http.StatusOK, csrf: true, kind: "shape"},
		{name: "estimated null", overview: `{"balance":{"available":4250000,"estimated":null,"paid":0}}`, loginStatus: http.StatusOK, csrf: true, kind: "shape"},
		{name: "available null", overview: `{"balance":{"available":null,"estimated":500000,"paid":0}}`, loginStatus: http.StatusOK, csrf: true, kind: "shape"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests []*http.Request
			registry := newTestRegistry(t, &stubTransport{})
			registry.http = &http.Client{Transport: idlePayDashboard(t, tt.overview, tt.loginStatus, tt.csrf, &requests)}
			record, _ := registry.Collect(context.Background(), "idlepay", idlePayCredentials())
			if record.Error == "" || record.ErrorKind != tt.kind || record.Balance != 0 {
				t.Fatalf("collect = %+v; want an error of kind %q", record, tt.kind)
			}
		})
	}
}

func TestIdlePayAnExplicitZeroEstimateIsAValidReading(t *testing.T) {
	fastRetries(t)
	var requests []*http.Request
	registry := newTestRegistry(t, &stubTransport{})
	registry.http = &http.Client{Transport: idlePayDashboard(t, `{"balance":{"available":4250000,"estimated":0,"paid":0}}`, http.StatusOK, true, &requests)}
	record, _ := registry.Collect(context.Background(), "idlepay", idlePayCredentials())
	if record.Error != "" || record.Balance != 4.25 {
		t.Fatalf("collect = %+v; want 4.25 with no error", record)
	}
}

func TestIdlePayNeedsBothCredentials(t *testing.T) {
	registry := newTestRegistry(t, &stubTransport{})
	registry.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		t.Fatalf("no request without credentials, got %s", req.URL)
		return nil, nil
	})}
	record, _ := registry.Collect(context.Background(), "idlepay", map[string]string{"IDLEPAY_EMAIL": "owner@example.test"})
	if record.Error == "" || record.Balance != 0 {
		t.Fatalf("collect = %+v; want a missing-credentials error", record)
	}
}

// Every HTTP status the three steps can answer outside the happy path. A 401 or 403
// on the overview (after login succeeded) or a 403 on login is a shape error, not bad
// credentials; any other non-2xx is an HTTP error with no kind. None of them may read
// as a zero balance.
func TestIdlePayHTTPStatusesAreErrorsOfTheRightKind(t *testing.T) {
	fastRetries(t)
	tests := []struct {
		name   string
		route  string
		status int
		kind   string
		want   string
	}{
		{name: "overview 401", route: "GET /api/overview", status: http.StatusUnauthorized, kind: "shape", want: "IdlePay refused the balance request (HTTP 401)"},
		{name: "overview 403", route: "GET /api/overview", status: http.StatusForbidden, kind: "shape", want: "IdlePay refused the balance request (HTTP 403)"},
		{name: "overview 502", route: "GET /api/overview", status: http.StatusBadGateway, kind: ""},
		{name: "sign-in page 503", route: "GET /auth/login", status: http.StatusServiceUnavailable, kind: ""},
		{name: "login 403", route: "POST /api/auth/login", status: http.StatusForbidden, kind: "shape", want: "IdlePay refused the sign-in (HTTP 403)"},
		{name: "login 429", route: "POST /api/auth/login", status: http.StatusTooManyRequests, kind: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests []*http.Request
			dashboard := idlePayDashboard(t, idlePaySample, http.StatusOK, true, &requests)
			registry := newTestRegistry(t, &stubTransport{})
			registry.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method+" "+req.URL.Path != tt.route {
					return dashboard.RoundTrip(req)
				}
				requests = append(requests, req)
				return &http.Response{StatusCode: tt.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"message":"no"}`)), Request: req}, nil
			})}
			record, _ := registry.Collect(context.Background(), "idlepay", idlePayCredentials())
			if record.Error == "" || record.ErrorKind != tt.kind || record.Balance != 0 {
				t.Fatalf("collect = %+v; want an error of kind %q", record, tt.kind)
			}
			if tt.want != "" && record.Error != tt.want {
				t.Fatalf("error = %q; want %q", record.Error, tt.want)
			}
			if last := requests[len(requests)-1]; last.Method+" "+last.URL.Path != tt.route {
				t.Fatalf("last request %s %s; want the failure to stop the reading at %s", last.Method, last.URL.Path, tt.route)
			}
			if tt.kind == "shape" {
				if got := registry.CheckCredentials(context.Background(), "idlepay", idlePayCredentials()); got.Outcome != CheckUnexpected {
					t.Fatalf("CheckCredentials = %+v; want %q (never rejected for shape errors)", got, CheckUnexpected)
				}
			}
		})
	}
}

func TestIdlePaySendsOriginAndRefererHeaders(t *testing.T) {
	var requests []*http.Request
	registry := newTestRegistry(t, &stubTransport{})
	registry.http = &http.Client{Transport: idlePayDashboard(t, idlePaySample, http.StatusOK, true, &requests)}

	record, err := registry.Collect(context.Background(), "idlepay", idlePayCredentials())
	if err != nil || record.Error != "" {
		t.Fatalf("collect = %+v, %v; want success", record, err)
	}
	if len(requests) != 3 {
		t.Fatalf("got %d requests, want 3", len(requests))
	}
	login, overview := requests[1], requests[2]
	if got := login.Header.Get("Origin"); got != "https://app.idlepay.io" {
		t.Errorf("login Origin = %q, want https://app.idlepay.io", got)
	}
	if got := login.Header.Get("Referer"); got != "https://app.idlepay.io/auth/login" {
		t.Errorf("login Referer = %q, want https://app.idlepay.io/auth/login", got)
	}
	if got := overview.Header.Get("Origin"); got != "https://app.idlepay.io" {
		t.Errorf("overview Origin = %q, want https://app.idlepay.io", got)
	}
	if got := overview.Header.Get("Referer"); got != "https://app.idlepay.io/" {
		t.Errorf("overview Referer = %q, want https://app.idlepay.io/", got)
	}
}

func TestIdlePayVerificationCheckOnLoginIsShapeNotBadCredentials(t *testing.T) {
	fastRetries(t)
	var requests []*http.Request
	dashboard := idlePayDashboard(t, idlePaySample, http.StatusOK, true, &requests)
	registry := newTestRegistry(t, &stubTransport{})
	registry.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == "POST" && req.URL.Path == "/api/auth/login" {
			requests = append(requests, req)
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"message":"Please complete the verification check and try again."}`)),
				Request:    req,
			}, nil
		}
		return dashboard.RoundTrip(req)
	})}

	record, _ := registry.Collect(context.Background(), "idlepay", idlePayCredentials())
	wantErr := "IdlePay blocked the automatic sign-in with a verification check, so CashPilotClub can't read the balance. Your email and password are not the problem."
	if record.Balance != 0 || record.ErrorKind != "shape" || record.Error != wantErr {
		t.Fatalf("collect = %+v; want shape error %q", record, wantErr)
	}
	lower := strings.ToLower(record.Error)
	for _, forbidden := range []string{"credentials", "invalid", "wrong"} {
		if strings.Contains(lower, forbidden) {
			t.Errorf("verification error %q must not contain %q", record.Error, forbidden)
		}
	}
	if len(requests) != 2 || requests[1].URL.Path != "/api/auth/login" {
		t.Fatalf("requests = %d, last = %v; want stop at /api/auth/login", len(requests), requests[len(requests)-1].URL.Path)
	}
	if got := registry.CheckCredentials(context.Background(), "idlepay", idlePayCredentials()); got.Outcome != CheckUnexpected {
		t.Fatalf("CheckCredentials = %+v; want %q", got, CheckUnexpected)
	}
}

func TestIdlePayOther400OnLoginKeepsHTTPError(t *testing.T) {
	fastRetries(t)
	var requests []*http.Request
	dashboard := idlePayDashboard(t, idlePaySample, http.StatusOK, true, &requests)
	registry := newTestRegistry(t, &stubTransport{})
	registry.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == "POST" && req.URL.Path == "/api/auth/login" {
			requests = append(requests, req)
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader(`{"message":"missing csrf token in request header"}`)),
				Request:    req,
			}, nil
		}
		return dashboard.RoundTrip(req)
	})}

	record, _ := registry.Collect(context.Background(), "idlepay", idlePayCredentials())
	if record.Balance != 0 || record.ErrorKind != "" || !strings.Contains(record.Error, "400") {
		t.Fatalf("collect = %+v; want plain HTTP 400 error with empty ErrorKind", record)
	}
	if len(requests) != 2 || requests[1].URL.Path != "/api/auth/login" {
		t.Fatalf("requests = %d, want stop at /api/auth/login", len(requests))
	}
}
