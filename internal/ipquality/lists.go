package ipquality

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/activity"
	_ "modernc.org/sqlite"
)

// The downloaded lists. Each one is fetched in bulk, so no egress address
// leaves this computer: a download names only this computer's own address to
// the list host, like any update check. The same lists, URLs, caps and refresh
// periods as the CashPilotClub server's app/ip_quality.py.

// Caps: a list host that goes bad cannot fill the data directory.
const (
	maxListBytes = 16 << 20
	maxListLine  = 2048
	maxListRows  = 2_000_000
	maxBadLines  = 1000
	listTimeout  = 60 * time.Second
	day          = 24 * time.Hour
	// The shortest networks a list may hold. A shorter one (0.0.0.0/0, a /4)
	// would mark a large part of the internet and is a broken or hostile line.
	minBits4 = 8
	minBits6 = 16
	maxASN   = 4294967295
)

const x4b = "https://raw.githubusercontent.com/X4BNet/lists_vpn/main"

// Kinds of list.
const (
	kindNets = "nets"
	kindASNs = "asns"
)

// Spec is one list: where it comes from and what a real copy looks like.
type Spec struct {
	ID   string
	URLs []string
	Kind string
	// parse turns one line into an item (a network for nets, a number for
	// asns): "" with a nil error skips the line, an error counts it as bad.
	parse   func(line string) (string, error)
	MaxAge  time.Duration
	MinRows int
	// Source is the source id the list reports under; several lists make one.
	Source string
}

// Lists are the lists, in the server's order.
var Lists = []Spec{
	{ID: "dc", URLs: []string{x4b + "/output/datacenter/ipv4.txt", x4b + "/output/datacenter/ipv6.txt"}, Kind: kindNets, parse: parseNet, MaxAge: day, MinRows: 1000, Source: "dc_list"},
	{ID: "dc_asn", URLs: []string{x4b + "/input/datacenter/ASN.txt"}, Kind: kindASNs, parse: parseASN, MaxAge: day, MinRows: 100, Source: "dc_list"},
	{ID: "vpn", URLs: []string{x4b + "/output/vpn/ipv4.txt", x4b + "/output/vpn/ipv6.txt"}, Kind: kindNets, parse: parseNet, MaxAge: day, MinRows: 100, Source: "dc_list"},
	{ID: "vpn_asn", URLs: []string{x4b + "/input/vpn/ASN.txt"}, Kind: kindASNs, parse: parseASN, MaxAge: day, MinRows: 5, Source: "dc_list"},
	{ID: "tor", URLs: []string{"https://check.torproject.org/torbulkexitlist"}, Kind: kindNets, parse: parseNet, MaxAge: 6 * time.Hour, MinRows: 100, Source: "tor_list"},
	{ID: "drop", URLs: []string{"https://www.spamhaus.org/drop/drop_v4.json", "https://www.spamhaus.org/drop/drop_v6.json"}, Kind: kindNets, parse: parseDropNet, MaxAge: day, MinRows: 100, Source: "drop_list"},
	{ID: "drop_asn", URLs: []string{"https://www.spamhaus.org/drop/asndrop.json"}, Kind: kindASNs, parse: parseDropASN, MaxAge: day, MinRows: 50, Source: "drop_list"},
	{ID: "ipsum", URLs: []string{"https://raw.githubusercontent.com/stamparm/ipsum/master/levels/3.txt"}, Kind: kindNets, parse: parseNet, MaxAge: day, MinRows: 100, Source: "ipsum"},
}

var errNotASN = errors.New("not an AS number")

// plain is a line without its # comment, trimmed.
func plain(line string) string {
	if i := strings.IndexByte(line, '#'); i >= 0 {
		line = line[:i]
	}
	return strings.TrimSpace(line)
}

func parseNet(line string) (string, error) { return plain(line), nil }

// parseASN reads "AS64500 # comment" lines, as X4BNet writes them.
func parseASN(line string) (string, error) {
	line = plain(line)
	if line == "" {
		return "", nil
	}
	token := strings.TrimPrefix(strings.ToUpper(strings.Fields(line)[0]), "AS")
	if token == "" || strings.Trim(token, "0123456789") != "" {
		return "", errNotASN
	}
	return token, nil
}

// parseDropNet reads Spamhaus DROP JSON lines, {"cidr": ..., "sblid": ...}. The
// last line is metadata and has no cidr; a line that is not JSON is returned as
// it is, so the network parse counts it as bad.
func parseDropNet(line string) (string, error) {
	line = strings.TrimSpace(line)
	if line == "" {
		return "", nil
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(line), &row); err != nil {
		return line, nil
	}
	if cidr, ok := row["cidr"].(string); ok && cidr != "" {
		return cidr, nil
	}
	return "", nil
}

// parseDropASN reads Spamhaus ASN-DROP JSON lines, {"asn": 64500, ...}. A line
// that is not JSON is an error, so it counts as bad.
func parseDropASN(line string) (string, error) {
	line = strings.TrimSpace(line)
	if line == "" {
		return "", nil
	}
	var row map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &row); err != nil {
		return "", err
	}
	raw, ok := row["asn"]
	if !ok {
		return "", nil
	}
	// The value as it was sent: rows() takes a JSON integer in 1..4294967295
	// and counts anything else (a string, a fraction, 1e3, null, a negative or
	// out-of-range number) as a bad line, as the server does. Only a line with
	// no "asn" key, the metadata line, is skipped.
	return strings.TrimSpace(string(raw)), nil
}

// v4Mapped is where IPv4 addresses sit in the 16-byte key space.
var v4Mapped = netip.MustParsePrefix("::ffff:0.0.0.0/96")

// parsePrefix reads one network or single address, refusing what no real list
// holds: a network shorter than /8 (IPv4) or /16 (IPv6), and an IPv6 network
// that would cover every IPv4 address.
func parsePrefix(item string) (netip.Prefix, bool) {
	var p netip.Prefix
	if strings.Contains(item, "/") {
		parsed, err := netip.ParsePrefix(item)
		if err != nil {
			return netip.Prefix{}, false
		}
		p = parsed
	} else {
		a, err := netip.ParseAddr(item)
		if err != nil || a.Zone() != "" {
			return netip.Prefix{}, false
		}
		p = netip.PrefixFrom(a, a.BitLen())
	}
	if p.Addr().Is4In6() && p.Bits() >= 96 {
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
	}
	p = p.Masked()
	if p.Addr().Is4() {
		return p, p.Bits() >= minBits4
	}
	if p.Bits() < minBits6 || p.Overlaps(v4Mapped) {
		return netip.Prefix{}, false
	}
	return p, true
}

// span is one network as inclusive 16-byte keys.
type span struct{ start, end [16]byte }

func spanOf(p netip.Prefix) span {
	first := p.Addr()
	if first.Is4() {
		first = netip.AddrFrom16(first.As16())
	}
	bits := p.Bits()
	if p.Addr().Is4() {
		bits += 96
	}
	start := first.As16()
	end := start
	for i := bits; i < 128; i++ {
		end[i/8] |= 0x80 >> (i % 8)
	}
	return span{start, end}
}

func less(a, b [16]byte) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// next is k+1, and false when k is the last key.
func next(k [16]byte) ([16]byte, bool) {
	for i := 15; i >= 0; i-- {
		k[i]++
		if k[i] != 0 {
			return k, true
		}
	}
	return k, false
}

// collapse merges overlapping and adjacent spans, so a lookup of the last span
// starting at or before an address finds every network that holds it.
func collapse(spans []span) []span {
	sort.Slice(spans, func(i, j int) bool { return less(spans[i].start, spans[j].start) })
	out := spans[:0]
	for _, s := range spans {
		if len(out) > 0 {
			last := &out[len(out)-1]
			after, ok := next(last.end)
			if !ok || !less(after, s.start) {
				if less(last.end, s.end) {
					last.end = s.end
				}
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

// rows parses the downloaded texts of one list into what the file stores:
// collapsed spans for nets, sorted unique numbers for asns.
func (spec Spec) rows(texts []string) ([]span, []int64, error) {
	var spans []span
	asns := map[int64]bool{}
	bad := 0
	badLine := func() error {
		bad++
		if bad > maxBadLines {
			return errors.New("too many lines that are not list entries")
		}
		return nil
	}
	for _, text := range texts {
		for _, line := range strings.Split(text, "\n") {
			item, err := spec.parse(line)
			if err == nil && item == "" {
				continue
			}
			if err == nil && spec.Kind == kindNets {
				if p, ok := parsePrefix(item); ok {
					spans = append(spans, spanOf(p))
					if len(spans) > maxListRows {
						return nil, nil, errors.New("more rows than any real list")
					}
					continue
				}
			}
			if err == nil && spec.Kind == kindASNs {
				if n, perr := strconv.ParseInt(item, 10, 64); perr == nil && n >= 1 && n <= maxASN {
					asns[n] = true
					if len(asns) > maxListRows {
						return nil, nil, errors.New("more rows than any real list")
					}
					continue
				}
			}
			if err := badLine(); err != nil {
				return nil, nil, err
			}
		}
	}
	if spec.Kind == kindNets {
		spans = collapse(spans)
		if len(spans) < spec.MinRows {
			return nil, nil, fmt.Errorf("%s: %d rows, fewer than any real list", spec.ID, len(spans))
		}
		return spans, nil, nil
	}
	list := make([]int64, 0, len(asns))
	for n := range asns {
		list = append(list, n)
	}
	sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
	if len(list) < spec.MinRows {
		return nil, nil, fmt.Errorf("%s: %d rows, fewer than any real list", spec.ID, len(list))
	}
	return nil, list, nil
}

func (e *Engine) listPath(id string) string {
	return filepath.Join(e.Dir, "ipq-"+id+".sqlite")
}

// Build writes one list from its downloaded texts to a temp file, then moves it
// into place. A list too small, too large or too broken to be real leaves the
// existing file untouched.
func (e *Engine) Build(spec Spec, texts []string) (int, error) {
	spans, asns, err := spec.rows(texts)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(e.Dir, 0o700); err != nil {
		return 0, err
	}
	target := e.listPath(spec.ID)
	tmp := target + ".tmp"
	_ = os.Remove(tmp)
	db, err := sql.Open("sqlite", tmp)
	if err != nil {
		return 0, err
	}
	n, err := writeList(db, spec.Kind, spans, asns)
	db.Close()
	if err != nil {
		_ = os.Remove(tmp)
		return 0, err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return 0, err
	}
	return n, nil
}

func writeList(db *sql.DB, kind string, spans []span, asns []int64) (int, error) {
	schema := "CREATE TABLE nets (start TEXT PRIMARY KEY, end TEXT NOT NULL) WITHOUT ROWID"
	insert := "INSERT OR REPLACE INTO nets VALUES (?, ?)"
	n := len(spans)
	if kind == kindASNs {
		schema = "CREATE TABLE asns (asn INTEGER PRIMARY KEY)"
		insert = "INSERT OR IGNORE INTO asns VALUES (?)"
		n = len(asns)
	}
	if _, err := db.Exec(schema + "; CREATE TABLE meta (k TEXT PRIMARY KEY, v TEXT)"); err != nil {
		return 0, err
	}
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	stmt, err := tx.Prepare(insert)
	if err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	for i := 0; i < n; i++ {
		if kind == kindASNs {
			_, err = stmt.Exec(asns[i])
		} else {
			_, err = stmt.Exec(fmt.Sprintf("%x", spans[i].start), fmt.Sprintf("%x", spans[i].end))
		}
		if err != nil {
			stmt.Close()
			_ = tx.Rollback()
			return 0, err
		}
	}
	stmt.Close()
	if _, err := tx.Exec("INSERT INTO meta VALUES ('rows', ?), ('built_at', ?)", strconv.Itoa(n), time.Now().UTC().Format(time.RFC3339)); err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	return n, tx.Commit()
}

var (
	errNotHTTPS    = errors.New("a list URL must use https")
	errOffHTTPS    = errors.New("the list download was redirected off https")
	errTooLarge    = errors.New("the list is larger than any real one")
	errLongListRow = errors.New("a list line is longer than any real one")
)

// client follows redirects only while they stay on https: CheckRedirect runs
// before the redirected request is sent, so a plain-http hop is never asked.
func (e *Engine) client() *http.Client {
	return &http.Client{Timeout: listTimeout, Transport: e.Transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return errOffHTTPS
		}
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return nil
	}}
}

// fetch reads one list file over https, size- and line-capped.
func (e *Engine) fetch(ctx context.Context, url string) (string, error) {
	if !strings.HasPrefix(strings.ToLower(url), "https://") {
		return "", errNotHTTPS
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := e.client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.Request != nil && resp.Request.URL.Scheme != "https" {
		return "", errOffHTTPS
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxListBytes+1))
	if err != nil {
		return "", err
	}
	if len(body) > maxListBytes {
		return "", errTooLarge
	}
	text := string(body)
	for _, line := range strings.Split(text, "\n") {
		if len(line) > maxListLine {
			return "", errLongListRow
		}
	}
	return text, nil
}

// Key is the 32-hex key a list file is indexed by (activity.Key).
func key(ip string) string { return activity.Key(ip) }
