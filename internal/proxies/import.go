package proxies

// A pasted list of proxies, one per line: the web app's app/proxy_import.py
// (GeiserX/CashPilot#1210, docs/proxies.md "Add many at once").
//
// Proxy sellers and the scripts people move from (InternetIncome's proxies.txt,
// money4band, income-generator) write the same proxy in several shapes. This file
// turns each line into the values Clean reads and never into anything else: no line
// is run, fetched or resolved here.
//
// Shapes read, with scheme one of socks5, socks5h, socks, http (socks and socks5h are
// SOCKS5; the name is always resolved by the proxy):
//
//	scheme://user:pass@host:port      scheme://host:port
//	user:pass@host:port               host:port
//	host:port:user:pass               user:pass:host:port
//	host,port,user,pass               host port user pass   (tab or spaces)
//
// A line with no scheme takes the kind the owner picked for the paste. In the
// four-field shapes a host must be an IPv4 address or a dotted name, and a line that
// still fits two shapes (user.name:1234:gate.example.net:8080) is refused as
// ambiguous rather than guessed.
//
// What the UI gets never holds a secret: a line's view names its line number, kind,
// host and port, and only whether a user and a password are there. An error never
// quotes the line, since the line may hold a password.

import (
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
)

// ImportMaxLines is the most proxies one paste may hold. A seller's list is rarely
// longer, and each line becomes an encrypted row.
const ImportMaxLines = 500

// ImportMaxChars is the most characters a paste may hold (about 200 per line at
// ImportMaxLines).
const ImportMaxChars = 100_000

// importSchemes are the schemes a line may name, to the kind they become.
var importSchemes = map[string]string{
	"socks5":  "socks5",
	"socks5h": "socks5",
	"socks":   "socks5",
	"http":    "http",
}

var (
	importPortRE    = regexp.MustCompile(`^[0-9]{1,5}$`)
	importURLRE     = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*)://(.*)$`)
	importDigitsDot = regexp.MustCompile(`^[0-9.]+$`)
)

// refusedScheme is why a scheme we know is refused, or "" for one we do not know.
// The keys are literal so the key check sees each one.
func refusedScheme(scheme string) string {
	switch scheme {
	case "https":
		return i18n.T("go.proxies.import.httpsProxy")
	case "socks4", "socks4a":
		return i18n.T("go.proxies.import.socks4")
	}
	return ""
}

// ImportKey is what makes two proxies the same exit. socks5 and http on one host and
// port are the same server. A seller puts a sticky session or a country in the user
// name or in the password, so another user or password on that server is another
// exit; both count.
type ImportKey struct {
	Host     string
	Port     int
	Username string
	Password string
}

// ImportLine is one pasted line, read. It holds the secrets; View does not.
type ImportLine struct {
	Number   int
	Kind     string
	Host     string
	Port     int
	Username string `json:"-"`
	Password string `json:"-"`
	Error    string
	// DuplicateOfLine is the earlier line with the same exit, 0 for none.
	DuplicateOfLine int
	// DuplicateOfProxy is the stored proxy with the same exit, 0 for none.
	DuplicateOfProxy int64
}

// Refuse marks the line refused for why and forgets what was read from it, so its
// view names no host, port, user or password: on a line that did not parse, what
// was read as the host can be a user name or a password.
func (l *ImportLine) Refuse(why string) {
	l.Error = why
	l.Host, l.Port, l.Username, l.Password = "", 0, "", ""
}

// OK is whether the line is ready to add.
func (l ImportLine) OK() bool {
	return l.Error == "" && l.DuplicateOfLine == 0 && l.DuplicateOfProxy == 0
}

// Key is the line's exit (ImportKey).
func (l ImportLine) Key() ImportKey {
	return ImportKey{Host: strings.ToLower(l.Host), Port: l.Port, Username: l.Username, Password: l.Password}
}

// ImportView is a line as the UI shows it: never a user or a password, only whether
// each is there.
type ImportView struct {
	Line             int    `json:"line"`
	OK               bool   `json:"ok"`
	Kind             string `json:"kind"`
	Host             string `json:"host"`
	Port             int    `json:"port"`
	HasUser          bool   `json:"hasUser"`
	HasPassword      bool   `json:"hasPassword"`
	Error            string `json:"error"`
	DuplicateOfLine  int    `json:"duplicateOfLine"`
	DuplicateOfProxy int64  `json:"duplicateOfProxy"`
}

// View is the line without its secrets.
func (l ImportLine) View() ImportView {
	return ImportView{
		Line:             l.Number,
		OK:               l.OK(),
		Kind:             l.Kind,
		Host:             l.Host,
		Port:             l.Port,
		HasUser:          l.Username != "",
		HasPassword:      l.Password != "",
		Error:            l.Error,
		DuplicateOfLine:  l.DuplicateOfLine,
		DuplicateOfProxy: l.DuplicateOfProxy,
	}
}

func importIsPort(value string) bool {
	if !importPortRE.MatchString(value) {
		return false
	}
	n, _ := strconv.Atoi(value)
	return n >= 1 && n <= 65535
}

func isIPv4(host string) bool {
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Is4()
}

// importHostError is why host cannot be a proxy's host, or "".
func importHostError(host string) string {
	if strings.HasPrefix(host, "[") || strings.Count(host, ":") >= 2 {
		return i18n.T("go.proxies.import.ipv6Host")
	}
	if !hostRE.MatchString(host) {
		return i18n.T("go.proxies.import.badHost")
	}
	// A name: a dotted run of digits that is no address is a typo.
	if !isIPv4(host) && importDigitsDot.MatchString(host) {
		return i18n.T("go.proxies.import.badHost")
	}
	return ""
}

// strongHost is a host a seller's list would hold: an IPv4 address or a dotted name.
// In the four-field shapes a bare word ("alice") is far more likely a user name than
// a host, so it never counts as one there.
func strongHost(host string) bool {
	if importHostError(host) != "" {
		return false
	}
	return isIPv4(host) || strings.Contains(host, ".")
}

// rpartition splits s at the last sep, as Python's str.rpartition: ("", "", s) when
// sep is not there.
func rpartition(s, sep string) (string, bool, string) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return "", false, s
	}
	return s[:i], true, s[i+len(sep):]
}

// partition splits s at the first sep, as Python's str.partition: (s, "", "") when
// sep is not there.
func partition(s, sep string) (string, bool, string) {
	before, after, found := strings.Cut(s, sep)
	return before, found, after
}

// unquote decodes %XX escapes as Python's urllib.parse.unquote does: a "%" that
// starts no valid escape is kept as written, "+" stays "+", and bytes that are not
// UTF-8 become U+FFFD, one for each byte that can start no sequence and one for each
// cut-off sequence, as Python's "replace" error handler gives.
func unquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	unhex := func(c byte) (byte, bool) {
		switch {
		case c >= '0' && c <= '9':
			return c - '0', true
		case c >= 'a' && c <= 'f':
			return c - 'a' + 10, true
		case c >= 'A' && c <= 'F':
			return c - 'A' + 10, true
		}
		return 0, false
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := unhex(s[i+1])
			lo, ok2 := unhex(s[i+2])
			if ok1 && ok2 {
				out = append(out, hi<<4|lo)
				i += 2
				continue
			}
		}
		out = append(out, s[i])
	}
	return replaceInvalidUTF8(out)
}

// replaceInvalidUTF8 is b decoded as Python's bytes.decode("utf-8", "replace") does.
// strings.ToValidUTF8 would give one U+FFFD for a whole run of bad bytes, so "p%FF%FE"
// would read as another password than the web app reads.
func replaceInvalidUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	sb.Grow(len(b) + 8)
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r != utf8.RuneError || size > 1 {
			sb.WriteRune(r)
			i += size
			continue
		}
		// The longest start of a valid sequence (its maximal subpart) is one error.
		sb.WriteRune(utf8.RuneError)
		i += utf8MaximalSubpart(b[i:])
	}
	return sb.String()
}

// utf8MaximalSubpart is how many bytes at the start of b, which hold no valid rune,
// make one error: the lead byte and the continuation bytes that could still have
// finished it, at least 1 (Unicode's "maximal subpart", which Python follows).
func utf8MaximalSubpart(b []byte) int {
	lead := b[0]
	var need int
	lo, hi := byte(0x80), byte(0xBF)
	switch {
	case lead >= 0xC2 && lead <= 0xDF:
		need = 1
	case lead == 0xE0:
		need, lo = 2, 0xA0
	case lead >= 0xE1 && lead <= 0xEC, lead == 0xEE, lead == 0xEF:
		need = 2
	case lead == 0xED:
		need, hi = 2, 0x9F
	case lead == 0xF0:
		need, lo = 3, 0x90
	case lead >= 0xF1 && lead <= 0xF3:
		need = 3
	case lead == 0xF4:
		need, hi = 3, 0x8F
	default:
		return 1
	}
	n := 1
	for ; n <= need && n < len(b); n++ {
		c := b[n]
		if n == 1 && (c < lo || c > hi) || n > 1 && (c < 0x80 || c > 0xBF) {
			break
		}
	}
	return n
}

func parseImportURL(number int, scheme, rest string) ImportLine {
	line := ImportLine{Number: number}
	scheme = strings.ToLower(scheme)
	if why := refusedScheme(scheme); why != "" {
		line.Error = why
		return line
	}
	kind, ok := importSchemes[scheme]
	if !ok {
		line.Error = i18n.T("go.proxies.import.unknownScheme")
		return line
	}
	line.Kind = kind
	rest = strings.TrimRight(rest, "/")
	if strings.ContainsAny(rest, "/?#") {
		line.Error = i18n.T("go.proxies.import.pathInUrl")
		return line
	}
	auth, at, hostport := rpartition(rest, "@")
	if at {
		user, colon, password := partition(auth, ":")
		// In a URL the user and password are percent-encoded.
		line.Username = unquote(user)
		if colon {
			line.Password = unquote(password)
		}
	}
	host, sep, port := rpartition(hostport, ":")
	if !sep || !importIsPort(port) {
		line.Error = i18n.T("go.proxies.import.noPort")
		return line
	}
	line.Host = host
	line.Port, _ = strconv.Atoi(port)
	return line
}

// importDelimited reads a comma, tab or space separated line; false when the line is
// not one. Only a split that gives host, port[, user, password] counts, so a comma or
// a space inside a password of a colon line does not make it one. The line splits at
// its first three separators only, so the password keeps any after them
// ("host,port,user,pa,ss" has the password "pa,ss"), as in the web app.
func importDelimited(number int, text, defaultKind string) (ImportLine, bool) {
	for _, sep := range []string{",", "\t", ""} {
		var fields []string
		switch sep {
		case "":
			if !strings.Contains(text, " ") {
				continue
			}
			fields = fieldsN(text, 4)
		default:
			if !strings.Contains(text, sep) {
				continue
			}
			for _, f := range strings.SplitN(text, sep, 4) {
				fields = append(fields, strings.TrimSpace(f))
			}
		}
		if (len(fields) != 2 && len(fields) != 4) || !importIsPort(fields[1]) || importHostError(fields[0]) != "" {
			continue
		}
		if len(fields) == 4 && !strongHost(fields[0]) {
			continue
		}
		port, _ := strconv.Atoi(fields[1])
		line := ImportLine{Number: number, Kind: defaultKind, Host: fields[0], Port: port}
		if len(fields) == 4 {
			line.Username, line.Password = fields[2], fields[3]
		}
		return line, true
	}
	return ImportLine{}, false
}

// fieldsN splits s at runs of white space into at most n fields, as Python's
// str.split(None, n-1): the last field is the rest of s, its own spaces kept.
func fieldsN(s string, n int) []string {
	var out []string
	s = strings.TrimLeftFunc(s, unicode.IsSpace)
	for len(out) < n-1 && s != "" {
		i := strings.IndexFunc(s, unicode.IsSpace)
		if i < 0 {
			break
		}
		out = append(out, s[:i])
		s = strings.TrimLeftFunc(s[i:], unicode.IsSpace)
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}

type importReading struct {
	host               string
	port               int
	username, password string
}

func parseImportPlain(number int, text, defaultKind string) ImportLine {
	line := ImportLine{Number: number, Kind: defaultKind}
	if strings.HasPrefix(text, "[") {
		line.Error = i18n.T("go.proxies.import.ipv6Host")
		return line
	}
	if found, ok := importDelimited(number, text, defaultKind); ok {
		return found
	}
	parts := strings.Split(text, ":")
	if len(parts) == 2 {
		if !importIsPort(parts[1]) {
			line.Error = i18n.T("go.proxies.import.noPort")
			return line
		}
		line.Host = parts[0]
		line.Port, _ = strconv.Atoi(parts[1])
		return line
	}
	// Every reading the line allows. A password may hold ":" and "@", so a line can
	// fit more than one shape; one that still fits two after the checks below is
	// refused, never guessed, since a wrong guess would show a user name in the host
	// column and send the password to a server it was not meant for.
	readings := map[string]importReading{}
	// host:port:user:pass, the password last and free to hold ":".
	if len(parts) >= 4 && importIsPort(parts[1]) && strongHost(parts[0]) {
		port, _ := strconv.Atoi(parts[1])
		readings["hpup"] = importReading{parts[0], port, parts[2], strings.Join(parts[3:], ":")}
	}
	// user:pass:host:port, exactly four fields.
	if len(parts) == 4 && importIsPort(parts[3]) && strongHost(parts[2]) {
		port, _ := strconv.Atoi(parts[3])
		readings["uphp"] = importReading{parts[2], port, parts[0], parts[1]}
	}
	// user:pass@host:port: the host after the last "@", the user before the first ":".
	if strings.Contains(text, "@") {
		auth, _, hostport := rpartition(text, "@")
		host, sep, port := rpartition(hostport, ":")
		if sep && importIsPort(port) && importHostError(host) == "" {
			user, _, password := partition(auth, ":")
			n, _ := strconv.Atoi(port)
			readings["at"] = importReading{host, n, user, password}
		}
	}
	// An IPv4 address followed by a port at the start is a host: no user name looks
	// like that, so host:port:user:pass wins over a user:pass@ reading (an e-mail user
	// name holds "@"). A dotted name there can be a user name
	// ("alice.example:1080:session@gate.example.net:7000"), so that line keeps both
	// readings and is refused.
	if _, ok := readings["hpup"]; ok && isIPv4(parts[0]) {
		delete(readings, "at")
	}
	switch len(readings) {
	case 0:
		line.Error = i18n.T("go.proxies.import.unknownShape")
	case 1:
		for _, r := range readings {
			line.Host, line.Port, line.Username, line.Password = r.host, r.port, r.username, r.password
		}
	default:
		line.Error = i18n.T("go.proxies.import.ambiguousShape")
	}
	return line
}

// splitLines splits text as Python's str.splitlines does, so a line number is the
// one the web app gives the same paste.
func splitLines(text string) []string {
	var out []string
	start := 0
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		switch r {
		case '\n', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
			out = append(out, text[start:i])
			start = i + size
		case '\r':
			out = append(out, text[start:i])
			if i+1 < len(text) && text[i+1] == '\n' {
				size++
			}
			start = i + size
		}
		i += size
	}
	if start < len(text) {
		out = append(out, text[start:])
	}
	return out
}

// ParseImport reads every non-empty, non-comment line of text. Duplicates inside the
// paste are marked against the first line with the same exit. A refused paste (an
// unknown default kind, too long, too many lines) is an InputError.
func ParseImport(text, defaultKind string) ([]ImportLine, error) {
	if defaultKind != "socks5" && defaultKind != "http" {
		return nil, inputErr(i18n.T("go.proxies.import.defaultKind"))
	}
	if utf8.RuneCountInString(text) > ImportMaxChars {
		return nil, inputErr(i18n.T("go.proxies.import.tooLong", "n", ImportMaxChars))
	}
	out := []ImportLine{}
	seen := map[ImportKey]int{}
	for i, raw := range splitLines(text) {
		number := i + 1
		stripped := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(raw), "\ufeff"))
		if stripped == "" || strings.HasPrefix(stripped, "#") {
			continue
		}
		if len(out) >= ImportMaxLines {
			return nil, inputErr(i18n.T("go.proxies.import.tooMany", "n", ImportMaxLines))
		}
		var line ImportLine
		if m := importURLRE.FindStringSubmatch(stripped); m != nil {
			line = parseImportURL(number, m[1], m[2])
		} else {
			line = parseImportPlain(number, stripped, defaultKind)
		}
		if line.Error == "" {
			line.Error = importHostError(line.Host)
		}
		if line.Error == "" && line.Password != "" && line.Username == "" {
			line.Error = i18n.T("go.proxies.import.passwordWithoutUser")
		}
		if line.Error != "" {
			// A refused line shows only its number, its kind and why: what was read as
			// its host can be a user name, a token or a password.
			line.Refuse(line.Error)
		}
		if line.Error == "" {
			if first, ok := seen[line.Key()]; ok {
				line.DuplicateOfLine = first
			} else {
				seen[line.Key()] = number
			}
		}
		out = append(out, line)
	}
	return out, nil
}

// ExistingKeys is the key of every stored SOCKS5 or HTTP proxy, to its id (the lowest
// when two share one).
func ExistingKeys(stored map[int64]Definition) map[ImportKey]int64 {
	ids := make([]int64, 0, len(stored))
	for id := range stored {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	keys := map[ImportKey]int64{}
	for _, id := range ids {
		d := stored[id]
		if d.Kind != "socks5" && d.Kind != "http" {
			continue
		}
		key := ImportKey{Host: strings.ToLower(d.Host), Port: d.Port, Username: d.Username, Password: d.Password}
		if _, ok := keys[key]; !ok {
			keys[key] = id
		}
	}
	return keys
}

// MarkStored marks each line whose exit is already a stored proxy.
func MarkStored(lines []ImportLine, stored map[ImportKey]int64) {
	for i := range lines {
		l := &lines[i]
		if l.Error != "" || l.DuplicateOfLine != 0 {
			continue
		}
		if id, ok := stored[l.Key()]; ok {
			l.DuplicateOfProxy = id
		}
	}
}

// ImportNames is a name for each ready line, by line number, none of them in taken
// (the names of the proxies already stored, compared without case). A name holds no
// user name, since a seller's user name can carry an account or a session id.
//
// With a prefix: "<prefix> 1", "<prefix> 2", in order. Without one: "host:port", and
// "host:port #2" for the next line on the same server (a seller's gateway, a session
// user each).
func ImportNames(lines []ImportLine, prefix string, taken []string) map[int]string {
	prefix = truncate(strings.TrimSpace(prefix), 60)
	used := map[string]bool{}
	for _, n := range taken {
		used[strings.ToLower(n)] = true
	}
	// The base is cut before the suffix goes on, so each n gives another name: cut
	// after, a base of 80 characters or more would give the same name for every n and
	// this loop would never end.
	firstFree := func(base string, numberFirst bool) string {
		for n := 1; ; n++ {
			suffix := ""
			switch {
			case numberFirst:
				suffix = " " + strconv.Itoa(n)
			case n > 1:
				suffix = " #" + strconv.Itoa(n)
			}
			name := truncate(base, 80-utf8.RuneCountInString(suffix)) + suffix
			if !used[strings.ToLower(name)] {
				used[strings.ToLower(name)] = true
				return name
			}
		}
	}
	out := map[int]string{}
	for _, l := range lines {
		if !l.OK() {
			continue
		}
		if prefix != "" {
			out[l.Number] = firstFree(prefix, true)
			continue
		}
		out[l.Number] = firstFree(l.Host+":"+strconv.Itoa(l.Port), false)
	}
	return out
}

// ImportValues are the values Clean reads for one ready line: the settings the paste
// shares (cap, stop percentage, reset day, rotating), then the line's own.
func ImportValues(l ImportLine, name string, shared map[string]string) map[string]string {
	out := make(map[string]string, len(shared)+6)
	for k, v := range shared {
		out[k] = v
	}
	out["name"] = name
	out["kind"] = l.Kind
	out["host"] = l.Host
	out["port"] = strconv.Itoa(l.Port)
	out["username"] = l.Username
	out["password"] = l.Password
	return out
}
