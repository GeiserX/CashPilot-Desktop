package collectors

import (
	"slices"
	"strings"
)

// Use the same account selector as the request, excluding deploy options,
// device names and passwords. Opaque sessions have no reliable login handle.
// A replacement starts a separate series until the owner links it on the server.
// This value is only input to a local keyed lookup. Never persist or send it.
func accountSelector(slug string, creds map[string]string) string {
	if hash, pool := PoolAddressHash(slug, creds); pool {
		return hash
	}
	switch slug {
	case "anyone-protocol", "storj":
		raw := firstCredential(creds, "ANYONE_FINGERPRINTS", "fingerprints")
		if slug == "storj" {
			raw = firstCredential(creds, "STORJ_API_URL", "api_url")
			if raw == "" {
				raw = "http://localhost:14002"
			}
		}
		items := splitCSV(raw)
		if slug == "storj" {
			for i := range items {
				items[i] = strings.TrimRight(items[i], "/")
			}
		}
		slices.Sort(items)
		if slug == "storj" {
			items = slices.Compact(items)
		}
		return strings.Join(items, ",")
	default:
		return firstCredential(creds, accountFields[slug]...)
	}
}

var accountFields = map[string][]string{
	"bitping":        {"BITPING_EMAIL", "email"},
	"bytelixir":      {"BYTELIXIR_SESSION", "bytelixir_session", "session_cookie"},
	"earnapp":        {"EARNAPP_OAUTH_TOKEN", "oauth_token"},
	"honeygain":      {"HONEYGAIN_EMAIL"},
	"idlepay":        {"IDLEPAY_EMAIL", "email"},
	"earnfm":         {"EARNFM_EMAIL"},
	"grass":          {"GRASS_ACCESS_TOKEN", "access_token"},
	"iproyal":        {"IPROYALPAWNS_EMAIL", "IPROYAL_EMAIL", "email"},
	"mysterium":      {"MYSTNODES_EMAIL", "email"},
	"packetstream":   {"PACKETSTREAM_AUTH_TOKEN", "auth_token"},
	"proxyrack":      {"API_KEY", "PROXYRACK_API_KEY", "api_key"},
	"repocket":       {"REPOCKET_EMAIL", "email"},
	"salad":          {"SALAD_AUTH_COOKIE", "auth_cookie"},
	"traffmonetizer": {"TRAFFMONETIZER_TOKEN", "token"},
	"vast-ai":        {"VAST_API_KEY", "vast_api_key", "api_key"},
}
