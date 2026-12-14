package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/miners"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

type fleetAPIServer struct {
	server *http.Server
	addr   string
}

type workerHeartbeat struct {
	Name       string            `json:"name"`
	URL        string            `json:"url"`
	ClientID   string            `json:"client_id"`
	Containers []workerContainer `json:"containers"`
	Apps       []workerApp       `json:"apps"`
	SystemInfo workerSystemInfo  `json:"system_info"`
}

type workerContainer struct {
	Slug   string `json:"slug"`
	Status string `json:"status"`
	// Instance is which copy this is (1 when absent); DeployedBy is "external" for
	// a container the worker found by its image but did not deploy. Both are kept
	// so a lead can command one copy (lead_workers.go).
	Instance   int    `json:"instance"`
	DeployedBy string `json:"deployed_by"`
}

// workerApp is one entry of an Android heartbeat's "apps" list. Android sends
// objects ({"slug":..,"running":..,"notification_active":..}), the same shape
// the CashPilot server reads (list[dict]). Typing this as []string made every
// Android heartbeat that reported an installed app fail to decode with a 400.
// Only the slug is read; the other fields are ignored. A bare string is still
// accepted as the slug, the shape this hub documented before, so a client
// written against it keeps working.
type workerApp struct {
	Slug string `json:"slug"`
}

func (a *workerApp) UnmarshalJSON(b []byte) error {
	var slug string
	if err := json.Unmarshal(b, &slug); err == nil {
		a.Slug = slug
		return nil
	}
	type object workerApp
	return json.Unmarshal(b, (*object)(a))
}

type workerSystemInfo struct {
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Hostname string `json:"hostname"`
	// DeviceType is what the client calls itself: "android", "desktop", or
	// empty for a plain Docker worker. Read here ONLY to refuse a Desktop, see
	// rejectDesktopSpoke. Empty must stay acceptable -- older workers and the
	// Android client omit it, and treating absent as "desktop" would lock out
	// every legitimate spoke.
	DeviceType string `json:"device_type"`
	// EgressIP is the worker's public IP. Kept per device, it goes back to every
	// worker as fleet_exits, so each LAN fence drops the owner's other lines.
	EgressIP any `json:"egress_ip"`
	// Features are what the worker can do that an older one cannot ("fence_gated",
	// "instances"). Read loosely: a list entry that is not a string is skipped
	// rather than failing the heartbeat.
	Features []any `json:"features"`
	// GPUGrants are the GPU grants a CashPilot worker gives catalog services, by
	// slug (web app/worker_api.py). Kept raw, so a value of the wrong shape is
	// dropped rather than failing the heartbeat.
	GPUGrants json.RawMessage `json:"gpu_grants"`
	// Miners is the LAN miners the worker reads (web app/miner_read.py). Kept raw
	// and sanitized into the report, so a bad value is dropped rather than failing
	// the heartbeat.
	Miners json.RawMessage `json:"miners"`
}

// deviceTypeDesktop is what internal/upstream sends when this app reports to a
// CashPilot server. Seeing it INBOUND means another Desktop is trying to pair
// with this one.
const deviceTypeDesktop = "desktop"

// rejectDesktopSpoke reports whether this heartbeat is another Desktop.
//
// CashPilot is a hub-and-spoke system: the CashPilot SERVER is the hub, and
// Desktop and Android are spokes. Spokes do not talk to each other. Nothing
// structurally prevented it -- Desktop's outbound client posts to
// /api/workers/heartbeat, which is the very path this server handles -- so
// pointing one Desktop at another would have chained two hubs, each believing
// it owned the fleet.
//
// Enforced on the RECEIVING side deliberately. Merely declining to send would
// leave a modified or future client able to opt in, and only the receiver can
// actually refuse.
func rejectDesktopSpoke(info workerSystemInfo) bool {
	return strings.EqualFold(strings.TrimSpace(info.DeviceType), deviceTypeDesktop)
}

// fleetRateLimiter is a small per-IP sliding-window limiter for the heartbeat
// endpoint. It is intentionally minimal (no external dep): each IP's recent hit
// timestamps are pruned on access, and the whole map is swept when it grows large
// so a flood of spoofed source IPs can't grow it without bound.
type fleetRateLimiter struct {
	mu     sync.Mutex
	hits   map[string][]time.Time
	limit  int
	window time.Duration
}

func newFleetRateLimiter(limit int, window time.Duration) *fleetRateLimiter {
	return &fleetRateLimiter{hits: make(map[string][]time.Time), limit: limit, window: window}
}

// allow records a hit for ip and reports whether it stays within limit per window.
func (l *fleetRateLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.window)
	if len(l.hits) > 1024 {
		for k, ts := range l.hits {
			live := ts[:0]
			for _, t := range ts {
				if t.After(cutoff) {
					live = append(live, t)
				}
			}
			if len(live) == 0 {
				delete(l.hits, k)
			} else {
				l.hits[k] = live
			}
		}
	}
	kept := l.hits[ip][:0]
	for _, t := range l.hits[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.limit {
		l.hits[ip] = kept
		return false
	}
	l.hits[ip] = append(kept, now)
	return true
}

func (a *App) startFleetAPI() error {
	cfg := a.cfg.Config()
	if a.fleetLimiter == nil {
		// ~60 heartbeats/min per IP: far above a real device's 1-2/min, but caps
		// floods and online guessing.
		a.fleetLimiter = newFleetRateLimiter(60, time.Minute)
	}
	mux := a.fleetMux(cfg.MetricsEnabled)

	addr := fmt.Sprintf("%s:%d", cfg.FleetBindAddress, cfg.FleetPort)
	server := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	a.fleetAPI = &fleetAPIServer{server: server, addr: listener.Addr().String()}
	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			a.emitError("fleet-api", err)
		}
	}()
	return nil
}

// fleetMux builds the fleet HTTP router. The Prometheus /metrics endpoint is
// OPT-IN: it is registered only when metricsEnabled is true, so with the default
// (disabled) the route does not exist and a scrape gets a 404 rather than the
// endpoint exposing earnings/health/fleet data. Extracted from startFleetAPI so
// the registration gate can be exercised in tests without binding a socket.
func (a *App) fleetMux(metricsEnabled bool) *http.ServeMux {
	mux := http.NewServeMux()
	// SECURITY-REVIEW: This desktop-local HTTP API accepts LAN worker/mobile input and is protected by a generated bearer token.
	mux.HandleFunc("/api/health", a.handleFleetHealth)
	mux.HandleFunc("/api/workers/heartbeat", a.handleWorkerHeartbeat)
	if metricsEnabled {
		mux.HandleFunc("/metrics", a.handleMetrics)
	}
	return mux
}

func (s *fleetAPIServer) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.server.Shutdown(ctx)
}

func (a *App) handleFleetHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "app": "CashPilot Desktop"})
}

// legacyDesktopMarker goes in every refusal body. A Desktop released before the
// rename recognises a Desktop hub's refusal only by the text "cashpilot desktop"
// (internal/upstream/join.go explainStatus), and the visible messages now say
// CashPilotClub Desktop.
const legacyDesktopMarker = "CashPilot Desktop"

func (a *App) handleWorkerHeartbeat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	// FIRST, ahead of the rate limiter and the fleet-key check. With the hub
	// off AND no fleet key configured -- which is a fresh install, the most
	// common case there is -- the key check returned 503 "fleet key not
	// configured" and the caller never learned the real reason. A disabled
	// endpoint must give the same answer regardless of how the rest of the
	// fleet config happens to be set. (CodeRabbit, PR #113.)
	//
	// The hub capability is OFF unless the user turned it on. Checked here rather
	// than by not registering the route, because /metrics lives on the same mux
	// and is a separate opt-in that must keep working -- and because a device
	// already pointed at this Desktop deserves to be told why it stopped being
	// accepted instead of watching its heartbeats vanish.
	//
	// Desktop is a SPOKE. CashPilot the server is the hub. Accepting heartbeats
	// here makes this machine a second source of truth for a fleet, which is the
	// shape this product does not want.
	if !a.cfg.Config().FleetServerEnabled {
		writeJSON(w, http.StatusForbidden, map[string]string{
			// Desktops released before the rename find "cashpilot desktop" in a
			// refusal's body to explain it; "app" keeps that marker for them.
			"app": legacyDesktopMarker,
			"error": "This CashPilotClub Desktop does not accept workers. Desktop and mobile are " +
				"spokes of a CashPilotClub server, which is the hub -- point this device at your " +
				"CashPilotClub server instead. If you really want this Desktop to act as a hub, " +
				"enable it in Settings.",
		})
		return
	}

	if a.fleetLimiter != nil {
		ip := r.RemoteAddr
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			ip = host
		}
		if !a.fleetLimiter.allow(ip, time.Now()) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded"})
			return
		}
	}
	if a.fleetKey == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "fleet key not configured"})
		return
	}
	var body workerHeartbeat
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid heartbeat"})
		return
	}
	if strings.TrimSpace(body.Name) == "" {
		body.Name = body.ClientID
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "worker name or client_id is required"})
		return
	}
	// Refuse another Desktop before doing anything else with it -- no enrolment,
	// no key issued, no row written. The message explains the model rather than
	// returning a bare 400: someone who tries this has misunderstood the
	// topology, and a sentence is cheaper than them debugging it.
	if rejectDesktopSpoke(body.SystemInfo) {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"app": legacyDesktopMarker,
			"error": "CashPilotClub Desktop cannot pair with another Desktop. " +
				"Desktop and mobile are spokes of a CashPilotClub server, which is the hub; " +
				"point this device at your CashPilotClub server instead.",
		})
		return
	}

	kind := heartbeatKind(body)
	resp := a.recordWorkerHeartbeat(w, body, kind, name, bearerToken(r))
	if resp == nil {
		return
	}
	if kind != "mobile" {
		// The echo service can be slow. Ask only after authentication and after
		// releasing the lock that serializes heartbeat writes.
		resp["fleet_exits"] = a.hubFleetExits(a.egressIP(r.Context()))
	}
	writeJSON(w, http.StatusOK, resp)
}

// recordWorkerHeartbeat writes an error and returns nil if the heartbeat cannot be accepted.
func (a *App) recordWorkerHeartbeat(w http.ResponseWriter, body workerHeartbeat, kind, name, token string) map[string]any {
	// A heartbeat that brings a device online or changes its services changes which
	// copies count, so the window reads the state again; a repeat says nothing.
	// Deferred before the lock, so it runs after the unlock.
	changed := false
	defer func() {
		if changed {
			announceDeployments(a)
		}
	}()
	// Serialize the read(FleetDeviceKeyState) -> classify -> upsert -> set/confirm
	// sequence: it is not one DB transaction, so without this lock two concurrent or
	// retried heartbeats for the same device could both enroll and race the key write
	// (leaving a client holding a key the DB discarded), and the reap/delete paths
	// (which take the same lock) could blank a confirmed device's key mid-sequence.
	a.fleetMu.Lock()
	defer a.fleetMu.Unlock()

	// Per-worker fleet keys: classify this heartbeat from the device's stored key
	// state and the presented token BEFORE recording it (the classification needs
	// the device identity from the body).
	storedHash, confirmed, err := a.store.FleetDeviceKeyState(kind, name)
	if err != nil {
		a.emitError("fleet-heartbeat", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not record heartbeat"})
		return nil
	}
	action := classifyFleetAuth(storedHash, confirmed, token, a.fleetKey)
	if action == fleetAuthReject {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid API key"})
		return nil
	}

	before, known := a.fleetDeviceNamed(kind, name)
	services := heartbeatServices(body)
	var report store.FleetReport
	if kind != "mobile" {
		report = heartbeatReport(body)
	}
	if known && len(a.fleetRemovedCopy) > 0 {
		suppressed := map[string]bool{}
		for key := range a.fleetRemovedCopy {
			if key.deviceID == before.ID {
				suppressed[key.slug] = true
				delete(a.fleetRemovedCopy, key)
			}
		}
		if len(suppressed) > 0 {
			services = slices.DeleteFunc(services, func(slug string) bool { return suppressed[slug] })
			report.Containers = slices.DeleteFunc(report.Containers, func(c store.FleetContainer) bool { return suppressed[c.Slug] })
		}
	}
	device, err := a.store.UpsertFleetHeartbeat(store.FleetDevice{
		Name:     name,
		Kind:     kind,
		Endpoint: strings.TrimSpace(body.URL),
		OS:       body.SystemInfo.OS,
		Arch:     body.SystemInfo.Arch,
		Status:   "online",
		Services: services,
		LastSeen: time.Now().UTC().Format(time.RFC3339),
		// Only a public IPv4 is kept, as the web dashboard does: a phone on mobile
		// data reports its carrier's address, which moves with it.
		EgressIP: workerExit(kind, body.SystemInfo.EgressIP),
	})
	if err != nil {
		a.emitError("fleet-heartbeat", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not record heartbeat"})
		return nil
	}
	// Compare with the status the window last drew, the EFFECTIVE one: a worker stored
	// "online" but silent past its threshold already counts as offline there
	// (eligibility), so its heartbeat brings it back even before the sweep flips the row.
	wasStatus := store.EffectiveFleetStatus(before.Status, before.LastSeen, fleetOfflineAfterFor(before.Kind))
	changed = !known || wasStatus != device.Status || !sameServiceSet(before.Services, device.Services)

	if kind != "mobile" {
		// What a lead's commands read: the copies and what the worker can do. A
		// failed write costs the commands one heartbeat, not the heartbeat.
		if err := a.store.SetFleetReport(kind, name, report); err != nil {
			a.emitError("fleet-heartbeat", err)
		}
	}
	resp := map[string]any{"status": "ok", "worker_id": device.ID}
	switch action {
	case fleetAuthIssue:
		// Enroll (or reissue a fresh key for an unconfirmed device that came back
		// on the shared key): mint a key, store its hash, and hand it back once.
		key, err := newFleetKey()
		if err == nil {
			// The key itself is kept too, encrypted: a lead sends it with every
			// command to this worker (lead_workers.go).
			err = a.store.SetFleetDeviceIssuedKey(kind, name, key)
		}
		if err != nil {
			a.emitError("fleet-heartbeat", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not issue worker key"})
			return nil
		}
		resp["worker_key"] = key
	case fleetAuthOK:
		// The device authenticated with its own key — finalize the cutover so the
		// shared bootstrap key is refused for it from now on.
		if err := a.store.ConfirmFleetDeviceKey(kind, name); err != nil {
			a.emitError("fleet-heartbeat", err)
		}
	}
	return resp
}

// workerExit is the exit a heartbeat reported, kept only for a worker and only when it
// is a public IPv4.
func workerExit(kind string, reported any) string {
	ip, ok := reported.(string)
	if kind == "mobile" || !ok {
		return ""
	}
	if ips := runtime.ExitTargets([]string{ip}); len(ips) == 1 {
		return ips[0]
	}
	return ""
}

// hubFleetExits is the fleet_exits a worker gets back: the public IPv4 of every box
// that reports here, and this Desktop's own, which runs earners too. The worker drops
// them all but its own (web main._fleet_exits, GeiserX/CashPilot#810). nil goes out as
// null when the devices cannot be read, so the worker keeps the list it has rather
// than lose the drops.
func (a *App) hubFleetExits(ownExit string) []string {
	devices, err := a.store.FleetDevices()
	if err != nil {
		return nil
	}
	ips := []string{ownExit}
	for _, d := range devices {
		if d.Kind != "mobile" {
			ips = append(ips, d.EgressIP)
		}
	}
	return append([]string{}, runtime.ExitTargets(ips)...)
}

// fleetAuthAction is how a heartbeat should be treated under the per-worker-key protocol.
type fleetAuthAction int

const (
	fleetAuthReject fleetAuthAction = iota
	fleetAuthIssue                  // enroll, or reissue a fresh key to an unconfirmed device
	fleetAuthOK                     // authenticated with its own key -> confirm
)

// classifyFleetAuth decides how to treat a heartbeat from the device's stored
// per-worker key hash + confirmed flag and the presented bearer token:
//   - the token hashes to the stored key -> OK (confirm)
//   - no key yet + the shared bootstrap key -> Issue (enroll)
//   - an UNCONFIRMED key + the shared key -> Issue (reissue a fresh key)
//   - otherwise (a confirmed device on the shared key, or any wrong token) -> Reject
func classifyFleetAuth(storedHash string, confirmed bool, presentedToken, sharedKey string) fleetAuthAction {
	if presentedToken != "" && storedHash != "" &&
		subtle.ConstantTimeCompare([]byte(store.HashFleetKey(presentedToken)), []byte(storedHash)) == 1 {
		return fleetAuthOK
	}
	// Compare hashes (fixed 64-hex length) rather than the raw tokens so the check is
	// constant-time regardless of the presented token's length (ConstantTimeCompare
	// returns early on a length mismatch, which would otherwise leak the token length).
	sharedValid := presentedToken != "" && sharedKey != "" &&
		subtle.ConstantTimeCompare([]byte(store.HashFleetKey(presentedToken)), []byte(store.HashFleetKey(sharedKey))) == 1
	if storedHash == "" {
		if sharedValid {
			return fleetAuthIssue
		}
		return fleetAuthReject
	}
	if !confirmed && sharedValid {
		return fleetAuthIssue
	}
	return fleetAuthReject
}

// bearerToken extracts the token from an "Authorization: Bearer <token>" header.
func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	return ""
}

// newFleetKey returns a fresh high-entropy per-worker fleet key.
func newFleetKey() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// heartbeatKind uses the device type and OS, with a name fallback for clients
// that report neither. The per-worker key is keyed by (kind, name), so a device that
// changes its reported OS/name therefore becomes a *different* identity and
// re-enrolls from the shared bootstrap key. That is a graceful re-enrollment, not
// a privilege escalation (an attacker gains nothing they didn't already have with
// the shared token), but it can cause spurious re-enrollment for a renamed device.
func heartbeatKind(body workerHeartbeat) string {
	deviceType := strings.ToLower(strings.TrimSpace(body.SystemInfo.DeviceType))
	osValue := strings.ToLower(strings.TrimSpace(body.SystemInfo.OS))
	if deviceType == "android" || deviceType == "ios" || deviceType == "mobile" || strings.Contains(osValue, "android") || strings.Contains(osValue, "ios") {
		return "mobile"
	}
	nameValue := strings.ToLower(body.Name)
	if deviceType == "" && osValue == "" && (strings.Contains(nameValue, "android") || strings.Contains(nameValue, "iphone")) {
		return "mobile"
	}
	return "worker"
}

func heartbeatServices(body workerHeartbeat) []string {
	seen := map[string]bool{}
	var out []string
	for _, container := range body.Containers {
		slug := strings.TrimSpace(container.Slug)
		if slug != "" && !seen[slug] {
			seen[slug] = true
			out = append(out, slug)
		}
	}
	for _, app := range body.Apps {
		slug := strings.TrimSpace(app.Slug)
		if slug != "" && !seen[slug] {
			seen[slug] = true
			out = append(out, slug)
		}
	}
	return out
}

// heartbeatReport is the part of a worker heartbeat a lead's commands read.
func heartbeatReport(body workerHeartbeat) store.FleetReport {
	report := store.FleetReport{ClientID: strings.TrimSpace(body.ClientID), Containers: []store.FleetContainer{}, Features: []string{}}
	for _, c := range body.Containers {
		slug := strings.TrimSpace(c.Slug)
		if slug == "" {
			continue
		}
		report.Containers = append(report.Containers, store.FleetContainer{
			Slug:     slug,
			Status:   c.Status,
			Instance: max(c.Instance, 1),
			Managed:  c.DeployedBy != "external",
		})
	}
	for _, f := range body.SystemInfo.Features {
		if name, ok := f.(string); ok {
			report.Features = append(report.Features, name)
		}
	}
	var grants map[string]json.RawMessage
	if json.Unmarshal(body.SystemInfo.GPUGrants, &grants) == nil && grants != nil {
		report.GPUGrants = grants
	}
	if len(body.SystemInfo.Miners) > 0 {
		report.Miners = miners.SanitizeSnapshot(body.SystemInfo.Miners)
	}
	return report
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// fleetUIURL is the URL workers should use for CASHPILOT_UI_URL: the address the
// API really listens on (fleetURLFor), or the saved one while it does not run.
func (a *App) fleetUIURL() string {
	listen := a.fleetListenAddr()
	if listen == "" {
		cfg := a.cfg.Config()
		listen = net.JoinHostPort(cfg.FleetBindAddress, fmt.Sprint(cfg.FleetPort))
	}
	return fleetURLFor(listen, firstLANAddress)
}

func firstLANAddress() string {
	conn, err := net.Dial("udp", "8.8.8.8:80")
	if err == nil {
		defer conn.Close()
		if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok && addr.IP != nil {
			return addr.IP.String()
		}
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipNet.IP.To4()
			if ip != nil {
				return ip.String()
			}
		}
	}
	return ""
}

// fleetDeviceNamed is the stored device of kind and name before a heartbeat; known
// is false when there is none or the list could not be read (then the heartbeat
// counts as a change).
func (a *App) fleetDeviceNamed(kind, name string) (store.FleetDevice, bool) {
	devices, err := a.store.FleetDevices()
	if err != nil {
		return store.FleetDevice{}, false
	}
	for _, d := range devices {
		if d.Kind == kind && d.Name == name {
			return d, true
		}
	}
	return store.FleetDevice{}, false
}

// sameServiceSet reports whether two service lists hold the same slugs, in any order.
func sameServiceSet(a, b []string) bool {
	x := append([]string(nil), a...)
	y := append([]string(nil), b...)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(slices.Compact(x), slices.Compact(y))
}
