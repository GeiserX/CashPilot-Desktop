package miners

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

// The web worker's timings, unchanged.
const (
	// ReadTimeout bounds one exchange with one address.
	ReadTimeout = 3 * time.Second
	// ReadBudget bounds one device read, every address its name resolves to included.
	ReadBudget = 10 * time.Second
	// ReadInterval is how often the whole list is read.
	ReadInterval = 60 * time.Second
	// StaleAfter is the age past which a reading is drawn as stale.
	StaleAfter = 180 * time.Second
)

// maxBytes caps one answer. A var so a test can shrink it.
var maxBytes = 262_144

// Reader reads targets. Its zero value reads the network; a test replaces the
// functions it needs.
type Reader struct {
	// Resolve returns the addresses host resolves to.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// AxeOS fetches /api/system/info from ip:port.
	AxeOS func(ctx context.Context, ip string, port int) (map[string]any, error)
	// CGMiner sends one command ("summary" or "pools") to ip:port.
	CGMiner func(ctx context.Context, ip string, port int, command string) (map[string]any, error)
	// Budget overrides ReadBudget.
	Budget time.Duration
	// Now overrides time.Now.
	Now func() time.Time
}

func (r *Reader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Reader) resolve(ctx context.Context, host string) ([]string, error) {
	lookup := r.Resolve
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	addrs, err := lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, readError("unreachable")
	}
	for _, addr := range addrs {
		if !Allowed(addr) {
			return nil, errNotAllowed
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, addr := range addrs {
		s := addr.Unmap().WithZone("").String()
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

// axeosTransport takes no proxy from the environment, and is used without an
// http.Client, so no redirect is ever followed or even parsed: the request goes to
// the address that was checked, and its answer's status is what counts.
var axeosTransport = &http.Transport{Proxy: nil, DisableCompression: true, DisableKeepAlives: true}

// AxeOSGet fetches http://ip:port/api/system/info, following no redirect and
// reading at most maxBytes.
func AxeOSGet(ctx context.Context, ip string, port int) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+netloc(ip, port)+"/api/system/info", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := axeosTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, readError("refused (401)")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, readError(fmt.Sprintf("HTTP %d", resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBytes {
		return nil, readError("too large")
	}
	return decodeObject(body)
}

var cgminerCommands = map[string][]byte{
	"summary": []byte(`{"command":"summary"}`),
	"pools":   []byte(`{"command":"pools"}`),
}

// CGMinerExchange sends one command to a cgminer API and reads its answer, which
// ends with a NUL or when the miner closes the connection.
func CGMinerExchange(ctx context.Context, ip string, port int, command string) (map[string]any, error) {
	request, known := cgminerCommands[command]
	if !known {
		return nil, fmt.Errorf("unknown cgminer command %q", command)
	}
	ctx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", netloc(ip, port))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	// A cancelled read (the device's budget ran out) ends at once, not at the deadline.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := conn.Write(request); err != nil {
		return nil, err
	}
	body := make([]byte, 0, 8192)
	chunk := make([]byte, 8192)
	for {
		n, err := conn.Read(chunk[:min(len(chunk), maxBytes+1-len(body))])
		// The answer ends at its first NUL, wherever the packet boundaries fall.
		if i := bytes.IndexByte(chunk[:n], 0); i >= 0 {
			body = append(body, chunk[:i]...)
			break
		}
		body = append(body, chunk[:n]...)
		if len(body) > maxBytes {
			return nil, readError("too large")
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if len(body) > maxBytes {
		return nil, readError("too large")
	}
	return decodeObject(body)
}

func (r *Reader) readAddress(ctx context.Context, t Target, ip string) (map[string]any, error) {
	if t.Protocol == "axeos" {
		get := r.AxeOS
		if get == nil {
			get = AxeOSGet
		}
		info, err := get(ctx, ip, t.Port)
		if err != nil {
			return nil, err
		}
		return ParseAxeOS(info), nil
	}
	exchange := r.CGMiner
	if exchange == nil {
		exchange = CGMinerExchange
	}
	summary, err := exchange(ctx, ip, t.Port, "summary")
	if err != nil {
		return nil, err
	}
	// The pool is optional: a miner whose pools answer fails still has a reading.
	pools, err := exchange(ctx, ip, t.Port, "pools")
	if err != nil {
		pools = nil
	}
	return ParseCGMiner(summary, pools), nil
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}

// readTarget reads one target and returns the address that answered ("" when none
// did) and its raw row.
func (r *Reader) readTarget(ctx context.Context, t Target) (string, map[string]any) {
	row := map[string]any{"target": t.URL, "protocol": t.Protocol}
	budget := r.Budget
	if budget == 0 {
		budget = ReadBudget
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	ip, figures, err := r.readAddresses(ctx, t)
	var known readError
	switch {
	case err == nil:
		for k, v := range figures {
			row[k] = v
		}
		row["ok"] = true
	case errors.As(err, &known):
		row["ok"], row["error"] = false, string(known)
	case ctx.Err() != nil || isTimeout(err):
		row["ok"], row["error"] = false, "timed out"
	default:
		row["ok"], row["error"] = false, "unreachable"
	}
	row["read_at"] = pyISO(r.now())
	return ip, row
}

func (r *Reader) readAddresses(ctx context.Context, t Target) (string, map[string]any, error) {
	addresses, err := r.resolve(ctx, t.Host)
	if err != nil {
		return "", nil, err
	}
	// A name can resolve to an address that does not answer (an IPv6 address the
	// miner never took, say). Move on to the next one.
	for i, address := range addresses {
		figures, err := r.readAddress(ctx, t, address)
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		if err == nil {
			return address, figures, nil
		}
		var known readError
		if errors.As(err, &known) || i == len(addresses)-1 {
			return "", nil, err
		}
	}
	return "", nil, readError("unreachable")
}

// ReadAll reads every target at once and returns the snapshot. A DNS name and its
// literal address can name one miner; only the first good reading of an address
// is kept, so the two do not show as separate hash rate.
func (r *Reader) ReadAll(ctx context.Context, targets []Target) Snapshot {
	type result struct {
		ip  string
		row map[string]any
	}
	results := make([]result, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ip, row := r.readTarget(ctx, t)
			results[i] = result{ip, row}
		}()
	}
	wg.Wait()
	type endpoint struct {
		protocol, ip string
		port         int
	}
	seen := map[endpoint]bool{}
	devices := []Device{}
	for i, res := range results {
		row := SanitizeRow(res.row)
		if row == nil {
			continue
		}
		if row.OK {
			key := endpoint{targets[i].Protocol, res.ip, targets[i].Port}
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		devices = append(devices, *row)
	}
	readAt := pyISO(r.now())
	return Snapshot{ReadAt: &readAt, Errors: []string{}, Devices: devices}
}
