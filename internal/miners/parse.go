package miners

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Device is one miner's latest reading, in the heartbeat's public schema. A nil
// field is unknown and is drawn blank, never as zero.
type Device struct {
	Target          string   `json:"target"`
	Protocol        string   `json:"protocol"`
	OK              bool     `json:"ok"`
	Error           *string  `json:"error"`
	ReadAt          string   `json:"read_at"`
	HashrateGHS     *float64 `json:"hashrate_ghs"`
	HashrateAvgGHS  *float64 `json:"hashrate_avg_ghs"`
	Watts           *float64 `json:"watts"`
	TempC           *float64 `json:"temp_c"`
	VRTempC         *float64 `json:"vr_temp_c"`
	BestDiff        *float64 `json:"best_diff"`
	BestSessionDiff *float64 `json:"best_session_diff"`
	UptimeS         *int64   `json:"uptime_s"`
	Model           *string  `json:"model"`
	Firmware        *string  `json:"firmware"`
	PoolURL         *string  `json:"pool_url"`
	PoolUser        *string  `json:"pool_user"`
}

// Snapshot is every miner one computer reads, as its heartbeat sends it in
// system_info.miners. ReadAt is nil before the first read.
type Snapshot struct {
	ReadAt  *string  `json:"read_at"`
	Errors  []string `json:"errors"`
	Devices []Device `json:"devices"`
}

type bounds struct{ min, max float64 }

var (
	rateBounds = bounds{0, 1e6}
	diffBounds = bounds{0, 1e21}
	tempBounds = bounds{-40, 150}
	wattBounds = bounds{0, 20_000}
)

// The error messages a row may carry. Anything else becomes "unreachable".
var knownErrors = map[string]bool{
	"unreachable": true, "timed out": true, "refused (401)": true, "not JSON": true,
	"too large": true, "address not allowed": true, "no figures": true,
}

var (
	httpErrorRe  = regexp.MustCompile(`^HTTP [1-5][0-9]{2}$`)
	difficultyRe = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([kMGTPE]?)$`)
	diffScale    = map[string]float64{"": 1, "k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15, "E": 1e18}
)

// decodeObject reads one JSON object, numbers kept as json.Number so an integer
// and a float stay apart, as Python's json keeps them.
func decodeObject(body []byte) (map[string]any, error) {
	// Python's json takes bytes that start with a UTF-8 byte order mark.
	body = bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, readError("not JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, readError("not JSON")
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, readError("not JSON")
	}
	return obj, nil
}

// float is a JSON number as a float64. A bool, a string or a number that does not
// fit is not a number.
func float(value any) (float64, bool) {
	switch v := value.(type) {
	case json.Number:
		f, err := strconv.ParseFloat(string(v), 64)
		return f, err == nil
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	}
	return 0, false
}

func number(value any, b bounds) *float64 {
	f, ok := float(value)
	if !ok || math.IsNaN(f) || f < b.min || f > b.max {
		return nil
	}
	// A JSON integer is compared exactly, as Python compares an int: one just past
	// a bound must not round onto it.
	if n, isNum := value.(json.Number); isNum && !strings.ContainsAny(string(n), ".eE") {
		exact, ok := new(big.Int).SetString(string(n), 10)
		if !ok {
			return nil
		}
		v := new(big.Float).SetInt(exact)
		if v.Cmp(big.NewFloat(b.min)) < 0 || v.Cmp(big.NewFloat(b.max)) > 0 {
			return nil
		}
	}
	return &f
}

// integer is a JSON integer: digits only, as Python's type(value) is int.
func integer(value any) (int64, bool) {
	switch v := value.(type) {
	case json.Number:
		if strings.ContainsAny(string(v), ".eE") {
			return 0, false
		}
		n, err := strconv.ParseInt(string(v), 10, 64)
		return n, err == nil
	case int:
		return int64(v), true
	case int64:
		return v, true
	}
	return 0, false
}

func text(value any, limit int) *string {
	s, ok := value.(string)
	if !ok {
		return nil
	}
	s = pyStrip(truncate(s, limit))
	if !printable(s) {
		return nil
	}
	return &s
}

func difficulty(value any) *float64 {
	if s, ok := value.(string); ok && len([]rune(s)) <= 40 {
		if m := difficultyRe.FindStringSubmatch(pyStrip(s)); m != nil {
			f, _ := strconv.ParseFloat(m[1], 64)
			value = f * diffScale[m[2]]
		}
	}
	return number(value, diffBounds)
}

// poolURL keeps a pool's scheme, host and port, and drops any path or query. A URL
// with a user in it is refused whole, as the web's _pool_url does, so the pool shows
// blank. port is used when the URL itself names none.
func poolURL(value any, port any) *string {
	s, ok := value.(string)
	if !ok || s == "" || len([]rune(s)) > 200 {
		return nil
	}
	if !strings.Contains(s, "://") {
		s = "stratum+tcp://" + s
	}
	ep, err := parseEndpoint(s)
	if err != nil {
		return nil
	}
	p := ep.port
	if !ep.hasPort {
		n, isInt := integer(port)
		if !isInt || n < 1 || n > 65535 {
			return nil
		}
		p = int(n)
	}
	result := ep.scheme + "://" + netloc(ep.host, p)
	if len([]rune(result)) > 200 {
		return nil
	}
	return &result
}

// isOne is Python's value == 1: the number one, or true.
func isOne(value any) bool {
	if b, ok := value.(bool); ok {
		return b
	}
	f, ok := float(value)
	return ok && f == 1
}

func get(m map[string]any, key string) any {
	if m == nil {
		return nil
	}
	return m[key]
}

// ParseAxeOS picks the reading out of an AxeOS /api/system/info answer.
func ParseAxeOS(info map[string]any) map[string]any {
	prefix := "stratum"
	if isOne(info["isUsingFallbackStratum"]) {
		prefix = "fallbackStratum"
	}
	rate, has1m := info["hashRate_1m"]
	if !has1m {
		rate = info["hashRate"]
	}
	return map[string]any{
		"hashrate_ghs":      rate,
		"hashrate_avg_ghs":  info["hashRate_1h"],
		"watts":             info["power"],
		"temp_c":            info["temp"],
		"vr_temp_c":         info["vrTemp"],
		"best_diff":         ptrValue(difficulty(info["bestDiff"])),
		"best_session_diff": ptrValue(difficulty(info["bestSessionDiff"])),
		"uptime_s":          info["uptimeSeconds"],
		"model":             info["ASICModel"],
		"firmware":          info["version"],
		"pool_url":          ptrValue(poolURL(info[prefix+"URL"], info[prefix+"Port"])),
		"pool_user":         info[prefix+"User"],
	}
}

func ptrValue[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func firstRecord(records any) map[string]any {
	list, ok := records.([]any)
	if !ok || len(list) == 0 {
		return map[string]any{}
	}
	first, ok := list[0].(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return first
}

// hashrate is the first of keys with a usable figure, in GH/s. A key starting with
// MHS is in MH/s.
func hashrate(record map[string]any, keys ...string) any {
	for _, key := range keys {
		scale := 1.0
		if strings.HasPrefix(key, "MHS") {
			scale = 1000
		}
		if n := number(record[key], bounds{0, 1e6 * scale}); n != nil {
			return *n / scale
		}
	}
	return nil
}

// ParseCGMiner picks the reading out of a cgminer summary answer, and the pool out
// of its pools answer when there is one.
func ParseCGMiner(summary, pools map[string]any) map[string]any {
	stats := firstRecord(summary["SUMMARY"])
	status := firstRecord(summary["STATUS"])
	var connected []map[string]any
	if entries, ok := get(pools, "POOLS").([]any); ok {
		for _, entry := range entries {
			if p, ok := entry.(map[string]any); ok {
				if active, ok := p["Stratum Active"].(bool); ok && active {
					connected = append(connected, p)
				}
			}
		}
	}
	// Load-balance mode keeps several pools connected at once. Naming one of them
	// as the pool would be a guess, so show a pool only when it is alone.
	active := map[string]any{}
	if len(connected) == 1 {
		active = connected[0]
	}
	return map[string]any{
		"hashrate_ghs":     hashrate(stats, "MHS 1m", "MHS 5s", "GHS 5s"),
		"hashrate_avg_ghs": hashrate(stats, "MHS av", "GHS av"),
		"watts":            stats["Power"],
		"temp_c":           stats["Temperature"],
		"best_diff":        stats["Best Share"],
		"uptime_s":         stats["Elapsed"],
		"firmware":         status["Description"],
		"pool_url":         ptrValue(poolURL(active["URL"], nil)),
		"pool_user":        active["User"],
	}
}

// FormatTime writes t as the snapshot's times are written.
func FormatTime(t time.Time) string { return pyISO(t) }

// pyISO writes t as Python's datetime.isoformat does for a UTC time.
func pyISO(t time.Time) string {
	t = t.UTC()
	if t.Nanosecond()/1000 != 0 {
		return t.Format("2006-01-02T15:04:05.000000") + "+00:00"
	}
	return t.Format("2006-01-02T15:04:05") + "+00:00"
}

// timestamp keeps an ISO 8601 time that names its offset, in UTC.
func timestamp(value any) *string {
	s, ok := value.(string)
	if !ok || len([]rune(s)) > 40 {
		return nil
	}
	for _, layout := range []string{
		time.RFC3339Nano, "2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02T15:04:05.999999999-0700", "2006-01-02 15:04:05.999999999-0700",
	} {
		// Python's datetime has no year 0.
		if t, err := time.Parse(layout, s); err == nil && t.Year() >= 1 {
			out := pyISO(t)
			return &out
		}
	}
	return nil
}

// SanitizeRow keeps one reading's public fields, or returns nil for a row that
// names no allowed target or no time. A failed read keeps no figure.
func SanitizeRow(row map[string]any) *Device {
	if row == nil {
		return nil
	}
	targetRaw, isString := row["target"].(string)
	ok, isBool := row["ok"].(bool)
	if !isString || !isBool {
		return nil
	}
	target, err := parseTarget(targetRaw)
	if err != nil {
		return nil
	}
	readAt := timestamp(row["read_at"])
	if protocol, _ := row["protocol"].(string); protocol != target.Protocol || readAt == nil {
		return nil
	}
	d := Device{Target: target.URL, Protocol: target.Protocol, ReadAt: *readAt}
	figures := []struct {
		dst **float64
		key string
		b   bounds
	}{
		{&d.HashrateGHS, "hashrate_ghs", rateBounds},
		{&d.HashrateAvgGHS, "hashrate_avg_ghs", rateBounds},
		{&d.Watts, "watts", wattBounds},
		{&d.TempC, "temp_c", tempBounds},
		{&d.VRTempC, "vr_temp_c", tempBounds},
		{&d.BestDiff, "best_diff", diffBounds},
		{&d.BestSessionDiff, "best_session_diff", diffBounds},
	}
	hasFigure := false
	for _, f := range figures {
		*f.dst = number(row[f.key], f.b)
		hasFigure = hasFigure || *f.dst != nil
	}
	d.OK = ok && hasFigure
	if !d.OK {
		for _, f := range figures {
			*f.dst = nil
		}
		msg, _ := row["error"].(string)
		if ok {
			msg = "no figures"
		}
		if !knownErrors[msg] && !httpErrorRe.MatchString(msg) {
			msg = "unreachable"
		}
		d.Error = &msg
		return &d
	}
	if n, isInt := integer(row["uptime_s"]); isInt && n >= 0 && n <= 1_000_000_000 {
		d.UptimeS = &n
	}
	d.Model = text(row["model"], 64)
	d.Firmware = text(row["firmware"], 64)
	d.PoolURL = poolURL(row["pool_url"], nil)
	d.PoolUser = text(row["pool_user"], 128)
	return &d
}

// SanitizeSnapshot keeps the public part of a heartbeat's system_info.miners, or
// returns nil when it is not an object. At most MaxDevices rows and errors are
// kept, one row per target.
func SanitizeSnapshot(raw json.RawMessage) *Snapshot {
	obj, err := decodeObject(raw)
	if err != nil {
		return nil
	}
	snap := &Snapshot{ReadAt: timestamp(obj["read_at"]), Errors: []string{}, Devices: []Device{}}
	if devices, ok := obj["devices"].([]any); ok {
		seen := map[string]bool{}
		for i, item := range devices {
			if i == MaxDevices {
				break
			}
			m, _ := item.(map[string]any)
			if row := SanitizeRow(m); row != nil && !seen[row.Target] {
				seen[row.Target] = true
				snap.Devices = append(snap.Devices, *row)
			}
		}
	}
	if errs, ok := obj["errors"].([]any); ok {
		for i, item := range errs {
			if i == MaxDevices {
				break
			}
			if s := text(item, 200); s != nil && *s != "" {
				snap.Errors = append(snap.Errors, *s)
			}
		}
	}
	return snap
}
