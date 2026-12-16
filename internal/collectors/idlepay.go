package collectors

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
)

// IdlePay signs in the way its dashboard does, the same flow as the web collector
// (app/collectors/idlepay.py):
//
//  1. GET /auth/login sets the ipaycsrf cookie.
//  2. POST /api/auth/login with {"email", "password"}, that cookie's value in
//     X-CSRF-Token, and browser Origin/Referer headers. A wrong password answers
//     401, a verification challenge answers 400 with "verification" in message,
//     a refused sign-in answers 403, and any other 400 returns an HTTP error.
//  3. GET /api/overview with X-CSRF-Token, Origin and Referer answers the balance
//     in millionths of a US dollar.
//
// The balance is available + estimated: what is booked plus what today has earned
// so far, so the figure does not jump when the UTC day closes.
const (
	idlePayBase       = "https://app.idlepay.io"
	idlePayCSRFCookie = "ipaycsrf"
	idlePayMicroUSD   = 1_000_000
)

func idlePayResponseMessage(raw []byte) string {
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return ""
	}
	msg, _ := payload["message"].(string)
	return msg
}

func (r *Registry) collectIdlePay(ctx context.Context, credentials map[string]string) (Result, error) {
	email, password, err := requirePair(credentials, "IDLEPAY_EMAIL", "email", "IDLEPAY_PASSWORD", "password", i18n.T("go.collectors.emailPasswordRequiredCollection", "provider", "IdlePay"))
	if err != nil {
		return Result{}, err
	}

	_, status, pageHeaders, err := r.doRaw(ctx, "GET", idlePayBase+"/auth/login", nil, nil, nil)
	if err != nil {
		return Result{}, err
	}
	if status < 200 || status >= 300 {
		return Result{}, errors.New(i18n.T("go.collectors.loginHTTP", "provider", "IdlePay", "status", status))
	}
	var cookies []*http.Cookie
	csrf := ""
	for _, c := range (&http.Response{Header: pageHeaders}).Cookies() {
		if c.Name == idlePayCSRFCookie && c.Value != "" {
			csrf = c.Value
			cookies = append(cookies, &http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
	if csrf == "" {
		// Posting the password without the token only earns a 400; say what is missing.
		return Result{}, collectorError{"shape", i18n.T("go.collectors.noToken", "provider", "IdlePay")}
	}

	loginHeadersReq := map[string]string{
		"X-CSRF-Token": csrf,
		"Origin":       idlePayBase,
		"Referer":      idlePayBase + "/auth/login",
	}
	login := map[string]string{"email": email, "password": password}
	loginBody, status, loginHeaders, err := r.doRaw(ctx, "POST", idlePayBase+"/api/auth/login", login, loginHeadersReq, cookies)
	if err != nil {
		return Result{}, err
	}
	if status == http.StatusUnauthorized {
		return Result{}, collectorError{"auth", i18n.T("go.collectors.authFailed", "provider", "IdlePay")}
	}
	if status == http.StatusBadRequest && strings.Contains(strings.ToLower(idlePayResponseMessage(loginBody)), "verification") {
		return Result{}, collectorError{"shape", i18n.T("go.collectors.idlepay.verificationBlocked")}
	}
	if status == http.StatusForbidden {
		return Result{}, collectorError{"shape", i18n.T("go.collectors.idlepay.loginRefused", "status", status)}
	}
	if status < 200 || status >= 300 {
		return Result{}, errors.New(i18n.T("go.collectors.loginHTTP", "provider", "IdlePay", "status", status))
	}
	for _, c := range (&http.Response{Header: loginHeaders}).Cookies() {
		if c.Name != idlePayCSRFCookie && c.Value != "" {
			cookies = append(cookies, &http.Cookie{Name: c.Name, Value: c.Value})
		}
	}

	overviewHeaders := map[string]string{
		"X-CSRF-Token": csrf,
		"Origin":       idlePayBase,
		"Referer":      idlePayBase + "/",
	}
	var overview struct {
		Balance *struct {
			Available *float64 `json:"available"`
			Estimated *float64 `json:"estimated"`
		} `json:"balance"`
	}
	status, err = r.doJSONStatus(ctx, "GET", idlePayBase+"/api/overview", nil, overviewHeaders, cookies, &overview)
	var syntax *json.SyntaxError
	var typeMismatch *json.UnmarshalTypeError
	if errors.As(err, &syntax) || errors.As(err, &typeMismatch) {
		return Result{}, collectorError{"shape", i18n.T("go.collectors.parseBalanceFailed", "provider", "IdlePay")}
	}
	if err != nil {
		return Result{}, err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return Result{}, collectorError{"shape", i18n.T("go.collectors.idlepay.overviewRefused", "status", status)}
	}
	if status < 200 || status >= 300 {
		return Result{}, errors.New(i18n.T("go.collectors.httpStatus", "url", idlePayBase+"/api/overview", "status", status))
	}
	if overview.Balance == nil || overview.Balance.Available == nil || overview.Balance.Estimated == nil {
		// A renamed, missing or null part must never read as zero: it would
		// store an understated balance as a success. An explicit 0 is valid.
		return Result{}, collectorError{"shape", i18n.T("go.collectors.parseBalanceFailed", "provider", "IdlePay")}
	}
	micro := *overview.Balance.Available + *overview.Balance.Estimated
	return Result{Platform: "idlepay", Balance: round(micro/idlePayMicroUSD, 4), Currency: "USD"}, nil
}
