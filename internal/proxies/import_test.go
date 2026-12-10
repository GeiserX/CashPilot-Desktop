package proxies

// The pasted list of proxies (import.go). Every case of the web app's
// tests/test_proxy_import.py (GeiserX/CashPilot#1210) is here; the web's route tests
// are ported in internal/services/proxy_import_test.go.

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
)

const (
	importPassword = "pa:ss@w/rd'$\"#,x"
	importUser     = "user-country-us-sid-4f2a"
)

// pyQuote percent-encodes s as Python's urllib.parse.quote(s, safe="") does: every
// byte but letters, digits and _.-~.
func pyQuote(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("_.-~", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

func importOne(t *testing.T, text, kind string) ImportLine {
	t.Helper()
	lines, err := ParseImport(text, kind)
	if err != nil {
		t.Fatalf("%q: %v", text, err)
	}
	if len(lines) != 1 {
		t.Fatalf("%q: want one line, got %+v", text, lines)
	}
	return lines[0]
}

func TestImportEachShapeReadsTheSameProxy(t *testing.T) {
	for _, tc := range []struct {
		text, kind, host string
		port             int
		user, password   string
	}{
		{"socks5://u:p@gate.example.net:7000", "socks5", "gate.example.net", 7000, "u", "p"},
		{"socks5h://u:p@gate.example.net:7000", "socks5", "gate.example.net", 7000, "u", "p"},
		{"SOCKS://203.0.113.10:1080", "socks5", "203.0.113.10", 1080, "", ""},
		{"http://u:p@203.0.113.10:8080/", "http", "203.0.113.10", 8080, "u", "p"},
		{"u:p@gate.example.net:7000", "socks5", "gate.example.net", 7000, "u", "p"},
		{"gate.example.net:7000", "socks5", "gate.example.net", 7000, "", ""},
		{"gate.example.net:7000:u:p", "socks5", "gate.example.net", 7000, "u", "p"},
		{"u:p:gate.example.net:7000", "socks5", "gate.example.net", 7000, "u", "p"},
		{"gate.example.net,7000,u,p", "socks5", "gate.example.net", 7000, "u", "p"},
		{"gate.example.net\t7000\tu\tp", "socks5", "gate.example.net", 7000, "u", "p"},
		{"gate.example.net 7000 u p", "socks5", "gate.example.net", 7000, "u", "p"},
		{"gate.example.net 7000", "socks5", "gate.example.net", 7000, "", ""},
	} {
		t.Run(tc.text, func(t *testing.T) {
			l := importOne(t, tc.text, "socks5")
			got := []any{l.Error, l.Kind, l.Host, l.Port, l.Username, l.Password}
			want := []any{"", tc.kind, tc.host, tc.port, tc.user, tc.password}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

func TestImportALineWithNoSchemeTakesThePickedKind(t *testing.T) {
	if k := importOne(t, "gate.example.net:7000", "http").Kind; k != "http" {
		t.Fatalf("kind %q", k)
	}
	// A scheme on the line wins over the pick.
	if k := importOne(t, "socks5://gate.example.net:7000", "http").Kind; k != "socks5" {
		t.Fatalf("kind %q", k)
	}
}

func TestImportCommentsBlanksBOMAndCRLFAreSkipped(t *testing.T) {
	lines, err := ParseImport("\ufeff# my list\r\n\r\n  gate.example.net:7000  \r\n# done\r\n", "socks5")
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || lines[0].Number != 3 || lines[0].Host != "gate.example.net" {
		t.Fatalf("%+v", lines)
	}
}

func TestImportLineNumbersAreThePastedOnes(t *testing.T) {
	lines, err := ParseImport("a.example:1\n\n# x\nb.example:2\n", "socks5")
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 || lines[0].Number != 1 || lines[1].Number != 4 {
		t.Fatalf("%+v", lines)
	}
}

// InternetIncome #221, #436 and IGM's preflight: a password with / @ : ' " $ broke
// their parsers or their shell. Here it is data, split by fixed rules.
func TestImportURLUserinfoIsPercentDecoded(t *testing.T) {
	l := importOne(t, "socks5://"+pyQuote(importUser)+":"+pyQuote(importPassword)+"@gate.example.net:7000", "socks5")
	if l.Username != importUser || l.Password != importPassword {
		t.Fatalf("user %q password %q", l.Username, l.Password)
	}
}

func TestImportUserAtHostSplitsOnTheLastAtAndTheFirstColon(t *testing.T) {
	l := importOne(t, "u:p@ss:w@rd@gate.example.net:7000", "socks5")
	if l.Username != "u" || l.Password != "p@ss:w@rd" || l.Host != "gate.example.net" {
		t.Fatalf("%+v", l)
	}
}

func TestImportHostPortUserPassKeepsColonsInThePassword(t *testing.T) {
	l := importOne(t, "gate.example.net:7000:u:a:b:c", "socks5")
	if l.Username != "u" || l.Password != "a:b:c" {
		t.Fatalf("%+v", l)
	}
}

func TestImportRandomPasswordsSurviveEveryShape(t *testing.T) {
	rng := rand.New(rand.NewPCG(4, 4))
	const alphabet = "abcXYZ019/@:'\"$!%^&*()[]{}<>?=+~`|\\;-_."
	pick := func(set string, n int) string {
		var b strings.Builder
		for range n {
			b.WriteByte(set[rng.IntN(len(set))])
		}
		return b.String()
	}
	for range 300 {
		password := pick(alphabet, 1+rng.IntN(24))
		user := "u" + pick("abc019-_.", rng.IntN(13))
		encoded := pyQuote(user) + ":" + pyQuote(password)
		for _, text := range []string{
			"socks5://" + encoded + "@gate.example.net:7000",
			"http://" + encoded + "@gate.example.net:7000",
			user + ":" + password + "@gate.example.net:7000",
			"gate.example.net:7000:" + user + ":" + password,
		} {
			l := importOne(t, text, "socks5")
			if l.Error != "" || l.Username != user || l.Password != password {
				t.Fatalf("%q: error %q user %q password %q", text, l.Error, l.Username, l.Password)
			}
		}
	}
}

// Design review 1, finding 4: a line that fits two shapes must never be guessed.
func TestImportTheOnlySensibleReadingWins(t *testing.T) {
	for _, tc := range []struct {
		text, host     string
		port           int
		user, password string
	}{
		// A numeric password: the bare word "alice" is no host.
		{"alice:12345:proxy.example.com:8080", "proxy.example.com", 8080, "alice", "12345"},
		// "@" in the password of host:port:user:pass.
		{"203.0.113.4:1080:myuser:p@ssword", "203.0.113.4", 1080, "myuser", "p@ssword"},
		// An e-mail user name in host:port:user:pass.
		{"203.0.113.4:1080:alice@example.com:8080", "203.0.113.4", 1080, "alice@example.com", "8080"},
		// A comma or a space inside a password of a colon line.
		{"203.0.113.4:1080:user:pa,ss", "203.0.113.4", 1080, "user", "pa,ss"},
		{"user:pa ss@203.0.113.4:1080", "203.0.113.4", 1080, "user", "pa ss"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			l := importOne(t, tc.text, "socks5")
			got := []any{l.Error, l.Host, l.Port, l.Username, l.Password}
			want := []any{"", tc.host, tc.port, tc.user, tc.password}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

func TestImportALineThatFitsTwoShapesIsRefused(t *testing.T) {
	for _, text := range []string{
		"user.name:12345:proxy.example.com:8080",
		// A dotted name first may be a user name: host-first and user:pass@ both fit.
		"alice.example:1080:session@gate.example.net:7000",
	} {
		t.Run(text, func(t *testing.T) {
			l := importOne(t, text, "socks5")
			if l.Error != i18n.T("go.proxies.import.ambiguousShape") || l.OK() {
				t.Fatalf("%+v", l)
			}
			if l.Host != "" || l.Username != "" {
				t.Fatalf("an ambiguous line keeps no reading: %+v", l)
			}
		})
	}
}

// A comma, tab or space line splits at its first three separators: the password
// keeps any after them, as in the web app.
func TestImportADelimitedPasswordKeepsTheSeparatorsAfterTheThird(t *testing.T) {
	for _, tc := range []struct{ text, password string }{
		{"gate.example.net,7000,user,pa,ss", "pa,ss"},
		{"gate.example.net\t7000\tuser\tpa\tss", "pa\tss"},
		{"gate.example.net 7000 user pa ss", "pa ss"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			l := importOne(t, tc.text, "socks5")
			got := []any{l.Error, l.Host, l.Port, l.Username, l.Password}
			want := []any{"", "gate.example.net", 7000, "user", tc.password}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

func TestImportABadLineSaysWhyAndIsNotReady(t *testing.T) {
	for _, tc := range []struct{ text, key string }{
		{"https://gate.example.net:443", "go.proxies.import.httpsProxy"},
		{"socks4://gate.example.net:1080", "go.proxies.import.socks4"},
		{"ss://abc@gate.example.net:1080", "go.proxies.import.unknownScheme"},
		{"socks5://gate.example.net:1080/path", "go.proxies.import.pathInUrl"},
		{"socks5://gate.example.net", "go.proxies.import.noPort"},
		{"socks5://gate.example.net:70000", "go.proxies.import.noPort"},
		{"[2001:db8::1]:1080", "go.proxies.import.ipv6Host"},
		{"socks5://[2001:db8::1]:1080", "go.proxies.import.ipv6Host"},
		{"[::1]:1080", "go.proxies.import.ipv6Host"},
		{"gate_example.net:1080", "go.proxies.import.badHost"},
		{"300.1.2.3:1080", "go.proxies.import.badHost"},
		{"gate.example.net", "go.proxies.import.unknownShape"},
		{"a,b,c", "go.proxies.import.unknownShape"},
		{"socks5://:p@gate.example.net:1080", "go.proxies.import.passwordWithoutUser"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			l := importOne(t, tc.text, "socks5")
			if l.Error != i18n.T(tc.key) || l.OK() {
				t.Fatalf("error %q, want %q (%s)", l.Error, i18n.T(tc.key), tc.key)
			}
		})
	}
}

func TestImportAnErrorNeverQuotesTheLine(t *testing.T) {
	for _, text := range []string{"https://u:" + importPassword + "@gate.example.net:443", importPassword, "gate.example.net:x:" + importPassword} {
		l := importOne(t, text, "socks5")
		if l.Error == "" || strings.Contains(l.Error, importPassword) || strings.Contains(l.Error, "pa:ss") {
			t.Fatalf("%q: error %q", text, l.Error)
		}
	}
}

func TestImportLimits(t *testing.T) {
	for _, tc := range []struct{ text, kind string }{
		{strings.Repeat("a.example:1\n", ImportMaxLines+1), "socks5"},
		{strings.Repeat("x", ImportMaxChars+1), "socks5"},
		{"a.example:1", "tailscale"},
	} {
		if _, err := ParseImport(tc.text, tc.kind); err == nil || !IsInputError(err) {
			t.Fatalf("%.20q (%s): want an input error, got %v", tc.text, tc.kind, err)
		}
	}
	// Comments do not count toward the line limit.
	lines, err := ParseImport(strings.Repeat("# c\n", 600)+"a.example:1", "socks5")
	if err != nil || len(lines) != 1 {
		t.Fatalf("%d lines, %v", len(lines), err)
	}
	// The limit is in characters, as the web counts it, not in bytes.
	if _, err := ParseImport("# "+strings.Repeat("é", ImportMaxChars-2), "socks5"); err != nil {
		t.Fatalf("a paste of %d characters is allowed: %v", ImportMaxChars, err)
	}
}

func TestImportSameServerAndUserIsOneExitWhateverTheKind(t *testing.T) {
	lines, err := ParseImport("socks5://u:p@gate.example.net:7000\nhttp://u:p@GATE.example.net:7000", "socks5")
	if err != nil {
		t.Fatal(err)
	}
	if lines[1].DuplicateOfLine != 1 || lines[1].OK() {
		t.Fatalf("%+v", lines[1])
	}
}

func TestImportAnotherSessionUserOnOneGatewayIsAnotherExit(t *testing.T) {
	for _, text := range []string{
		"gate.example.net:7000:user-sid-a:p\ngate.example.net:7000:user-sid-b:p",
		// A session in the password is another exit too.
		"gate.example.net:7000:u:p_session-01\ngate.example.net:7000:u:p_session-02",
	} {
		lines, err := ParseImport(text, "socks5")
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range lines {
			if !l.OK() {
				t.Fatalf("%q: %+v", text, l)
			}
		}
	}
}

func TestImportStoredProxiesAreMatchedByTheSameKey(t *testing.T) {
	lines, err := ParseImport("gate.example.net:7000:u:p\ngate.example.net:7001:u:p", "socks5")
	if err != nil {
		t.Fatal(err)
	}
	stored := map[int64]Definition{
		4: {Kind: "http", Host: "Gate.Example.net", Port: 7000, Username: "u", Password: "p"},
		5: {Kind: "tailscale"},
	}
	MarkStored(lines, ExistingKeys(stored))
	if lines[0].DuplicateOfProxy != 4 || !lines[1].OK() {
		t.Fatalf("%+v", lines)
	}
}

func TestImportAViewHoldsNoSecret(t *testing.T) {
	l := importOne(t, "socks5://"+pyQuote(importUser)+":"+pyQuote(importPassword)+"@gate.example.net:7000", "socks5")
	view := l.View()
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), importUser) || strings.Contains(string(raw), importPassword) {
		t.Fatalf("a view must hold no secret: %s", raw)
	}
	if !view.HasUser || !view.HasPassword {
		t.Fatalf("%+v", view)
	}
	// The line itself, if it were ever marshalled, carries no secret either.
	raw, _ = json.Marshal(l)
	if strings.Contains(string(raw), importUser) || strings.Contains(string(raw), importPassword) {
		t.Fatalf("a line must not marshal its secrets: %s", raw)
	}
}

func TestImportNamesHoldNoUserAndNumberOneGateway(t *testing.T) {
	lines, err := ParseImport("gate.example.net:7000:user-sid-a:p\ngate.example.net:7000:user-sid-b:p\nother.example:1", "socks5")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ImportNames(lines, "", nil), map[int]string{1: "gate.example.net:7000", 2: "gate.example.net:7000 #2", 3: "other.example:1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got, want := ImportNames(lines, " isp ", nil), map[int]string{1: "isp 1", 2: "isp 2", 3: "isp 3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestImportNamesSkipTheOnesAlreadyStored(t *testing.T) {
	lines, err := ParseImport("a.example:1\nb.example:2\na.example:1:u:p", "socks5")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ImportNames(lines, "isp", []string{"ISP 1", "isp 3"}), map[int]string{1: "isp 2", 2: "isp 4", 3: "isp 5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got, want := ImportNames(lines, "", []string{"a.example:1"}), map[int]string{1: "a.example:1 #2", 2: "b.example:2", 3: "a.example:1 #3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// A ready line becomes a definition through Clean, the same path one proxy takes, and
// keeps its password exactly as pasted.
func TestImportValuesGoThroughClean(t *testing.T) {
	l := importOne(t, "gate.example.net:7000:"+importUser+":"+importPassword, "http")
	d, err := Clean(ImportValues(l, "isp 1", map[string]string{"cap_gb": "5", "reset_day": "3", "rotating": "true"}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "isp 1" || d.Kind != "http" || d.Host != "gate.example.net" || d.Port != 7000 ||
		d.Username != importUser || d.Password != importPassword || d.CapGB == nil || *d.CapGB != 5 ||
		d.ResetDay == nil || *d.ResetDay != 3 || !d.Rotating {
		t.Fatalf("%+v", d)
	}
}

// A refused line's view names its number, kind and why, and nothing it read: on a
// line that did not parse, what was read as the host can be a user name or a
// password.
func TestImportARefusedLineShowsNoneOfItsText(t *testing.T) {
	for _, text := range []string{
		"socks5://alice:s3cret:gate.example.net:7000",
		"alice@gate.example.net:8080",
		"user pa55word:8080",
		"sk_live_TOKEN123@gate.example.net:8080",
		"user:pa55word",
	} {
		t.Run(text, func(t *testing.T) {
			l := importOne(t, text, "socks5")
			if l.Error == "" || l.OK() {
				t.Fatalf("the line must be refused: %+v", l)
			}
			if l.Host != "" || l.Port != 0 || l.Username != "" || l.Password != "" {
				t.Fatalf("a refused line keeps nothing it read: %+v", l)
			}
			view := l.View()
			if view.Host != "" || view.Port != 0 || view.HasUser || view.HasPassword {
				t.Fatalf("%+v", view)
			}
			why := view.Error
			view.Error = "" // checked on its own: its own words may say "user"
			raw, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			for _, part := range []string{"alice", "s3cret", "gate", "example.net", "pa55word", "TOKEN123", "sk_live", "7000", "8080"} {
				if strings.Contains(why, part) {
					t.Fatalf("the error quotes %q: %q", part, why)
				}
				if strings.Contains(string(raw), part) {
					t.Fatalf("the view holds %q: %s", part, raw)
				}
			}
			if strings.Contains(string(raw), "user ") || strings.Contains(string(raw), "sk_") {
				t.Fatalf("the view holds the line: %s", raw)
			}
		})
	}
}

// importNamesWithin is ImportNames, failed when it has not returned in a few seconds:
// a name loop that never ends must fail the test, not hang it.
func importNamesWithin(t *testing.T, lines []ImportLine, prefix string, taken []string) map[int]string {
	t.Helper()
	done := make(chan map[int]string, 1)
	go func() { done <- ImportNames(lines, prefix, taken) }()
	select {
	case names := <-done:
		return names
	case <-time.After(5 * time.Second):
		t.Fatal("ImportNames did not return")
		return nil
	}
}

func TestImportALongHostStillGetsANewNameForEachLine(t *testing.T) {
	host := strings.Repeat("a", 70) + ".example.net" // 82 characters: host:port alone is past 80
	base := host + ":8080"
	lines, err := ParseImport(host+":8080:user-sid-a:pw\n"+host+":8080:user-sid-b:pw\n"+host+":8080:user-sid-c:pw", "socks5")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if !l.OK() {
			t.Fatalf("%+v", l)
		}
	}
	check := func(names map[int]string, wantSuffixes []string) {
		t.Helper()
		seen := map[string]bool{}
		for i, suffix := range wantSuffixes {
			name := names[i+1]
			if seen[name] || utf8.RuneCountInString(name) > 80 || !strings.HasSuffix(name, suffix) || !strings.HasPrefix(base, strings.TrimSuffix(name, suffix)) {
				t.Fatalf("line %d: %q (want a new name of at most 80 ending %q): %v", i+1, name, suffix, names)
			}
			seen[name] = true
		}
	}
	// Two session users on one long host.
	check(importNamesWithin(t, lines, "", nil), []string{"", " #2", " #3"})
	// The cut name is already a stored proxy's.
	check(importNamesWithin(t, lines, "", []string{base[:80]}), []string{" #2", " #3", " #4"})
	// A base of 78 characters: " #2" and " #3" must not both cut to "base #".
	host78 := strings.Repeat("b", 65) + ".example.net"
	lines, err = ParseImport(host78+":1:u1:p\n"+host78+":1:u2:p\n"+host78+":1:u3:p", "socks5")
	if err != nil {
		t.Fatal(err)
	}
	names := importNamesWithin(t, lines, "", nil)
	if len(names) != 3 || names[2] == names[3] || !strings.HasSuffix(names[2], " #2") || !strings.HasSuffix(names[3], " #3") {
		t.Fatalf("%v", names)
	}
	// A prefix of 60 characters with many taken numbers keeps its number too.
	prefix := strings.Repeat("p", 70)
	names = importNamesWithin(t, lines, prefix, []string{strings.Repeat("p", 60) + " 1"})
	if names[1] != strings.Repeat("p", 60)+" 2" || names[3] != strings.Repeat("p", 60)+" 4" {
		t.Fatalf("%v", names)
	}
}

// A run of bytes that are not UTF-8 gives one U+FFFD per byte, as Python's unquote
// does, so the same pasted password is the same on Desktop and on the web.
func TestImportUnquoteReplacesEachBadByteAsPythonDoes(t *testing.T) {
	for in, want := range map[string]string{
		"p%FF%FE":      "p��",
		"p%FF":         "p�",
		"p%FF%FF":      "p��",
		"%E2%82x":      "�x",  // a cut-off sequence is one error
		"%ED%A0%80":    "���", // a surrogate is three
		"%C0%AF":       "��",
		"caf%C3%A9%F0": "café�",
		"%E2%82%AC%80": "€�",
		"%F4%90%80%80": "\ufffd\ufffd\ufffd\ufffd", // past U+10FFFF
		"%F0%9F%98":    "\ufffd",                   // an emoji cut short
		"100%":         "100%",
		"%zz%41":       "%zzA",
	} {
		if got := unquote(in); got != want {
			t.Errorf("unquote(%q) = %+q, want %+q", in, got, want)
		}
	}
	// So two passwords Python reads apart are two exits here too.
	lines, err := ParseImport("socks5://u:p%FF@gate.example.net:1\nsocks5://u:p%FF%FF@gate.example.net:1", "socks5")
	if err != nil {
		t.Fatal(err)
	}
	if !lines[0].OK() || !lines[1].OK() {
		t.Fatalf("%+v", lines)
	}
}
