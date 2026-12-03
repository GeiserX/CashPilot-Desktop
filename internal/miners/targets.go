// Package miners reads the Bitcoin miners an operator names on the LAN, and keeps
// only the fields the heartbeat's public schema allows. It ports the web worker's
// app/miner_read.py, so a Desktop and a Docker worker send the same snapshot and the
// server's own sanitize_snapshot accepts both.
//
// Two kinds of miner answer: AxeOS (Bitaxe, NerdQAxe) over HTTP at
// /api/system/info, and cgminer-style firmware (Antminer, Avalon, Whatsminer) over
// its TCP API. Both reads are read-only. Only private addresses are read: a target
// written as a literal outside the private ranges is refused when the list is
// parsed, and a name is resolved at read time and read only when every address it
// resolves to is private. The reader then connects to the address it checked, never
// to the name again.
package miners

import (
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// The web worker's limits, unchanged.
const (
	MaxDevices  = 64
	maxEntryLen = 200
)

var defaultPorts = map[string]int{"axeos": 80, "cgminer": 4028}

var lan = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("fc00::/7"),
}

// ipv6Metadata is the cloud metadata address inside fc00::/7. It is never a miner.
var ipv6Metadata = netip.MustParseAddr("fd00:ec2::254")

var (
	authorityRe = regexp.MustCompile(`^(?:\[[0-9a-fA-F:.]+\]|[a-zA-Z0-9.-]+)(?::[0-9]{1,5})?$`)
	dnsLabelRe  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	schemeRe    = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*$`)
)

// Target is one miner the operator listed.
type Target struct {
	URL      string // protocol://host[:port], as the snapshot names it
	Protocol string // "axeos" or "cgminer"
	Host     string // an IP literal, or a DNS name resolved at read time
	Port     int
}

// errNotAllowed marks an address outside the private ranges. Its text is one of the
// fixed messages a heartbeat may carry.
type readError string

func (e readError) Error() string { return string(e) }

const errNotAllowed = readError("address not allowed")

// Allowed reports whether addr is private enough to read: 10/8, 172.16/12,
// 192.168/16 or fc00::/7, an IPv4-mapped IPv6 address judged as its IPv4, and never
// the cloud metadata address.
func Allowed(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	if addr == ipv6Metadata {
		return false
	}
	for _, p := range lan {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// endpoint is a URL split the way Python's urlsplit splits one, for the URLs this
// package accepts: scheme://authority[path][?query][#fragment].
type endpoint struct {
	scheme  string
	host    string // lower case, brackets removed
	port    int    // 0 when absent
	hasPort bool
	path    string
	isIP    bool
	addr    netip.Addr
}

// printable is Python's str.isprintable, which Go's unicode.IsPrint matches: letters,
// marks, numbers, punctuation, symbols and the ASCII space.
func printable(s string) bool {
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func parseEndpoint(raw string) (endpoint, error) {
	var ep endpoint
	if !isASCII(raw) || !printable(raw) || strings.Contains(raw, " ") {
		return ep, fmt.Errorf("invalid URL")
	}
	colon := strings.IndexByte(raw, ':')
	if colon <= 0 || !schemeRe.MatchString(raw[:colon]) || !strings.HasPrefix(raw[colon+1:], "//") {
		return ep, fmt.Errorf("invalid host or port")
	}
	ep.scheme = strings.ToLower(raw[:colon])
	rest := raw[colon+3:]
	end := strings.IndexAny(rest, "/?#")
	netloc := rest
	if end >= 0 {
		netloc = rest[:end]
		after := rest[end:]
		if after[0] == '/' {
			ep.path = after
			if cut := strings.IndexAny(after, "?#"); cut >= 0 {
				ep.path = after[:cut]
			}
		}
	}
	if !authorityRe.MatchString(netloc) {
		return ep, fmt.Errorf("invalid host or port")
	}
	hostPart, portPart := netloc, ""
	if strings.HasPrefix(netloc, "[") {
		closing := strings.IndexByte(netloc, ']')
		hostPart = netloc[1:closing]
		if tail := netloc[closing+1:]; tail != "" {
			portPart = tail[1:]
			ep.hasPort = true
		}
		// urlsplit takes only an IPv6 address in brackets.
		addr, err := netip.ParseAddr(hostPart)
		if err != nil || !addr.Is6() {
			return ep, fmt.Errorf("invalid host or port")
		}
	} else if i := strings.IndexByte(netloc, ':'); i >= 0 {
		hostPart, portPart = netloc[:i], netloc[i+1:]
		ep.hasPort = true
	}
	if ep.hasPort {
		port, err := strconv.Atoi(portPart)
		if err != nil || port <= 0 || port > 65535 {
			return ep, fmt.Errorf("invalid host or port")
		}
		ep.port = port
	}
	ep.host = strings.ToLower(hostPart)
	if ep.host == "" {
		return ep, fmt.Errorf("invalid host or port")
	}
	if addr, err := netip.ParseAddr(ep.host); err == nil && addr.Zone() == "" {
		ep.isIP, ep.addr = true, addr
		return ep, nil
	}
	name := strings.TrimSuffix(ep.host, ".")
	if len(name) > 253 {
		return ep, fmt.Errorf("invalid hostname")
	}
	for _, label := range strings.Split(name, ".") {
		if !dnsLabelRe.MatchString(label) {
			return ep, fmt.Errorf("invalid hostname")
		}
	}
	return ep, nil
}

func netloc(host string, port int) string {
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port == 0 {
		return host
	}
	return host + ":" + strconv.Itoa(port)
}

func parseTarget(raw string) (Target, error) {
	if len(raw) > maxEntryLen {
		return Target{}, fmt.Errorf("target too long")
	}
	ep, err := parseEndpoint(raw)
	if err != nil {
		return Target{}, err
	}
	def, known := defaultPorts[ep.scheme]
	if !known || ep.path != "" || strings.ContainsAny(raw, "?#") {
		return Target{}, fmt.Errorf("invalid target URL")
	}
	host := ep.host
	if ep.isIP {
		if !Allowed(ep.addr) {
			return Target{}, errNotAllowed
		}
		host = ep.addr.Unmap().String()
	}
	port := ep.port
	if port == 0 {
		port = def
	}
	return Target{URL: ep.scheme + "://" + netloc(host, ep.port), Protocol: ep.scheme, Host: host, Port: port}, nil
}

// TargetError is one entry ParseTargetList refused.
type TargetError struct {
	// Kind is "too many" (the list is longer than MaxDevices), "malformed" or
	// "not allowed" (a literal address outside the private ranges).
	Kind string
	// Index is the entry's position, from 1, for a malformed entry.
	Index int
	// Entry is the refused entry, for an address that is not allowed. A malformed
	// entry is never kept, because it can hold a password.
	Entry string
}

// String is the web worker's message for the error, word for word: the heartbeat
// sends it, and the server shows it as it is.
func (e TargetError) String() string {
	switch e.Kind {
	case "too many":
		return fmt.Sprintf("CASHPILOT_MINERS accepts up to %d entries", MaxDevices)
	case "not allowed":
		return truncate(e.Entry+": address not allowed", maxEntryLen)
	}
	return fmt.Sprintf("Miner entry %d: expected axeos://host[:port] or cgminer://host[:port]", e.Index)
}

// ParseTargetList reads CASHPILOT_MINERS: a comma-separated list of
// axeos://host[:port] and cgminer://host[:port]. It returns the targets, without
// duplicates, and each entry it refused.
func ParseTargetList(raw string) ([]Target, []TargetError) {
	if pyStrip(raw) == "" {
		return nil, nil
	}
	entries := strings.SplitN(raw, ",", MaxDevices+1)
	if len(entries) > MaxDevices {
		return nil, []TargetError{{Kind: "too many"}}
	}
	var targets []Target
	var errs []TargetError
	type key struct {
		protocol, host string
		port           int
	}
	seen := map[key]bool{}
	for i, entry := range entries {
		entry = pyStrip(entry)
		target, err := parseTarget(entry)
		switch {
		case err == errNotAllowed:
			errs = append(errs, TargetError{Kind: "not allowed", Entry: entry})
		case err != nil:
			errs = append(errs, TargetError{Kind: "malformed", Index: i + 1})
		default:
			k := key{target.Protocol, target.Host, target.Port}
			if !seen[k] {
				seen[k] = true
				targets = append(targets, target)
			}
		}
	}
	return targets, errs
}

// ParseTargets is ParseTargetList with each error as the heartbeat sends it.
func ParseTargets(raw string) ([]Target, []string) {
	targets, errs := ParseTargetList(raw)
	var out []string
	for _, e := range errs {
		out = append(out, e.String())
	}
	return targets, out
}

// pyStrip is Python's str.strip(): it also takes the separators U+001C to U+001F,
// which Go's unicode.IsSpace leaves.
func pyStrip(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) })
}

// truncate cuts s to at most n characters, as a Python slice does.
func truncate(s string, n int) string {
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}
