package miners

// These tests port the web worker's tests/test_miner_read.py, so the two readers
// stay one schema. Every address, pool and user below is invented.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const stamp = "2026-11-25T12:00:00Z"

func obj(t *testing.T, s string) map[string]any {
	t.Helper()
	m, err := decodeObject([]byte(s))
	if err != nil {
		t.Fatalf("decode %s: %v", s, err)
	}
	return m
}

// sanitized runs a parser's output through SanitizeRow, the way ReadAll does.
func sanitized(t *testing.T, figures map[string]any) Device {
	t.Helper()
	row := map[string]any{"target": "axeos://10.0.0.4", "protocol": "axeos", "ok": true, "read_at": stamp}
	for k, v := range figures {
		row[k] = v
	}
	d := SanitizeRow(row)
	if d == nil {
		t.Fatal("row dropped")
	}
	return *d
}

func f(v float64) *float64 { return &v }
func s(v string) *string   { return &v }

func eqF(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func eqS(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func show[T any](p *T) string {
	if p == nil {
		return "nil"
	}
	return fmt.Sprint(*p)
}

func TestAxeOSPrefersOneMinuteRateAndActiveFallbackPool(t *testing.T) {
	d := sanitized(t, ParseAxeOS(obj(t, `{
		"hashRate": 1000, "hashRate_1m": 950, "hashRate_1h": 900, "power": 17.5,
		"temp": 59.875, "vrTemp": 71.5, "bestDiff": 483000, "bestSessionDiff": "1.2M",
		"uptimeSeconds": 4, "version": "v2.12", "ASICModel": "BM1368",
		"stratumURL": "primary.example", "stratumPort": 3333, "isUsingFallbackStratum": 1,
		"fallbackStratumURL": "backup.example", "fallbackStratumPort": 4444, "fallbackStratumUser": "fixture"}`)))
	checks := []struct {
		name      string
		got, want *float64
	}{
		{"hashrate", d.HashrateGHS, f(950)}, {"avg", d.HashrateAvgGHS, f(900)}, {"watts", d.Watts, f(17.5)},
		{"temp", d.TempC, f(59.875)}, {"vr", d.VRTempC, f(71.5)}, {"best", d.BestDiff, f(483000)},
		{"session", d.BestSessionDiff, f(1_200_000)},
	}
	for _, c := range checks {
		if !eqF(c.got, c.want) {
			t.Errorf("%s = %s, want %s", c.name, show(c.got), show(c.want))
		}
	}
	if d.UptimeS == nil || *d.UptimeS != 4 {
		t.Errorf("uptime = %s", show(d.UptimeS))
	}
	if !eqS(d.Firmware, s("v2.12")) || !eqS(d.Model, s("BM1368")) || !eqS(d.PoolUser, s("fixture")) {
		t.Errorf("text fields = %s %s %s", show(d.Firmware), show(d.Model), show(d.PoolUser))
	}
	if !eqS(d.PoolURL, s("stratum+tcp://backup.example:4444")) {
		t.Errorf("pool = %s", show(d.PoolURL))
	}
}

func TestLegacyAxeOSAndNerdQAxeUseRawGHSWithoutAnAverage(t *testing.T) {
	for _, c := range []struct {
		model string
		rate  string
		want  float64
	}{{"BM1368", "1000", 1000}, {"BM1370", "4817.5", 4817.5}} {
		d := sanitized(t, ParseAxeOS(obj(t, `{"ASICModel":"`+c.model+`","hashRate":`+c.rate+`,"bestDiff":"483k","temp":67.0}`)))
		if !eqF(d.HashrateGHS, f(c.want)) || d.HashrateAvgGHS != nil || !eqF(d.BestDiff, f(483000)) || !eqF(d.TempC, f(67)) {
			t.Errorf("%s: %s %s %s %s", c.model, show(d.HashrateGHS), show(d.HashrateAvgGHS), show(d.BestDiff), show(d.TempC))
		}
	}
}

func TestStockAntminerLeavesWattsUnknownAndUsesActivePool(t *testing.T) {
	summary := obj(t, `{"SUMMARY":[{"GHS 5s":110566.89,"GHS av":111834.85,"Best Share":12904207043,"Elapsed":50474}]}`)
	pools := obj(t, `{"POOLS":[{"URL":"stratum+tcp://standby.example:700","Stratum Active":false},
		{"URL":"stratum+tcp://pool.example:700","Stratum Active":true,"User":"fixture"}]}`)
	d := sanitized(t, ParseCGMiner(summary, pools))
	if !eqF(d.HashrateGHS, f(110566.89)) || !eqF(d.HashrateAvgGHS, f(111834.85)) || !eqF(d.BestDiff, f(12904207043)) {
		t.Errorf("figures %s %s %s", show(d.HashrateGHS), show(d.HashrateAvgGHS), show(d.BestDiff))
	}
	if d.Watts != nil || d.TempC != nil {
		t.Errorf("watts %s temp %s, want unknown", show(d.Watts), show(d.TempC))
	}
	if !eqS(d.PoolURL, s("stratum+tcp://pool.example:700")) || !eqS(d.PoolUser, s("fixture")) {
		t.Errorf("pool %s user %s", show(d.PoolURL), show(d.PoolUser))
	}
	standbyOnly := obj(t, `{"POOLS":[{"URL":"stratum+tcp://standby.example:700","Stratum Active":false}]}`)
	if got := ParseCGMiner(summary, standbyOnly)["pool_url"]; got != nil {
		t.Errorf("standby pool named: %v", got)
	}
}

func TestLoadBalancedCGMinerNamesNoSinglePool(t *testing.T) {
	pools := obj(t, `{"POOLS":[{"URL":"stratum+tcp://first.example:700","Stratum Active":true,"User":"first"},
		{"URL":"stratum+tcp://second.example:700","Stratum Active":true,"User":"second"}]}`)
	got := ParseCGMiner(obj(t, `{"SUMMARY":[{"GHS 5s":100.0}]}`), pools)
	if got["pool_url"] != nil || got["pool_user"] != nil || got["hashrate_ghs"] != 100.0 {
		t.Errorf("got %v", got)
	}
}

func TestAvalonAverageAndWhatsminerV2Summary(t *testing.T) {
	avalon := ParseCGMiner(obj(t, `{"SUMMARY":[{"MHS av":44539601.86,"MHS 5s":0.0,"MHS 1m":0.0}]}`), nil)
	if avg := avalon["hashrate_avg_ghs"].(float64); avg < 44539.60185 || avg > 44539.60187 {
		t.Errorf("avalon avg = %v", avg)
	}
	if avalon["hashrate_ghs"] != 0.0 {
		t.Errorf("avalon rate = %v", avalon["hashrate_ghs"])
	}
	w := sanitized(t, ParseCGMiner(obj(t, `{"SUMMARY":[{"MHS 1m":65536000,"MHS 5s":99000,"Power":3140,"Temperature":71}]}`), nil))
	if !eqF(w.HashrateGHS, f(65536)) || !eqF(w.Watts, f(3140)) || !eqF(w.TempC, f(71)) {
		t.Errorf("whatsminer %s %s %s", show(w.HashrateGHS), show(w.Watts), show(w.TempC))
	}
}

func TestTargetsAcceptPrivateEndpointsAndDeduplicate(t *testing.T) {
	targets, errs := ParseTargets(" axeos://192.168.1.50, cgminer://10.0.0.7:4028, axeos://[fd25::aa]:8080," +
		"axeos://[::ffff:192.168.1.50]:80,cgminer://unit.local. ")
	if len(errs) != 0 {
		t.Fatalf("errors: %v", errs)
	}
	var got []string
	for _, tg := range targets {
		got = append(got, tg.Host+" "+strconv.Itoa(tg.Port))
	}
	want := []string{"192.168.1.50 80", "10.0.0.7 4028", "fd25::aa 8080", "unit.local. 4028"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("targets = %v, want %v", got, want)
	}
	if targets[2].URL != "axeos://[fd25::aa]:8080" || targets[0].URL != "axeos://192.168.1.50" {
		t.Errorf("urls = %q %q", targets[0].URL, targets[2].URL)
	}
	if u, _ := ParseTargets("AXEOS://10.0.0.9"); len(u) != 1 || u[0].URL != "axeos://10.0.0.9" {
		t.Errorf("upper-case scheme: %v", u)
	}
}

func TestBadTargetConfigHasAnErrorWithoutLeakingAPassword(t *testing.T) {
	for _, raw := range []string{
		"192.168.1.50",
		"http://192.168.1.50",
		// Built at run time, so the source holds no URL that looks like a login.
		"axeos://name:" + "fixture-secret" + "@10.0.0.1",
		"axeos://10.0.0.1/",
		"axeos://10.0.0.1?",
		"axeos://10.0.0.1#",
		"axeos://10.0.0.1:0",
		"axeos://10.0.0.1:65536",
		"axeos://[fd00::1]junk:80",
		"axeos://[10.0.0.1]",
		"axeos://unit.local..",
		"axeos://10.0.0.1\n:80",
		"axeos://10.0.\t0.1",
		"axeos:10.0.0.1",
		"axeos://" + strings.Repeat("a", 200),
		strings.TrimSuffix(strings.Repeat("axeos://10.0.0.1,", 65), ","),
	} {
		targets, errs := ParseTargets(raw)
		if len(targets) != 0 || len(errs) == 0 || strings.Contains(strings.Join(errs, " "), "fixture-secret") {
			t.Errorf("%q: targets %v errors %v", raw, targets, errs)
		}
	}
}

func TestOutOfScopeLiteralNeverBecomesATarget(t *testing.T) {
	for _, host := range []string{
		"127.0.0.1", "0.0.0.0", "169.254.169.254", "100.64.1.1", "8.8.8.8", "224.0.0.1",
		"[::1]", "[fe80::1]", "[fd00:ec2::254]", "[::ffff:8.8.8.8]",
	} {
		targets, errs := ParseTargets("axeos://" + host)
		if len(targets) != 0 || len(errs) != 1 || errs[0] != "axeos://"+host+": address not allowed" {
			t.Errorf("%s: %v %v", host, targets, errs)
		}
	}
	if Allowed(netip.MustParseAddr("::ffff:127.0.0.1")) {
		t.Error("loopback mapped into IPv6 is allowed")
	}
}

func addrs(list ...string) []netip.Addr {
	out := make([]netip.Addr, len(list))
	for i, a := range list {
		out[i] = netip.MustParseAddr(a)
	}
	return out
}

func mustTargets(t *testing.T, raw string) []Target {
	t.Helper()
	targets, errs := ParseTargets(raw)
	if len(errs) != 0 {
		t.Fatalf("%s: %v", raw, errs)
	}
	return targets
}

func TestDNSChecksEveryAddressAndPassesOnlyThePinnedIP(t *testing.T) {
	var mu sync.Mutex
	var reads []string
	r := Reader{
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "broken.local":
				return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
			case "unit.local":
				return addrs("192.168.1.15", "8.8.8.8"), nil
			}
			return addrs("192.168.1.16"), nil
		},
		AxeOS: func(_ context.Context, ip string, port int) (map[string]any, error) {
			mu.Lock()
			defer mu.Unlock()
			reads = append(reads, ip+":"+strconv.Itoa(port))
			return map[string]any{"hashRate": json.Number("1000")}, nil
		},
	}
	devices := r.ReadAll(context.Background(), mustTargets(t, "axeos://unit.local,axeos://broken.local,axeos://second.local")).Devices
	if *devices[0].Error != "address not allowed" || *devices[1].Error != "unreachable" || !eqF(devices[2].HashrateGHS, f(1000)) {
		t.Errorf("devices = %s %s %s", show(devices[0].Error), show(devices[1].Error), show(devices[2].HashrateGHS))
	}
	if strings.Join(reads, ",") != "192.168.1.16:80" {
		t.Errorf("reads = %v", reads)
	}
}

func TestOneReadingForAliasesOfTheSameEndpoint(t *testing.T) {
	r := Reader{
		Resolve: func(context.Context, string) ([]netip.Addr, error) { return addrs("192.168.1.16"), nil },
		AxeOS: func(context.Context, string, int) (map[string]any, error) {
			return map[string]any{"power": json.Number("10")}, nil
		},
	}
	var got []string
	for _, d := range r.ReadAll(context.Background(), mustTargets(t, "axeos://unit.local,axeos://192.168.1.16,axeos://unit.local:8080")).Devices {
		got = append(got, d.Target)
	}
	if strings.Join(got, ",") != "axeos://unit.local,axeos://unit.local:8080" {
		t.Errorf("targets = %v", got)
	}
}

func TestANameFallsBackToItsNextPrivateAddress(t *testing.T) {
	r := Reader{
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			if host == "unit.local" {
				return addrs("fd25::16", "192.168.1.16"), nil
			}
			return addrs(host), nil
		},
		AxeOS: func(_ context.Context, ip string, _ int) (map[string]any, error) {
			if ip == "fd25::16" {
				return nil, &net.OpError{Op: "dial", Err: syscall.EHOSTUNREACH}
			}
			return map[string]any{"hashRate": json.Number("1000")}, nil
		},
	}
	devices := r.ReadAll(context.Background(), mustTargets(t, "axeos://unit.local,axeos://192.168.1.16")).Devices
	// The name answered on its IPv4 address, so the literal is the same miner.
	if len(devices) != 1 || devices[0].Target != "axeos://unit.local" || !devices[0].OK || !eqF(devices[0].HashrateGHS, f(1000)) {
		t.Errorf("devices = %+v", devices)
	}
}

func TestTryingAddressesStopsAtTheReadBudget(t *testing.T) {
	var tried []string
	r := Reader{
		Budget: 50 * time.Millisecond,
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return addrs("10.0.0.1", "10.0.0.2", "10.0.0.3"), nil
		},
		CGMiner: func(ctx context.Context, ip string, _ int, _ string) (map[string]any, error) {
			tried = append(tried, ip)
			if ip == "10.0.0.1" {
				return nil, &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
			}
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	d := r.ReadAll(context.Background(), mustTargets(t, "cgminer://unit.local")).Devices[0]
	if d.OK || show(d.Error) != "timed out" {
		t.Errorf("ok %v error %s", d.OK, show(d.Error))
	}
	if strings.Join(tried, ",") != "10.0.0.1,10.0.0.2" {
		t.Errorf("tried = %v", tried)
	}
}

func TestOptionalPoolsTimeoutKeepsCGMinerSummary(t *testing.T) {
	var commands []string
	r := Reader{
		Resolve: func(context.Context, string) ([]netip.Addr, error) { return addrs("10.0.0.8"), nil },
		CGMiner: func(_ context.Context, _ string, _ int, command string) (map[string]any, error) {
			commands = append(commands, command)
			if command == "pools" {
				return nil, context.DeadlineExceeded
			}
			return obj(t, `{"SUMMARY":[{"GHS 5s":110566.89}]}`), nil
		},
	}
	d := r.ReadAll(context.Background(), mustTargets(t, "cgminer://10.0.0.8")).Devices[0]
	if !eqF(d.HashrateGHS, f(110566.89)) || d.PoolURL != nil {
		t.Errorf("rate %s pool %s", show(d.HashrateGHS), show(d.PoolURL))
	}
	if strings.Join(commands, ",") != "summary,pools" {
		t.Errorf("commands = %v", commands)
	}
}

func sample(fields map[string]any) map[string]any {
	row := map[string]any{"target": "axeos://10.0.0.4", "protocol": "axeos", "ok": true, "read_at": stamp, "temp_c": json.Number("55")}
	for k, v := range fields {
		row[k] = v
	}
	return row
}

func TestSchemaDropsPrivateAndNonfiniteFieldsAndCapsRows(t *testing.T) {
	row := `{"target":"axeos://10.0.0.%d","protocol":"axeos","ok":true,"read_at":"` + stamp + `","temp_c":55,
		"ssid":"fixture","macAddr":"fixture","coinbaseOutputs":[{"address":"fixture"}],
		"watts":-5,"hashrate_ghs":1e999,"hashrate_avg_ghs":"abc","vr_temp_c":true,
		"model":"` + strings.Repeat("x", 100) + `","firmware":"bad\nversion","pool_user":"` + strings.Repeat("u", 160) + `",
		"pool_url":"stratum+tcp://POOL.example:4444/path?secret=fixture","uptime_s":0}`
	var devices, errs []string
	for i := 1; i <= 70; i++ {
		devices = append(devices, fmt.Sprintf(row, i))
		errs = append(errs, `"`+strings.Repeat("x", 300)+`"`)
	}
	snap := SanitizeSnapshot(json.RawMessage(`{"devices":[` + strings.Join(devices, ",") + `],"errors":[` + strings.Join(errs, ",") + `]}`))
	if len(snap.Devices) != 64 || len(snap.Errors) != 64 || len(snap.Errors[0]) != 200 {
		t.Fatalf("devices %d errors %d first error %d", len(snap.Devices), len(snap.Errors), len(snap.Errors[0]))
	}
	d := snap.Devices[0]
	out, _ := json.Marshal(d)
	for _, private := range []string{"ssid", "macAddr", "coinbaseOutputs", "secret"} {
		if strings.Contains(string(out), private) {
			t.Errorf("%s kept: %s", private, out)
		}
	}
	if d.Watts != nil || d.HashrateGHS != nil || d.HashrateAvgGHS != nil || d.VRTempC != nil || d.Firmware != nil {
		t.Errorf("bad figures kept: %s", out)
	}
	if show(d.PoolURL) != "stratum+tcp://pool.example:4444" || len(*d.Model) != 64 || len(*d.PoolUser) != 128 || d.UptimeS == nil || *d.UptimeS != 0 {
		t.Errorf("kept fields wrong: %s", out)
	}
	one := fmt.Sprintf(row, 4)
	if n := len(SanitizeSnapshot(json.RawMessage(`{"devices":[` + one + `,` + one + `]}`)).Devices); n != 1 {
		t.Errorf("duplicate target kept %d rows", n)
	}
}

func TestBadRowsAreDroppedAndFailedReadsCannotClaimFigures(t *testing.T) {
	if SanitizeSnapshot(json.RawMessage(`null`)) != nil || SanitizeSnapshot(json.RawMessage(`[]`)) != nil {
		t.Error("a snapshot that is not an object was kept")
	}
	for name, row := range map[string]map[string]any{
		"bad time":       sample(map[string]any{"read_at": "yesterday"}),
		"naive time":     sample(map[string]any{"read_at": "2026-11-25T12:00:00"}),
		"wrong protocol": sample(map[string]any{"protocol": "cgminer"}),
		"public target":  sample(map[string]any{"target": "axeos://8.8.8.8"}),
		"string ok":      sample(map[string]any{"ok": "false"}),
	} {
		if SanitizeRow(row) != nil {
			t.Errorf("%s: row kept", name)
		}
	}
	failure := SanitizeRow(sample(map[string]any{"ok": false, "error": "timed out", "watts": json.Number("10"), "pool_user": "fixture"}))
	if failure.OK || show(failure.Error) != "timed out" || failure.Watts != nil || failure.TempC != nil || failure.PoolUser != nil {
		t.Errorf("failure = %+v", failure)
	}
	if got := SanitizeRow(sample(map[string]any{"ok": false, "error": "<script>"})); show(got.Error) != "unreachable" {
		t.Errorf("unknown error kept: %s", show(got.Error))
	}
	if got := SanitizeRow(sample(map[string]any{"ok": false, "error": "HTTP 503"})); show(got.Error) != "HTTP 503" {
		t.Errorf("HTTP error = %s", show(got.Error))
	}
	if got := SanitizeRow(sample(map[string]any{"temp_c": nil})); show(got.Error) != "no figures" || got.OK {
		t.Errorf("no figures = %+v", got)
	}
	if got := SanitizeRow(sample(map[string]any{"watts": json.Number("0")})); !eqF(got.Watts, f(0)) {
		t.Errorf("zero watts = %s", show(got.Watts))
	}
	if got := SanitizeRow(sample(map[string]any{"uptime_s": json.Number("4.0")})); got.UptimeS != nil {
		t.Errorf("float uptime kept: %d", *got.UptimeS)
	}
	if got := SanitizeRow(sample(map[string]any{"read_at": "2026-11-25T13:00:00.5+01:00"})); got.ReadAt != "2026-11-25T12:00:00.500000+00:00" {
		t.Errorf("read_at = %s", got.ReadAt)
	}
}

func TestAxeOSReadNeverRedirectsOrReadsOversizedBodies(t *testing.T) {
	defer func(old int) { maxBytes = old }(maxBytes)
	maxBytes = 64
	for _, c := range []struct {
		status int
		body   string
		want   string
	}{
		{401, "", "refused (401)"},
		{302, "", "HTTP 302"},
		{200, strings.Repeat("x", 65), "too large"},
		{200, "not-json", "not JSON"},
		{200, "[]", "not JSON"},
	} {
		var paths []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.Path+" "+r.Header.Get("Accept-Encoding"))
			w.Header().Set("Location", "http://elsewhere.invalid/")
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		port, _ := strconv.Atoi(srv.URL[strings.LastIndexByte(srv.URL, ':')+1:])
		_, err := AxeOSGet(context.Background(), "127.0.0.1", port)
		srv.Close()
		var known readError
		if !errors.As(err, &known) || string(known) != c.want {
			t.Errorf("%d %q: err %v, want %s", c.status, c.body, err, c.want)
		}
		if strings.Join(paths, ",") != "/api/system/info identity" {
			t.Errorf("%d: requests %v", c.status, paths)
		}
	}
}

func TestAxeOSReadReturnsTheObject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"hashRate": 1000}`))
	}))
	defer srv.Close()
	port, _ := strconv.Atoi(srv.URL[strings.LastIndexByte(srv.URL, ':')+1:])
	info, err := AxeOSGet(context.Background(), "127.0.0.1", port)
	if err != nil || info["hashRate"] != json.Number("1000") {
		t.Errorf("info %v err %v", info, err)
	}
}

func TestCGMinerOnlySendsTheRequestedCommandAndHandlesNUL(t *testing.T) {
	defer func(old int) { maxBytes = old }(maxBytes)
	maxBytes = 64
	for _, c := range []struct{ reply, err string }{
		{`{"SUMMARY":[{"GHS 5s":110566.89}]}` + "\x00", ""},
		{`{"SUMMARY":[{"GHS 5s":1}]}`, ""}, // closes without a NUL
		{strings.Repeat("x", 65), "too large"},
	} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan string, 1)
		go func() {
			conn, err := ln.Accept()
			if err != nil {
				got <- ""
				return
			}
			// TCP may deliver the command in pieces: read all of it.
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			buf := make([]byte, len(`{"command":"summary"}`))
			if n, err := io.ReadFull(conn, buf); err != nil {
				got <- fmt.Sprintf("read error after %q: %v", buf[:n], err)
			} else {
				got <- string(buf)
			}
			_, _ = conn.Write([]byte(c.reply))
			conn.Close()
		}()
		res, err := CGMinerExchange(context.Background(), "127.0.0.1", ln.Addr().(*net.TCPAddr).Port, "summary")
		ln.Close()
		if c.err != "" {
			var known readError
			if !errors.As(err, &known) || string(known) != c.err {
				t.Errorf("%q: err %v", c.reply, err)
			}
		} else if err != nil || len(firstRecord(res["SUMMARY"])) == 0 {
			t.Errorf("%q: res %v err %v", c.reply, res, err)
		}
		if cmd := <-got; cmd != `{"command":"summary"}` {
			t.Errorf("sent %q", cmd)
		}
	}
}

func TestSnapshotJSONIsTheWebSchema(t *testing.T) {
	d := SanitizeRow(sample(map[string]any{"hashrate_ghs": json.Number("950")}))
	out, _ := json.Marshal(Snapshot{Errors: []string{}, Devices: []Device{*d}})
	want := `{"read_at":null,"errors":[],"devices":[{"target":"axeos://10.0.0.4","protocol":"axeos","ok":true,"error":null,` +
		`"read_at":"2026-11-25T12:00:00+00:00","hashrate_ghs":950,"hashrate_avg_ghs":null,"watts":null,"temp_c":55,` +
		`"vr_temp_c":null,"best_diff":null,"best_session_diff":null,"uptime_s":null,"model":null,"firmware":null,` +
		`"pool_url":null,"pool_user":null}]}`
	if string(out) != want {
		t.Errorf("json =\n%s\nwant\n%s", out, want)
	}
}

func TestCGMinerAnswerEndsAtItsFirstNULInOneRead(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		buf := make([]byte, 64)
		_, _ = conn.Read(buf)
		// The NUL and what follows it come in the same packet, and the miner keeps
		// the connection open.
		_, _ = conn.Write([]byte(`{"SUMMARY":[{"Power":10}]}` + "\x00\r\n"))
		time.Sleep(2 * time.Second)
		conn.Close()
	}()
	start := time.Now()
	res, err := CGMinerExchange(context.Background(), "127.0.0.1", ln.Addr().(*net.TCPAddr).Port, "summary")
	if err != nil || len(firstRecord(res["SUMMARY"])) == 0 || time.Since(start) > time.Second {
		t.Errorf("res %v err %v after %s", res, err, time.Since(start))
	}
}

func TestACancelledCGMinerReadEndsAtOnce(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			time.Sleep(3 * time.Second) // answers nothing
			conn.Close()
		}
	}()
	// Cancelled, not timed out: the read's own deadline is still three seconds away.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	if _, err := CGMinerExchange(ctx, "127.0.0.1", ln.Addr().(*net.TCPAddr).Port, "summary"); err == nil || time.Since(start) > time.Second {
		t.Errorf("err %v after %s", err, time.Since(start))
	}
}

func TestARedirectWithABadLocationIsStillItsStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/%zz")
		w.WriteHeader(302)
	}))
	defer srv.Close()
	port, _ := strconv.Atoi(srv.URL[strings.LastIndexByte(srv.URL, ':')+1:])
	_, err := AxeOSGet(context.Background(), "127.0.0.1", port)
	var known readError
	if !errors.As(err, &known) || string(known) != "HTTP 302" {
		t.Errorf("err = %v", err)
	}
}

func TestPythonParityAtTheEdges(t *testing.T) {
	if m, err := decodeObject([]byte("\xef\xbb\xbf{\"power\":17}")); err != nil || m["power"] != json.Number("17") {
		t.Errorf("BOM: %v %v", m, err)
	}
	if got := SanitizeRow(sample(map[string]any{"best_diff": json.Number("1000000000000000000001")})); got.BestDiff != nil {
		t.Errorf("best_diff past the bound kept: %v", *got.BestDiff)
	}
	if got := SanitizeRow(sample(map[string]any{"best_diff": json.Number("1000000000000000000000")})); got.BestDiff == nil {
		t.Error("best_diff at the bound dropped")
	}
	if got := SanitizeRow(sample(map[string]any{"read_at": "2026-11-25T12:00:00+0000"})); got == nil || got.ReadAt != "2026-11-25T12:00:00+00:00" {
		t.Errorf("+0000 offset: %+v", got)
	}
	if SanitizeRow(sample(map[string]any{"read_at": "0000-01-01T00:00:00Z"})) != nil {
		t.Error("year 0 kept")
	}
	if targets, errs := ParseTargets("\x1caxeos://10.0.0.4"); len(targets) != 1 || len(errs) != 0 {
		t.Errorf("leading U+001C: %v %v", targets, errs)
	}
	if got := SanitizeRow(sample(map[string]any{"model": "\x1cBM1368"})); show(got.Model) != "BM1368" {
		t.Errorf("model = %s", show(got.Model))
	}
}
