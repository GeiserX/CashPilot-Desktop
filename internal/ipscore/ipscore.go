// Package ipscore is the shape of one egress address's quality score: what the
// local engine (internal/ipquality) says about an exit, as the UI receives it.
//
// It holds only types, so the packages that carry a score (internal/proxies, the
// preflight, the app) can name it without importing the engine, which itself
// imports internal/proxies for proxies.PublicIP.
//
// The JSON is the CashPilotClub server's ip_score object (docs/ip-quality.md), with
// the field names in camelCase like every other Desktop view.
package ipscore

// Verdicts, best first.
const (
	Good    = "good"
	Fair    = "fair"
	Poor    = "poor"
	Unknown = "unknown"
)

// Network types. Tor, VPN and proxy are flags beside the type, never a type.
const (
	Residential = "residential"
	Hosting     = "hosting"
	TypeUnknown = "unknown"
)

// States.
const (
	// LocalOnly is a score from the downloaded lists and the network table.
	LocalOnly = "local_only"
	// Off is IP checks switched off: no score.
	Off = "off"
	// NotPublic is a private, CGNAT, loopback or tailnet address: a detection
	// failure, never an exit a provider sees, so it gets no score.
	NotPublic = "not_public"
)

// Score is one address's verdict, its 0-100 number and the reasons.
type Score struct {
	// IP is the address, normalised; "" when it is not a public address.
	IP      string `json:"ip"`
	Verdict string `json:"verdict"`
	// Score is held inside the verdict's band (good 70-100, fair 40-69, poor
	// 0-39), so the word and the number never disagree. nil when unknown.
	Score   *int     `json:"score"`
	IPType  string   `json:"ipType"`
	Flags   Flags    `json:"flags"`
	ASN     *ASN     `json:"asn"`
	Reasons []string `json:"reasons"`
	// Mode is the IP checks setting the score was made under: "off" or "local".
	Mode  string `json:"mode"`
	State string `json:"state"`
}

// Flags are true, false, or nil for "not checked" (a list that is not
// downloaded is never read as clean).
type Flags struct {
	Hosting *bool `json:"hosting"`
	VPN     *bool `json:"vpn"`
	Proxy   *bool `json:"proxy"`
	Tor     *bool `json:"tor"`
	Abuse   *bool `json:"abuse"`
}

// ASN is the network row of the address in the local network table. The country
// is where the network is registered, not where the address is.
type ASN struct {
	Number  int64  `json:"number"`
	Name    string `json:"name"`
	Country string `json:"country"`
}

// Scored reports whether s carries a verdict worth stating: a public address,
// checks on, and something the lists or the table said.
func (s *Score) Scored() bool {
	return s != nil && s.State == LocalOnly && s.Verdict != Unknown && s.Verdict != ""
}
