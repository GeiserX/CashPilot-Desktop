// Package ipquality says how good each egress address is for earning, from
// lists this computer downloads in bulk and looks addresses up in locally.
//
// Providers pay by the address they see. A home line earns; a datacentre, VPN or
// Tor address earns little or is refused. This package gives each egress Desktop
// knows (this computer's own line, each proxy's exit) a verdict, a 0-100 score
// and the reasons, in the same shape as the CashPilotClub server's ip_score.
//
// It is a port of the server's local engine (app/ip_quality.py): the same lists,
// caps, rules and score. Desktop has only two modes, "off" and "local" (the
// default); the server's online lookups are left out, so no egress address is
// ever sent anywhere. The only requests are the bulk list downloads and the
// network table (internal/activity/ipgeo.go), and none of them runs in "off".
package ipquality

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/activity"
	"github.com/GeiserX/CashPilot-Desktop/internal/ipscore"
	"github.com/GeiserX/CashPilot-Desktop/internal/proxies"
)

// Modes.
const (
	ModeOff     = "off"
	ModeLocal   = "local"
	DefaultMode = ModeLocal
)

// Hints: what a machine says about its own line. Desktop has no such guess of
// its own today, so its callers pass "".
const (
	HintHosting     = "hosting"
	HintResidential = "residential"
)

// Mode is the setting as stored: "" and anything unknown are the default.
func Mode(value string) string {
	if strings.EqualFold(strings.TrimSpace(value), ModeOff) {
		return ModeOff
	}
	return DefaultMode
}

// ErrMode is a mode that is neither "off" nor "local".
var ErrMode = errors.New("IP checks must be off or local")

// CleanMode reads a mode typed into Settings.
func CleanMode(value string) (string, error) {
	switch v := strings.ToLower(strings.TrimSpace(value)); v {
	case ModeOff, ModeLocal:
		return v, nil
	}
	return "", ErrMode
}

// Table is the network table: the AS row of each address it knows.
// *activity.IPGeo is the one in use.
type Table interface {
	ASRows(ips []string) map[string]activity.ASRow
}

// Engine is the lists under the app's data directory and the network table.
type Engine struct {
	Dir string
	// Geo is the network table; nil reads as "no table".
	Geo Table
	// Specs are the lists; nil is Lists. A seam for tests.
	Specs []Spec
	// Transport carries the downloads; nil is http.DefaultTransport. A seam for
	// tests: the redirect rule lives in the client built around it.
	Transport http.RoundTripper
	// Now is the clock the refresh reads; nil is time.Now.
	Now func() time.Time

	mu sync.Mutex
}

func (e *Engine) specs() []Spec {
	if e.Specs != nil {
		return e.Specs
	}
	return Lists
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// ErrBusy is a refresh asked for while another runs.
var ErrBusy = errors.New("a list refresh is already running")

// Due is the ids of the lists that are missing or older than their refresh period.
func (e *Engine) Due() []string {
	var due []string
	for _, spec := range e.specs() {
		st, err := os.Stat(e.listPath(spec.ID))
		if err != nil || e.now().Sub(st.ModTime()) > spec.MaxAge {
			due = append(due, spec.ID)
		}
	}
	return due
}

// Refresh downloads and rebuilds the given lists, one run at a time. It returns
// each list's rows or error; a failed list keeps its old file, so the next check
// tries it again.
func (e *Engine) Refresh(ctx context.Context, ids []string) (map[string]int, map[string]error, error) {
	if !e.mu.TryLock() {
		return nil, nil, ErrBusy
	}
	defer e.mu.Unlock()
	rows, errs := map[string]int{}, map[string]error{}
	for _, id := range ids {
		spec, ok := e.spec(id)
		if !ok {
			continue
		}
		if ctx.Err() != nil {
			errs[id] = ctx.Err()
			continue
		}
		texts := make([]string, 0, len(spec.URLs))
		var err error
		for _, url := range spec.URLs {
			var text string
			if text, err = e.fetch(ctx, url); err != nil {
				break
			}
			texts = append(texts, text)
		}
		if err == nil {
			rows[id], err = e.Build(spec, texts)
		}
		if err != nil {
			errs[id] = err
		}
	}
	return rows, errs, nil
}

func (e *Engine) spec(id string) (Spec, bool) {
	for _, s := range e.specs() {
		if s.ID == id {
			return s, true
		}
	}
	return Spec{}, false
}

// ListStatus is what Settings shows about one list.
type ListStatus struct {
	ID         string `json:"id"`
	Source     string `json:"source"`
	Present    bool   `json:"present"`
	Rows       *int64 `json:"rows"`
	AgeSeconds *int64 `json:"ageSeconds"`
}

// Status is each list's presence, rows and age.
func (e *Engine) Status() []ListStatus {
	out := make([]ListStatus, 0, len(e.specs()))
	for _, spec := range e.specs() {
		row := ListStatus{ID: spec.ID, Source: spec.Source}
		path := e.listPath(spec.ID)
		if st, err := os.Stat(path); err == nil {
			if db, err := sql.Open("sqlite", "file:"+path+"?mode=ro"); err == nil {
				var rows string
				if db.QueryRow("SELECT v FROM meta WHERE k = 'rows'").Scan(&rows) == nil {
					n, _ := strconv.ParseInt(rows, 10, 64)
					age := int64(e.now().Sub(st.ModTime()).Seconds())
					row.Present, row.Rows, row.AgeSeconds = true, &n, &age
				}
				db.Close()
			}
		}
		out = append(out, row)
	}
	return out
}

// Local is what the lists and the table say about one address. In has one entry
// per list: true, false, or nil when that list is not downloaded, which is "not
// checked", never "clean".
type Local struct {
	ASN *ipscore.ASN
	In  map[string]*bool
}

// LocalSignals reads the lists and the table for each address. No network.
func (e *Engine) LocalSignals(ips []string) map[string]Local {
	out := make(map[string]Local, len(ips))
	var nets map[string]activity.ASRow
	if e.Geo != nil {
		nets = e.Geo.ASRows(ips)
	}
	for _, ip := range ips {
		l := Local{In: map[string]*bool{}}
		if n, ok := nets[ip]; ok {
			l.ASN = &ipscore.ASN{Number: n.ASN, Name: n.Name, Country: n.CC}
		}
		out[ip] = l
	}
	for _, spec := range e.specs() {
		path := e.listPath(spec.ID)
		var db *sql.DB
		if _, err := os.Stat(path); err == nil {
			db, _ = sql.Open("sqlite", "file:"+path+"?mode=ro")
		}
		for _, ip := range ips {
			if db == nil {
				out[ip].In[spec.ID] = nil
				continue
			}
			var asn *int64
			if a := out[ip].ASN; a != nil {
				asn = &a.Number
			}
			out[ip].In[spec.ID] = inList(db, spec.Kind, key(ip), asn)
		}
		if db != nil {
			db.Close()
		}
	}
	return out
}

// inList is whether the address (nets) or its network (asns) is on the list; nil
// when the file cannot be read.
func inList(db *sql.DB, kind, ipKey string, asn *int64) *bool {
	yes, no := true, false
	var err error
	if kind == kindNets {
		if ipKey == "" {
			return &no
		}
		var end string
		err = db.QueryRow("SELECT end FROM nets WHERE start <= ? ORDER BY start DESC LIMIT 1", ipKey).Scan(&end)
		if err == nil {
			if ipKey <= end {
				return &yes
			}
			return &no
		}
	} else {
		if asn == nil {
			return &no
		}
		var one int
		err = db.QueryRow("SELECT 1 FROM asns WHERE asn = ?", *asn).Scan(&one)
		if err == nil {
			return &yes
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return &no
	}
	return nil
}

// Scores is Score for each address, from one read of the lists: the engine's
// whole answer for a page. mode "off" reads nothing.
func (e *Engine) Scores(ips []string, mode string) map[string]ipscore.Score {
	out := make(map[string]ipscore.Score, len(ips))
	var public []string
	for _, ip := range ips {
		if mode != ModeOff && proxies.PublicIP(ip) != "" {
			public = append(public, ip)
		}
	}
	var local map[string]Local
	if len(public) > 0 {
		local = e.LocalSignals(public)
	}
	for _, ip := range ips {
		l, ok := local[ip]
		var lp *Local
		if ok {
			lp = &l
		}
		out[ip] = Score(ip, lp, "", mode)
	}
	return out
}

// hostingWords are AS-name words that usually mean a hosting network. A last
// guess only: it makes the verdict "fair", never "poor", since a word can mislead.
var hostingWords = regexp.MustCompile(`\b(HOSTING|HOSTER|CLOUD|DATA ?CENT(?:ER|RE)|DATACENTER|SERVERS?|VPS|COLO(?:CATION)?|DEDICATED|COMPUTE)\b`)

// HostingGuess is whether an AS name reads like a hosting company.
func HostingGuess(name string) bool {
	return hostingWords.MatchString(strings.NewReplacer("-", " ", "_", " ").Replace(strings.ToUpper(name)))
}

// Penalty is the points taken off 100 for each reason.
var Penalty = map[string]int{
	"tor_exit":            80,
	"hosting_list":        60,
	"worker_says_hosting": 60,
	"drop_listed":         60,
	"vpn":                 50,
	"ipsum_listed":        40,
	"hosting_guess":       35,
	"residential_asn":     20,
}

// merge is true over false over nil.
func merge(values ...*bool) *bool {
	var out *bool
	for _, v := range values {
		if v == nil {
			continue
		}
		if *v {
			t := true
			return &t
		}
		f := false
		out = &f
	}
	return out
}

func isTrue(v *bool) bool { return v != nil && *v }

func has(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func clamp(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

// round is Python's round(): halves go to the even neighbour.
func round(v float64) int { return int(math.RoundToEven(v)) }

// Score is the score of one address. Pure: local is what LocalSignals read for
// it (nil for nothing), hint what its machine says about its own line ("" for
// none) and mode the IP checks setting.
func Score(ip string, local *Local, hint, mode string) ipscore.Score {
	addr := proxies.PublicIP(ip)
	out := ipscore.Score{IP: addr, Verdict: ipscore.Unknown, IPType: ipscore.TypeUnknown, Reasons: []string{}, Mode: Mode(mode), State: ipscore.Off}
	if out.Mode == ModeOff {
		return out
	}
	if addr == "" {
		out.State = ipscore.NotPublic
		return out
	}
	if local == nil {
		local = &Local{}
	}
	in := local.In
	asn := local.ASN
	out.ASN = asn

	tor := in["tor"]
	vpn := merge(in["vpn"], in["vpn_asn"])
	hostingListed := merge(in["dc"], in["dc_asn"])
	drop := merge(in["drop"], in["drop_asn"])
	ipsum := in["ipsum"]
	anonymous := isTrue(tor) || isTrue(vpn)

	reasons := []string{}
	ipType := ipscore.TypeUnknown
	if isTrue(tor) {
		reasons = append(reasons, "tor_exit")
	}
	if isTrue(vpn) {
		reasons = append(reasons, "vpn")
	}
	// The type: the first rule that matches wins.
	switch {
	case isTrue(hostingListed):
		ipType = ipscore.Hosting
		reasons = append(reasons, "hosting_list")
	case hint == HintHosting:
		ipType = ipscore.Hosting
		reasons = append(reasons, "worker_says_hosting")
	case hint == HintResidential && asn != nil && !anonymous:
		ipType = ipscore.Residential
		reasons = append(reasons, "worker_says_residential")
	case asn != nil && HostingGuess(asn.Name):
		ipType = ipscore.Hosting
		reasons = append(reasons, "hosting_guess")
	case asn != nil && !anonymous:
		// A network on no hosting list reads as a home provider: a likely home
		// line, not a confirmed one.
		ipType = ipscore.Residential
		reasons = append(reasons, "residential_asn")
	}
	if isTrue(tor) && ipType == ipscore.TypeUnknown {
		ipType = ipscore.Hosting
	}
	if isTrue(drop) {
		reasons = append(reasons, "drop_listed")
	}
	if isTrue(ipsum) {
		reasons = append(reasons, "ipsum_listed")
	}

	hosting := hostingListed
	switch {
	case has(reasons, "worker_says_hosting"):
		t := true
		hosting = &t
	case has(reasons, "hosting_guess"):
		// A name is not proof: neither a yes nor a no.
		hosting = nil
	}
	out.Flags = ipscore.Flags{Hosting: hosting, VPN: vpn, Proxy: nil, Tor: tor, Abuse: merge(drop, ipsum)}

	poor := isTrue(tor) || isTrue(vpn) || isTrue(drop) || isTrue(ipsum) || has(reasons, "hosting_list") || has(reasons, "worker_says_hosting")
	var verdict string
	switch {
	case ipType == ipscore.TypeUnknown && len(reasons) == 0:
		verdict = ipscore.Unknown
		reasons = []string{"no_data"}
	case poor:
		verdict = ipscore.Poor
	case len(reasons) == 1 && reasons[0] == "worker_says_residential":
		verdict = ipscore.Good
	default:
		verdict = ipscore.Fair
	}

	if verdict != ipscore.Unknown {
		raw := 100
		for _, r := range reasons {
			raw -= Penalty[r]
		}
		var n int
		switch verdict {
		case ipscore.Good:
			n = int(clamp(float64(raw), 70, 100))
		case ipscore.Fair:
			n = 40 + round(29*clamp(float64(raw)/100, 0, 1))
		default:
			n = round(39 * clamp(float64(raw+100)/200, 0, 1))
		}
		out.Score = &n
	}
	out.Verdict, out.IPType, out.Reasons, out.State = verdict, ipType, reasons, ipscore.LocalOnly
	return out
}
