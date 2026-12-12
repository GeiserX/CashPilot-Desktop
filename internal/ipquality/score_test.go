package ipquality

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/ipscore"
)

func yes() *bool { t := true; return &t }
func no() *bool  { f := false; return &f }

// allClean is every list downloaded and the address on none of them.
func allClean() map[string]*bool {
	return map[string]*bool{"dc": no(), "dc_asn": no(), "vpn": no(), "vpn_asn": no(), "tor": no(), "drop": no(), "drop_asn": no(), "ipsum": no()}
}

func with(in map[string]*bool, ids ...string) map[string]*bool {
	for _, id := range ids {
		in[id] = yes()
	}
	return in
}

var homeASN = &ipscore.ASN{Number: 64500, Name: "EXAMPLE-BROADBAND", Country: "DE"}
var cloudASN = &ipscore.ASN{Number: 64501, Name: "Example Cloud Hosting Ltd", Country: "NL"}

func intp(n int) *int { return &n }

func TestScoreRules(t *testing.T) {
	cases := []struct {
		name    string
		ip      string
		local   *Local
		hint    string
		mode    string
		verdict string
		score   *int
		ipType  string
		reasons []string
		state   string
	}{
		{"off scores nothing", "203.0.113.7", &Local{ASN: homeASN, In: with(allClean(), "tor")}, "", ModeOff, ipscore.Unknown, nil, ipscore.TypeUnknown, []string{}, ipscore.Off},
		{"private address", "192.168.1.10", &Local{ASN: homeASN, In: allClean()}, "", ModeLocal, ipscore.Unknown, nil, ipscore.TypeUnknown, []string{}, ipscore.NotPublic},
		{"CGNAT and tailnet", "100.101.102.103", nil, "", ModeLocal, ipscore.Unknown, nil, ipscore.TypeUnknown, []string{}, ipscore.NotPublic},
		{"loopback", "127.0.0.1", nil, "", ModeLocal, ipscore.Unknown, nil, ipscore.TypeUnknown, []string{}, ipscore.NotPublic},
		{"garbage", "not an ip", nil, "", ModeLocal, ipscore.Unknown, nil, ipscore.TypeUnknown, []string{}, ipscore.NotPublic},
		{"nothing known", "203.0.113.7", &Local{In: map[string]*bool{}}, "", ModeLocal, ipscore.Unknown, nil, ipscore.TypeUnknown, []string{"no_data"}, ipscore.LocalOnly},
		{"nothing at all", "203.0.113.7", nil, "", "", ipscore.Unknown, nil, ipscore.TypeUnknown, []string{"no_data"}, ipscore.LocalOnly},
		{"home network, no list", "203.0.113.7", &Local{ASN: homeASN, In: allClean()}, "", ModeLocal, ipscore.Fair, intp(40 + 23), ipscore.Residential, []string{"residential_asn"}, ipscore.LocalOnly},
		{"home network, lists missing", "203.0.113.7", &Local{ASN: homeASN, In: map[string]*bool{}}, "", ModeLocal, ipscore.Fair, intp(63), ipscore.Residential, []string{"residential_asn"}, ipscore.LocalOnly},
		{"hint confirms a home line", "203.0.113.7", &Local{ASN: homeASN, In: allClean()}, HintResidential, ModeLocal, ipscore.Good, intp(100), ipscore.Residential, []string{"worker_says_residential"}, ipscore.LocalOnly},
		{"hint residential without ASN row", "203.0.113.7", &Local{In: allClean()}, HintResidential, ModeLocal, ipscore.Unknown, nil, ipscore.TypeUnknown, []string{"no_data"}, ipscore.LocalOnly},
		{"hint residential beats a hosting name", "203.0.113.7", &Local{ASN: cloudASN, In: allClean()}, HintResidential, ModeLocal, ipscore.Good, intp(100), ipscore.Residential, []string{"worker_says_residential"}, ipscore.LocalOnly},
		{"hosting name guess", "198.51.100.4", &Local{ASN: cloudASN, In: allClean()}, "", ModeLocal, ipscore.Fair, intp(40 + 19), ipscore.Hosting, []string{"hosting_guess"}, ipscore.LocalOnly},
		{"datacentre range", "198.51.100.4", &Local{ASN: homeASN, In: with(allClean(), "dc")}, "", ModeLocal, ipscore.Poor, intp(27), ipscore.Hosting, []string{"hosting_list"}, ipscore.LocalOnly},
		{"datacentre ASN", "198.51.100.4", &Local{ASN: cloudASN, In: with(allClean(), "dc_asn")}, "", ModeLocal, ipscore.Poor, intp(27), ipscore.Hosting, []string{"hosting_list"}, ipscore.LocalOnly},
		{"list wins over hint", "198.51.100.4", &Local{ASN: homeASN, In: with(allClean(), "dc")}, HintResidential, ModeLocal, ipscore.Poor, intp(27), ipscore.Hosting, []string{"hosting_list"}, ipscore.LocalOnly},
		{"hint hosting", "198.51.100.4", &Local{ASN: homeASN, In: allClean()}, HintHosting, ModeLocal, ipscore.Poor, intp(27), ipscore.Hosting, []string{"worker_says_hosting"}, ipscore.LocalOnly},
		{"Tor exit with home ASN", "192.0.2.66", &Local{ASN: homeASN, In: with(allClean(), "tor")}, "", ModeLocal, ipscore.Poor, intp(23), ipscore.Hosting, []string{"tor_exit"}, ipscore.LocalOnly},
		{"Tor exit with no ASN row", "192.0.2.66", &Local{In: with(allClean(), "tor")}, "", ModeLocal, ipscore.Poor, intp(23), ipscore.Hosting, []string{"tor_exit"}, ipscore.LocalOnly},
		{"Tor exit with hint residential", "192.0.2.66", &Local{ASN: homeASN, In: with(allClean(), "tor")}, HintResidential, ModeLocal, ipscore.Poor, intp(23), ipscore.Hosting, []string{"tor_exit"}, ipscore.LocalOnly},
		{"Tor exit on a datacentre range", "192.0.2.66", &Local{ASN: cloudASN, In: with(allClean(), "tor", "dc")}, "", ModeLocal, ipscore.Poor, intp(12), ipscore.Hosting, []string{"tor_exit", "hosting_list"}, ipscore.LocalOnly},
		{"VPN range", "192.0.2.80", &Local{ASN: homeASN, In: with(allClean(), "vpn")}, "", ModeLocal, ipscore.Poor, intp(29), ipscore.TypeUnknown, []string{"vpn"}, ipscore.LocalOnly},
		{"VPN ASN with hosting name", "192.0.2.80", &Local{ASN: cloudASN, In: with(allClean(), "vpn_asn")}, "", ModeLocal, ipscore.Poor, intp(22), ipscore.Hosting, []string{"vpn", "hosting_guess"}, ipscore.LocalOnly},
		{"DROP listed home network", "203.0.113.99", &Local{ASN: homeASN, In: with(allClean(), "drop")}, "", ModeLocal, ipscore.Poor, intp(23), ipscore.Residential, []string{"residential_asn", "drop_listed"}, ipscore.LocalOnly},
		{"ASN-DROP", "203.0.113.99", &Local{ASN: homeASN, In: with(allClean(), "drop_asn")}, "", ModeLocal, ipscore.Poor, intp(23), ipscore.Residential, []string{"residential_asn", "drop_listed"}, ipscore.LocalOnly},
		{"IPsum listed", "203.0.113.98", &Local{ASN: homeASN, In: with(allClean(), "ipsum")}, "", ModeLocal, ipscore.Poor, intp(27), ipscore.Residential, []string{"residential_asn", "ipsum_listed"}, ipscore.LocalOnly},
		{"IPsum with no ASN row", "203.0.113.98", &Local{In: with(allClean(), "ipsum")}, "", ModeLocal, ipscore.Poor, intp(31), ipscore.TypeUnknown, []string{"ipsum_listed"}, ipscore.LocalOnly},
		{"everything", "2001:db8::1", &Local{ASN: cloudASN, In: with(allClean(), "tor", "vpn", "dc", "drop", "ipsum")}, "", ModeLocal, ipscore.Poor, intp(0), ipscore.Hosting, []string{"tor_exit", "vpn", "hosting_list", "drop_listed", "ipsum_listed"}, ipscore.LocalOnly},
		{"raw zero rounds half to even", "198.51.100.5", &Local{ASN: homeASN, In: with(allClean(), "dc", "ipsum")}, "", ModeLocal, ipscore.Poor, intp(20), ipscore.Hosting, []string{"hosting_list", "ipsum_listed"}, ipscore.LocalOnly},
		{"IPv6 documentation address", "2001:db8::42", &Local{ASN: homeASN, In: allClean()}, "", ModeLocal, ipscore.Fair, intp(63), ipscore.Residential, []string{"residential_asn"}, ipscore.LocalOnly},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Score(tc.ip, tc.local, tc.hint, tc.mode)
			if got.Verdict != tc.verdict || got.IPType != tc.ipType || got.State != tc.state || !reflect.DeepEqual(got.Reasons, tc.reasons) {
				t.Fatalf("got verdict %q type %q state %q reasons %v; want %q %q %q %v", got.Verdict, got.IPType, got.State, got.Reasons, tc.verdict, tc.ipType, tc.state, tc.reasons)
			}
			if (got.Score == nil) != (tc.score == nil) || (got.Score != nil && *got.Score != *tc.score) {
				t.Fatalf("score %v, want %v", deref(got.Score), deref(tc.score))
			}
			if got.Flags.Proxy != nil {
				t.Fatal("proxy is never known locally")
			}
			if got.Score != nil {
				band := map[string][2]int{ipscore.Good: {70, 100}, ipscore.Fair: {40, 69}, ipscore.Poor: {0, 39}}[got.Verdict]
				if *got.Score < band[0] || *got.Score > band[1] {
					t.Fatalf("score %d outside the %s band", *got.Score, got.Verdict)
				}
			}
		})
	}
}

func deref(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestScoreFlags(t *testing.T) {
	bv := func(p *bool) any {
		if p == nil {
			return nil
		}
		return *p
	}
	cases := []struct {
		name                     string
		local                    *Local
		hint                     string
		hosting, vpn, tor, abuse any
		asnWant                  *ipscore.ASN
	}{
		{"lists missing: nothing checked", &Local{ASN: homeASN, In: map[string]*bool{}}, "", nil, nil, nil, nil, homeASN},
		{"clean lists", &Local{ASN: homeASN, In: allClean()}, "", false, false, false, false, homeASN},
		{"name guess is not proof", &Local{ASN: cloudASN, In: allClean()}, "", nil, false, false, false, cloudASN},
		{"listed hosting", &Local{In: with(allClean(), "dc")}, "", true, false, false, false, nil},
		{"hint hosting", &Local{ASN: homeASN, In: allClean()}, HintHosting, true, false, false, false, homeASN},
		{"Tor keeps the list value for hosting", &Local{In: with(allClean(), "tor")}, "", false, false, true, false, nil},
		{"abuse from DROP", &Local{ASN: homeASN, In: with(allClean(), "drop")}, "", false, false, false, true, homeASN},
		{"abuse from IPsum", &Local{ASN: homeASN, In: with(allClean(), "ipsum")}, "", false, false, false, true, homeASN},
		{"VPN ASN", &Local{ASN: homeASN, In: with(allClean(), "vpn_asn")}, "", false, true, false, false, homeASN},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Score("203.0.113.7", tc.local, tc.hint, ModeLocal)
			f := got.Flags
			if bv(f.Hosting) != tc.hosting || bv(f.VPN) != tc.vpn || bv(f.Tor) != tc.tor || bv(f.Abuse) != tc.abuse {
				t.Fatalf("flags hosting %v vpn %v tor %v abuse %v; want %v %v %v %v", bv(f.Hosting), bv(f.VPN), bv(f.Tor), bv(f.Abuse), tc.hosting, tc.vpn, tc.tor, tc.abuse)
			}
			if !reflect.DeepEqual(got.ASN, tc.asnWant) {
				t.Fatalf("asn %+v, want %+v", got.ASN, tc.asnWant)
			}
		})
	}
}

// The JSON is the server's ip_score shape, in camelCase.
func TestScoreJSON(t *testing.T) {
	got := Score("203.0.113.7", &Local{ASN: homeASN, In: allClean()}, "", ModeLocal)
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ip", "verdict", "score", "ipType", "flags", "asn", "reasons", "mode", "state"} {
		if _, ok := m[k]; !ok {
			t.Errorf("no %q in %s", k, raw)
		}
	}
	flags := m["flags"].(map[string]any)
	for _, k := range []string{"hosting", "vpn", "proxy", "tor", "abuse"} {
		if _, ok := flags[k]; !ok {
			t.Errorf("no flags.%q in %s", k, raw)
		}
	}
	if m["mode"] != "local" || m["state"] != "local_only" || m["ip"] != "203.0.113.7" {
		t.Fatalf("unexpected %s", raw)
	}
	off := Score("203.0.113.7", nil, "", ModeOff)
	raw, _ = json.Marshal(off)
	if string(raw) != `{"ip":"203.0.113.7","verdict":"unknown","score":null,"ipType":"unknown","flags":{"hosting":null,"vpn":null,"proxy":null,"tor":null,"abuse":null},"asn":null,"reasons":[],"mode":"off","state":"off"}` {
		t.Fatalf("off: %s", raw)
	}
}

func TestHostingGuess(t *testing.T) {
	for name, want := range map[string]bool{
		"Example Cloud Ltd":        true,
		"EXAMPLE-HOSTING":          true,
		"example_datacenter":       true,
		"Example Data Centre":      true,
		"ExampleVPS":               false,
		"VPS-EXAMPLE":              true,
		"Example Colocation":       true,
		"Example Servers BV":       true,
		"EXAMPLE-BROADBAND":        false,
		"Example Telecom":          false,
		"Cloudy Example Broadband": false,
	} {
		if got := HostingGuess(name); got != want {
			t.Errorf("%q: %v, want %v", name, got, want)
		}
	}
}

func TestMode(t *testing.T) {
	for in, want := range map[string]string{"": "local", "local": "local", "off": "off", " OFF ": "off", "online": "local", "nonsense": "local"} {
		if got := Mode(in); got != want {
			t.Errorf("Mode(%q) = %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{"off", "local", " Local "} {
		if _, err := CleanMode(in); err != nil {
			t.Errorf("CleanMode(%q): %v", in, err)
		}
	}
	for _, in := range []string{"", "online", "on"} {
		if _, err := CleanMode(in); err == nil {
			t.Errorf("CleanMode(%q) accepted", in)
		}
	}
}
