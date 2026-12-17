package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/ipscore"
	"github.com/GeiserX/CashPilot-Desktop/internal/proxies"
	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// Proxied copies: extra copies of a deployed service whose traffic leaves through a
// proxy instead of this machine's own connection, so one machine earns on several
// exit IPs. The rules live in internal/proxies, the Docker side in
// internal/runtime/proxied.go; this file ties them to the store and the cap.

// proxyNow is the clock the cap reads; a seam for tests.
var proxyNow = time.Now

// detectOwnIP is this machine's public IP, "" when it cannot be read. A tunnel whose
// exit is this IP is not ready, and a test that sees it fails. A seam for tests.
var detectOwnIP = func(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.ipify.org", nil)
	if err != nil {
		return ""
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64))
	return proxies.PublicIP(string(body))
}

// proxyState holds what the cap logic keeps between ticks. proxyMu serialises every
// read-modify-write of a proxy's state: the tick, a reset, an edit and a test all
// write that one column, and two that overlap would lose one write.
type proxyState struct {
	proxyMu sync.Mutex
	// exitScores is the local IP quality engine's answer for a set of exit IPs
	// (internal/ipquality), nil for no scores. Set once by SetExitScorer.
	exitScores func(ips []string) map[string]ipscore.Score
	// last is the latest status read, for the UI.
	lastMu sync.Mutex
	last   []runtime.ProxiedCopy
	// unstopped are copies a capped proxy could not stop yet: proxy id -> slug -> why.
	unstopped map[int64]map[string]string
	// importMu serialises pasted lists (ImportProxies) from the read of the stored
	// proxies to the insert, so two Adds of one list add it once.
	importMu sync.Mutex
	// testGenMu orders concurrent proxy tests per proxy by monotonic generation
	// rather than wall-clock timestamps.
	testGenMu      sync.Mutex
	nextTestGen    map[int64]uint64
	writtenTestGen map[int64]uint64
}

func (m *Manager) nextProxyTestGen(id int64) uint64 {
	m.proxy.testGenMu.Lock()
	defer m.proxy.testGenMu.Unlock()
	if m.proxy.nextTestGen == nil {
		m.proxy.nextTestGen = make(map[int64]uint64)
	}
	m.proxy.nextTestGen[id]++
	return m.proxy.nextTestGen[id]
}

func (m *Manager) acceptProxyTestGen(id int64, gen uint64) bool {
	m.proxy.testGenMu.Lock()
	defer m.proxy.testGenMu.Unlock()
	if m.proxy.writtenTestGen == nil {
		m.proxy.writtenTestGen = make(map[int64]uint64)
	}
	if gen <= m.proxy.writtenTestGen[id] {
		return false
	}
	m.proxy.writtenTestGen[id] = gen
	return true
}

// ProxiedResult is what deploying a proxied copy reports.
type ProxiedResult struct {
	ExitIP  string `json:"exitIp"`
	Country string `json:"country"`
	Warning string `json:"warning"`
}

// ProxyTestResult is what Test reports.
type ProxyTestResult struct {
	ExitIP  string `json:"exitIp"`
	Country string `json:"country"`
	MS      int64  `json:"ms"`
}

func (m *Manager) proxier() (runtime.ProxyProvider, error) {
	provider, _ := m.resolveProvider("")
	p, ok := provider.(runtime.ProxyProvider)
	if !ok {
		return nil, errors.New(i18n.T("go.services.proxy.needsDocker"))
	}
	return p, nil
}

func decodeProxy(p store.Proxy) (proxies.Definition, proxies.State, error) {
	var d proxies.Definition
	var s proxies.State
	if err := json.Unmarshal(p.Definition, &d); err != nil {
		return d, s, fmt.Errorf("proxy %d: unreadable definition: %w", p.ID, err)
	}
	if len(p.State) > 0 {
		if err := json.Unmarshal(p.State, &s); err != nil {
			return d, s, fmt.Errorf("proxy %d: unreadable state: %w", p.ID, err)
		}
	}
	return d, s, nil
}

func (m *Manager) loadProxy(id int64) (proxies.Definition, proxies.State, error) {
	p, ok, err := m.store.GetProxy(id)
	if err != nil {
		return proxies.Definition{}, proxies.State{}, err
	}
	if !ok {
		return proxies.Definition{}, proxies.State{}, store.ErrProxyNotFound
	}
	return decodeProxy(p)
}

func (m *Manager) saveState(id int64, s proxies.State) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return m.store.UpdateProxyState(id, raw)
}

// patchState applies change to a fresh read of the proxy's state, under the lock.
func (m *Manager) patchState(id int64, change func(*proxies.State)) error {
	m.proxy.proxyMu.Lock()
	defer m.proxy.proxyMu.Unlock()
	_, s, err := m.loadProxy(id)
	if err != nil {
		return err
	}
	change(&s)
	return m.saveState(id, s)
}

// ListProxies returns every proxy without its secrets, with its copies as the last
// status read saw them.
func (m *Manager) ListProxies() ([]proxies.View, error) {
	stored, err := m.store.ListProxies()
	if err != nil {
		return nil, err
	}
	records, err := m.store.ListProxiedCopies(0)
	if err != nil {
		return nil, err
	}
	live := map[string]runtime.ProxiedCopy{}
	for _, c := range m.ProxiedCopies() {
		live[fmt.Sprintf("%d/%s", c.ProxyID, c.Slug)] = c
	}
	out := make([]proxies.View, 0, len(stored))
	for _, p := range stored {
		d, s, err := decodeProxy(p)
		if err != nil {
			return nil, err
		}
		var copies []proxies.CopyView
		for _, r := range records {
			if r.ProxyID != p.ID {
				continue
			}
			cv := proxies.CopyView{Slug: r.Slug, Name: m.serviceName(r.Slug), Status: "unknown", TunnelStatus: "unknown", StoppedByCap: r.StoppedByCap, Tripped: r.Tripped, Reduced: proxies.ReducedIsolation(r.Acknowledged)}
			if c, ok := live[fmt.Sprintf("%d/%s", p.ID, r.Slug)]; ok {
				cv.Status, cv.TunnelStatus, cv.ExitIP, cv.ExitCountry = c.Status, c.TunnelStatus, c.ExitIP, c.ExitCountry
				// Seen by the last read and not recorded yet (the next pass records it).
				cv.Tripped = cv.Tripped || c.Tripped
			}
			copies = append(copies, cv)
		}
		out = append(out, proxies.PublicView(p.ID, d, s, copies))
	}
	m.scoreExits(out)
	return out, nil
}

// SetExitScorer wires in the IP quality engine. Call it before the first read.
func (m *Manager) SetExitScorer(score func(ips []string) map[string]ipscore.Score) {
	m.proxy.exitScores = score
}

// scoreExits puts each known exit's score on its view, from one read of the
// lists. The score is worked out on read, never stored: the lists and the
// setting change on their own, and a stored score would go stale with them.
func (m *Manager) scoreExits(views []proxies.View) {
	if m.proxy.exitScores == nil {
		return
	}
	var ips []string
	seen := map[string]bool{}
	add := func(ip string) {
		if ip != "" && !seen[ip] {
			seen[ip] = true
			ips = append(ips, ip)
		}
	}
	for _, v := range views {
		add(v.LastExitIP)
		for _, c := range v.Copies {
			add(c.ExitIP)
		}
	}
	if len(ips) == 0 {
		return
	}
	scores := m.proxy.exitScores(ips)
	pick := func(ip string) *ipscore.Score {
		if s, ok := scores[ip]; ok && ip != "" {
			return &s
		}
		return nil
	}
	for i := range views {
		views[i].LastExitScore = pick(views[i].LastExitIP)
		for j := range views[i].Copies {
			views[i].Copies[j].ExitScore = pick(views[i].Copies[j].ExitIP)
		}
	}
}

func (m *Manager) serviceName(slug string) string {
	if svc, ok := m.catalog.Get(slug); ok && svc.Name != "" {
		return svc.Name
	}
	return slug
}

// SaveProxy creates a proxy (id 0) or edits one. On an edit a blank secret keeps the
// stored one. A cap turned on starts a fresh period; one turned off or raised above
// this period's use lifts the stop and starts the copies it stopped.
func (m *Manager) SaveProxy(ctx context.Context, id int64, values map[string]string) (proxies.View, error) {
	if id == 0 {
		d, err := proxies.Clean(values, nil)
		if err != nil {
			return proxies.View{}, err
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return proxies.View{}, err
		}
		newID, err := m.store.InsertProxy(raw)
		if err != nil {
			return proxies.View{}, err
		}
		if d.ResetDay != nil && *d.ResetDay > 0 {
			// The first period starts now; with no start the first tick would take it
			// for a missed reset and zero what was counted so far.
			if err := m.saveState(newID, proxies.ResetState(proxies.State{}, proxyNow().UTC())); err != nil {
				return proxies.View{}, err
			}
		}
		return m.view(newID)
	}
	m.proxy.proxyMu.Lock()
	old, s, err := m.loadProxy(id)
	if err != nil {
		m.proxy.proxyMu.Unlock()
		return proxies.View{}, err
	}
	d, err := proxies.Clean(values, &old)
	if err != nil {
		m.proxy.proxyMu.Unlock()
		return proxies.View{}, err
	}
	raw, err := json.Marshal(d)
	if err == nil {
		err = m.store.UpdateProxyDefinition(id, raw)
	}
	var release bool
	if err == nil {
		var next proxies.State
		next, release = proxies.CapChange(old, d, s, proxyNow().UTC())
		err = m.saveState(id, next)
	}
	m.proxy.proxyMu.Unlock()
	if err != nil {
		return proxies.View{}, err
	}
	if release {
		if _, err := m.releaseCapped(ctx, id, d, true); err != nil {
			return proxies.View{}, err
		}
	}
	return m.view(id)
}

func (m *Manager) view(id int64) (proxies.View, error) {
	all, err := m.ListProxies()
	if err != nil {
		return proxies.View{}, err
	}
	for _, v := range all {
		if v.ID == id {
			return v, nil
		}
	}
	return proxies.View{}, store.ErrProxyNotFound
}

// DeleteProxy deletes a proxy that no copy runs through.
func (m *Manager) DeleteProxy(id int64) error {
	// Under the lock a copy being deployed records itself first, so it is either seen
	// here or finds the proxy gone.
	m.proxy.proxyMu.Lock()
	defer m.proxy.proxyMu.Unlock()
	if _, _, err := m.loadProxy(id); err != nil {
		return err
	}
	// The check and the delete are one statement, so a copy another Desktop
	// process records meanwhile is either seen here or finds the proxy gone.
	if err := m.store.DeleteProxy(id); errors.Is(err, store.ErrProxyInUse) {
		return errors.New(i18n.T("go.services.proxy.removeCopiesFirst"))
	} else if err != nil {
		return err
	}
	return nil
}

func specOf(d proxies.Definition) runtime.ProxySpec {
	return runtime.ProxySpec{
		Kind: d.Kind, Host: d.Host, Port: d.Port, Username: d.Username, Password: d.Password,
		AuthKey: d.AuthKey, ExitNode: d.ExitNode, LoginServer: d.LoginServer,
	}
}

// TestProxy brings up a throwaway tunnel and reports the exit IP and country it gets.
// The outcome stays on the proxy, so a failure outlives the toast that showed it.
// Tests of one proxy can overlap; only the one that started last is recorded, so an
// older test that took longer never replaces a newer result.
func (m *Manager) TestProxy(ctx context.Context, id int64) (ProxyTestResult, error) {
	d, _, err := m.loadProxy(id)
	if err != nil {
		return ProxyTestResult{}, err
	}
	p, err := m.proxier()
	if err != nil {
		return ProxyTestResult{}, err
	}
	gen := m.nextProxyTestGen(id)
	start := proxyNow().UTC()
	started := start.Format(time.RFC3339Nano)
	exit, testErr := p.TestProxy(ctx, specOf(d), detectOwnIP(ctx))
	now := proxyNow().UTC().Format(time.RFC3339)
	if testErr != nil {
		msg := maskSecrets(testErr.Error(), d)
		_ = m.patchState(id, func(s *proxies.State) {
			if m.acceptProxyTestGen(id, gen) {
				s.LastTest = &proxies.TestResult{OK: false, At: now, Error: truncateText(msg, 400), Started: started}
			}
		})
		return ProxyTestResult{}, errors.New(msg)
	}
	_ = m.patchState(id, func(s *proxies.State) {
		if !m.acceptProxyTestGen(id, gen) {
			return
		}
		s.LastExitIP, s.LastCountry, s.LastCheckedAt = exit.IP, exit.Country, now
		s.LastTest = &proxies.TestResult{OK: true, At: now, Started: started}
	})
	return ProxyTestResult{ExitIP: exit.IP, Country: exit.Country, MS: exit.MS}, nil
}

// maskSecrets is the last line of defence: every secret of the proxy, whatever shape
// an error took, becomes ***.
func maskSecrets(text string, d proxies.Definition) string {
	values := d.SecretValues()
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	for _, v := range values {
		text = strings.ReplaceAll(text, v, "***")
	}
	return text
}

func truncateText(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// ProxyRefusal is why slug cannot run through a proxy here, or "".
func (m *Manager) ProxyRefusal(slug string) string {
	svc, ok := m.catalog.Get(slug)
	if !ok {
		return i18n.T("go.services.proxy.unknownService")
	}
	dep, deployed, err := m.store.GetDeployment(slug)
	if err != nil {
		return i18n.T("go.services.proxy.deploymentUnread", "error", err)
	}
	if deployed {
		if err := refuseNonDocker(svc, dep); err != nil {
			return err.Error()
		}
	}
	if svc.Custom {
		revealed, err := m.revealCustom(slug)
		if err != nil {
			return err.Error()
		}
		svc = revealed
	}
	return proxies.Refusal(svc)
}

// ProxyNeeds are the ticks slug needs before a copy of it runs through a proxy
// (proxies.Acknowledgements); empty for none.
func (m *Manager) ProxyNeeds(slug string) []string {
	svc, ok := m.catalog.Get(slug)
	if !ok {
		return []string{}
	}
	return proxies.Acknowledgements(svc)
}

// ProxyUDP is whether slug needs UDP (proxies.NeedsUDP), so only a Tailscale exit
// node can carry a copy of it; the forms say so before the deploy refuses another.
func (m *Manager) ProxyUDP(slug string) bool {
	svc, ok := m.catalog.Get(slug)
	return ok && proxies.NeedsUDP(svc)
}

// refuseNonDocker refuses a deployment that does not run on Docker: only Docker can
// run a copy through a proxy. ProxyRefusal says it up front, DeployProxied enforces it.
func refuseNonDocker(svc catalog.Service, dep store.Deployment) error {
	if dep.Runtime != "" && dep.Runtime != defaultRuntimeKind {
		return errors.New(i18n.T("go.services.proxy.dockerOnly", "name", svc.Name, "runtime", dep.Runtime))
	}
	return nil
}

// DeployProxied runs a copy of slug through proxy id. The service must already be
// deployed here: the copy runs with its image and credentials, under its own device
// names. It holds the service's deploy lock, so a removal never lands between the
// copy's record and its start. acknowledged are the owner's ticks
// (proxies.Acknowledgements): the copy is refused without each one it needs.
func (m *Manager) DeployProxied(ctx context.Context, slug string, id int64, acknowledged ...string) (ProxiedResult, error) {
	h, releaseLock, lockErr := m.lockSlug(ctx, slug)
	if lockErr != nil {
		return ProxiedResult{}, lockErr
	}
	defer releaseLock()
	return m.deployProxied(ctx, h, slug, id, acknowledged)
}

// deployProxied is DeployProxied under slug's lock.
func (m *Manager) deployProxied(ctx context.Context, h HeldSlug, slug string, id int64, acknowledged []string) (ProxiedResult, error) {
	if err := m.held(h, slug); err != nil {
		return ProxiedResult{}, err
	}
	_, s, err := m.loadProxy(id)
	if err != nil {
		return ProxiedResult{}, err
	}
	if s.CappedAt != "" {
		return ProxiedResult{}, errors.New(orText(s.CapReason, i18n.T("go.services.proxy.capReached")))
	}
	svc, ok := m.catalog.Get(slug)
	if !ok {
		return ProxiedResult{}, errors.New(i18n.T("go.services.unknownService", "slug", slug))
	}
	if err := refuseRetired(svc); err != nil {
		return ProxiedResult{}, err
	}
	dep, deployed, err := m.store.GetDeployment(slug)
	if err != nil {
		return ProxiedResult{}, err
	}
	if !deployed {
		return ProxiedResult{}, errors.New(i18n.T("go.services.proxy.deployFirst", "name", svc.Name))
	}
	if err := refuseNonDocker(svc, dep); err != nil {
		return ProxiedResult{}, err
	}
	var credentials map[string]string
	if svc.Custom {
		revealed, release, err := m.holdCustom(slug)
		if err != nil {
			return ProxiedResult{}, err
		}
		defer release()
		svc = revealed
	} else {
		credentials, err = m.store.GetCredentials(slug)
		if err != nil {
			return ProxiedResult{}, err
		}
		if dep.CustomImage != "" {
			svc.Docker.Image = dep.CustomImage
			svc.Docker.ImageByArch = nil
		}
	}
	return m.runProxied(ctx, h, slug, id, svc, credentials, false, acknowledged)
}

// runProxied starts slug through proxy id: a copy beside the service, or with routed
// the service itself (DeployRouted), under its own device names, under slug's
// lock.
func (m *Manager) runProxied(ctx context.Context, h HeldSlug, slug string, id int64, svc catalog.Service, credentials map[string]string, routed bool, acknowledged []string) (ProxiedResult, error) {
	if err := m.held(h, slug); err != nil {
		return ProxiedResult{}, err
	}
	if why := proxies.Refusal(svc); why != "" {
		return ProxiedResult{}, errors.New(why)
	}
	// Each tick it needs (an account at risk, a capability that lowers its isolation,
	// inbound ports nobody reaches). Nothing is recorded or started without them.
	if missing := proxies.MissingAcknowledgements(svc, acknowledged); len(missing) > 0 {
		return ProxiedResult{}, errors.New(proxies.MissingText(svc, missing))
	}
	if err := validateRequired(svc, credentials); err != nil {
		return ProxiedResult{}, err
	}
	p, err := m.proxier()
	if err != nil {
		return ProxiedResult{}, err
	}
	ownIP := detectOwnIP(ctx)
	// The record goes in before the copy exists, under the proxy's lock: a copy with
	// no record would run outside the cap and the delete guard, and with no row to
	// stop it from.
	m.proxy.proxyMu.Lock()
	d, s, err := m.loadProxy(id)
	if err == nil && s.CappedAt != "" {
		err = errors.New(orText(s.CapReason, i18n.T("go.services.proxy.capReached")))
	}
	if err == nil {
		if why := proxies.KindRefusal(svc, d.Kind); why != "" {
			err = errors.New(why)
		}
	}
	hadRecord := false
	if err == nil {
		var records []store.ProxiedCopy
		if records, err = m.store.ListProxiedCopies(id); err == nil {
			for _, r := range records {
				hadRecord = hadRecord || r.Slug == slug
			}
			err = m.store.AddProxiedCopy(h, id, slug, proxies.Acknowledgements(svc))
		}
	}
	m.proxy.proxyMu.Unlock()
	if err != nil {
		return ProxiedResult{}, err
	}
	m.store.RecordEvent(slug, "proxied_deploy_start", fmt.Sprintf("proxy %d", id))
	exit, err := p.DeployProxied(ctx, h, runtime.ProxiedDeploy{
		Slug: slug, ProxyID: id, Service: svc, Env: credentials, Proxy: specOf(d), OwnIP: ownIP, Routed: routed,
		Acknowledged: proxies.Acknowledgements(svc),
	})
	if err != nil {
		msg := maskSecrets(err.Error(), d)
		m.store.RecordEvent(slug, "proxied_deploy_error", msg)
		if !hadRecord {
			_ = m.store.DeleteProxiedCopy(h, id, slug)
		}
		return ProxiedResult{}, errors.New(msg)
	}
	m.store.RecordEvent(slug, "proxied_deployed", fmt.Sprintf("proxy %d", id))
	// A routed copy is the service itself, so a routed deploy re-adds it.
	m.ClearRemovedMark(slug)
	result := ProxiedResult{ExitIP: proxies.PublicIP(exit.IP), Country: exit.Country}
	// The exit IP is only known once the tunnel is up, so this check comes after.
	others := m.otherExits(id)
	_, ownRuns := m.runningHere(slug)
	if same := proxies.SameExit(slug, result.ExitIP, ownIP, ownRuns, others, id); len(same) > 0 {
		where := strings.Join(same, i18n.T("go.services.proxy.exitSeparator"))
		if limit := svc.Requirements.DevicesPerIP; limit != nil && *limit == 1 {
			result.Warning = i18n.T("go.services.proxy.sameExitOneDevice", "name", svc.Name, "ip", result.ExitIP, "where", where)
		} else {
			result.Warning = i18n.T("go.services.proxy.sameExitShared", "name", svc.Name, "ip", result.ExitIP, "where", where)
		}
	}
	return result, nil
}

func orText(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

// runningHere reports whether the service's own copy runs on this machine.
func (m *Manager) runningHere(slug string) (store.Deployment, bool) {
	dep, ok, err := m.store.GetDeployment(slug)
	return dep, err == nil && ok && dep.Status == "running"
}

// otherExits are the running proxied copies the last status read saw, with whether
// their proxy rotates.
func (m *Manager) otherExits(self int64) []proxies.Exit {
	rotating := map[int64]bool{}
	if stored, err := m.store.ListProxies(); err == nil {
		for _, p := range stored {
			if d, _, err := decodeProxy(p); err == nil && d.Rotating {
				rotating[p.ID] = true
			}
		}
	}
	var out []proxies.Exit
	for _, c := range m.ProxiedCopies() {
		if c.ProxyID == self || c.Status != "running" {
			continue
		}
		out = append(out, proxies.Exit{Slug: c.Slug, ProxyID: c.ProxyID, ExitIP: c.ExitIP, Rotating: rotating[c.ProxyID]})
	}
	return out
}

// StopProxied stops a proxied copy. A stop by hand is the owner's decision, so a
// later cap reset does not start it again.
func (m *Manager) StopProxied(ctx context.Context, slug string, id int64) error {
	h, releaseLock, lockErr := m.lockSlug(ctx, slug)
	if lockErr != nil {
		return lockErr
	}
	defer releaseLock()
	return m.stopProxied(ctx, h, slug, id)
}

// stopProxied is StopProxied under slug's lock.
func (m *Manager) stopProxied(ctx context.Context, h HeldSlug, slug string, id int64) error {
	if err := m.held(h, slug); err != nil {
		return err
	}
	p, err := m.proxier()
	if err != nil {
		return err
	}
	// Marked first: a tunnel with no restart policy that is down while unmarked is one
	// the app starts again (startDownCopies), so a stop with no mark would not hold.
	if err := m.store.SetProxiedCopyOwnerStopped(h, id, slug, true); err != nil {
		return fmt.Errorf("%s: %w", i18n.T("go.services.proxy.notMarkedStopped"), err)
	}
	if _, err := p.StopProxied(ctx, h, slug, id, m.stopTimeout(slug)); err != nil {
		return err
	}
	// A flag left set would make the next reset start the copy again.
	if err := m.store.SetProxiedCopyCapped(h, id, slug, false); err != nil {
		return fmt.Errorf("%s: %w", i18n.T("go.services.proxy.notMarkedStopped"), err)
	}
	m.store.RecordEvent(slug, "proxied_stopped", fmt.Sprintf("proxy %d", id))
	return nil
}

// StartProxied starts a proxied copy, refused while its proxy is capped.
func (m *Manager) StartProxied(ctx context.Context, slug string, id int64) error {
	h, releaseLock, lockErr := m.lockSlug(ctx, slug)
	if lockErr != nil {
		return lockErr
	}
	defer releaseLock()
	return m.startProxied(ctx, h, slug, id)
}

// startProxied is StartProxied under slug's lock: the proxy and the copy's
// record are read there.
func (m *Manager) startProxied(ctx context.Context, h HeldSlug, slug string, id int64) error {
	if err := m.held(h, slug); err != nil {
		return err
	}
	d, s, err := m.loadProxy(id)
	if err != nil {
		return err
	}
	if s.CappedAt != "" {
		return errors.New(orText(s.CapReason, i18n.T("go.services.proxy.capReached")))
	}
	if refused, err := m.copyTickRefusal(id, slug); err != nil {
		return err
	} else if refused != nil {
		return refused
	}
	p, err := m.proxier()
	if err != nil {
		return err
	}
	// The owner's Start runs a copy its tunnel watchdog stopped too, on a fresh run.
	if _, err := p.StartProxied(ctx, h, slug, id, m.stopTimeout(slug), specOf(d), detectOwnIP(ctx), false); err != nil {
		return errors.New(maskSecrets(err.Error(), d))
	}
	_ = m.store.ClearProxiedCopyStops(h, id, slug)
	m.store.RecordEvent(slug, "proxied_started", fmt.Sprintf("proxy %d", id))
	return nil
}

// RemoveProxied removes a proxied copy and its record. It holds the service's
// lock, so it never lands between a deploy's copy record and the copy's start.
func (m *Manager) RemoveProxied(ctx context.Context, slug string, id int64) error {
	h, releaseLock, lockErr := m.lockSlug(ctx, slug)
	if lockErr != nil {
		return lockErr
	}
	defer releaseLock()
	return m.removeProxied(ctx, h, slug, id)
}

// removeProxied is RemoveProxied under slug's lock.
func (m *Manager) removeProxied(ctx context.Context, h HeldSlug, slug string, id int64) error {
	if err := m.held(h, slug); err != nil {
		return err
	}
	p, err := m.proxier()
	if err != nil {
		return err
	}
	if _, err := p.RemoveProxied(ctx, h, slug, id, m.stopTimeout(slug)); err != nil {
		return err
	}
	m.store.RecordEvent(slug, "proxied_removed", fmt.Sprintf("proxy %d", id))
	return m.store.DeleteProxiedCopy(h, id, slug)
}

// removeAllProxied removes every proxied copy of slug, when the service goes,
// under slug's lock.
func (m *Manager) removeAllProxied(ctx context.Context, h HeldSlug, slug string) error {
	if err := m.held(h, slug); err != nil {
		return err
	}
	p, err := m.proxier()
	if err != nil {
		return nil // no Docker, no proxied copies
	}
	if _, err := p.RemoveAllProxied(ctx, h, slug); err != nil {
		return err
	}
	return m.store.DeleteProxiedCopiesOf(h, slug)
}

// ResetProxy starts a new traffic period by hand and starts the copies the cap
// stopped. It returns the copies it started.
func (m *Manager) ResetProxy(ctx context.Context, id int64) ([]string, error) {
	m.proxy.proxyMu.Lock()
	d, s, err := m.loadProxy(id)
	if err == nil {
		err = m.saveState(id, proxies.ResetState(s, proxyNow().UTC()))
	}
	m.proxy.proxyMu.Unlock()
	if err != nil {
		return nil, err
	}
	return m.releaseCapped(ctx, id, d, true)
}

// releaseCapped starts the copies the cap stopped. A copy the owner stopped stays
// stopped. An error means the copies could not even be listed or reached; a copy
// that failed to start is recorded as an event and keeps its flag. Each start
// runs under the copy's service's lock, with the copy's record and the proxy
// read again there. With wait it waits for that lock (ResetProxy, the owner's);
// without, a service whose lock is taken keeps its mark, and the tick's next
// pass starts it (restartCapStoppedDown).
func (m *Manager) releaseCapped(ctx context.Context, id int64, d proxies.Definition, wait bool) ([]string, error) {
	m.proxy.lastMu.Lock()
	delete(m.proxy.unstopped, id)
	m.proxy.lastMu.Unlock()
	copies, err := m.store.ListProxiedCopies(id)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T("go.services.proxy.capLiftedNoList"), err)
	}
	var capped bool
	for _, c := range copies {
		capped = capped || c.StoppedByCap
	}
	if !capped {
		return nil, nil
	}
	p, err := m.proxier()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i18n.T("go.services.proxy.capLiftedNoStart"), err)
	}
	ownIP := detectOwnIP(ctx)
	var started []string
	var lockErrs []error
	for _, c := range copies {
		if !c.StoppedByCap || c.Tripped {
			continue
		}
		hctx, h, release, lockErr := m.lockOrTryWithin(ctx, c.Slug, wait)
		if errors.Is(lockErr, errSlugBusy) {
			continue
		}
		if lockErr != nil {
			// The copy keeps its mark, and the caller hears it did not start.
			m.store.RecordEvent(c.Slug, "proxied_start_error", lockErr.Error())
			lockErrs = append(lockErrs, fmt.Errorf("%s: %w", c.Slug, lockErr))
			continue
		}
		err := m.releaseCappedCopy(hctx, h, p, id, c.Slug, ownIP)
		release()
		if errors.Is(err, errNotCapStopped) {
			continue
		}
		if err != nil {
			m.store.RecordEvent(c.Slug, "proxied_start_error", err.Error())
			continue
		}
		started = append(started, c.Slug)
	}
	return started, errors.Join(lockErrs...)
}

// errNotCapStopped is a copy that, read again under its lock, is no longer
// one the cap stopped and may start: its owner stopped or started it, its
// tunnel tripped, the cap came back, or the copy is gone.
var errNotCapStopped = errors.New("no longer stopped by the cap")

// releaseCappedCopy is one start of releaseCapped, under slug's lock.
func (m *Manager) releaseCappedCopy(ctx context.Context, h HeldSlug, p runtime.ProxyProvider, id int64, slug, ownIP string) error {
	if err := m.held(h, slug); err != nil {
		return err
	}
	d, s, err := m.loadProxy(id)
	if err != nil {
		return err
	}
	if s.CappedAt != "" {
		return errNotCapStopped
	}
	r, ok, err := m.copyRecord(id, slug)
	if err != nil {
		return err
	}
	if !ok || !r.StoppedByCap || r.Tripped {
		return errNotCapStopped
	}
	if err := m.tickRefusal(r); err != nil {
		return err
	}
	if _, err := p.StartProxied(ctx, h, slug, id, m.stopTimeout(slug), specOf(d), ownIP, true); err != nil {
		if runtime.IsTunnelTripped(err) {
			m.noteTrip(h, id, slug)
		}
		return errors.New(maskSecrets(err.Error(), d))
	}
	_ = m.store.SetProxiedCopyCapped(h, id, slug, false)
	return nil
}

// copyRecord is the record of slug's copy through proxy id.
func (m *Manager) copyRecord(id int64, slug string) (store.ProxiedCopy, bool, error) {
	records, err := m.store.ListProxiedCopies(id)
	if err != nil {
		return store.ProxiedCopy{}, false, err
	}
	for _, r := range records {
		if r.Slug == slug {
			return r, true, nil
		}
	}
	return store.ProxiedCopy{}, false, nil
}

// ProxiedCopies is the latest status read of the proxied copies on this machine.
func (m *Manager) ProxiedCopies() []runtime.ProxiedCopy {
	m.proxy.lastMu.Lock()
	defer m.proxy.lastMu.Unlock()
	return append([]runtime.ProxiedCopy(nil), m.proxy.last...)
}

// ReadProxiedCopies reads the proxied copies now, for the heartbeat and the usage
// graphs. It only reads (runtime ReadProxied): starting an earner whose tunnel came
// back stays ProxyTick's, once a minute, so these extra reads add no restarts and
// no races between the window and the helper. A runtime that cannot run proxied
// copies has none: nil and no error.
func (m *Manager) ReadProxiedCopies(ctx context.Context) ([]runtime.ProxiedCopy, error) {
	p, err := m.proxier()
	if err != nil {
		return nil, nil
	}
	return p.ReadProxied(ctx)
}

// CapNotice is a proxy whose cap holds, for the notification list.
type CapNotice struct {
	ProxyID int64
	Name    string
	Message string
}

// CapNotices lists every proxy that is capped right now, from the store, so neither
// a restart nor a missed tick can drop a cap that still holds.
func (m *Manager) CapNotices() []CapNotice {
	stored, err := m.store.ListProxies()
	if err != nil {
		return nil
	}
	m.proxy.lastMu.Lock()
	defer m.proxy.lastMu.Unlock()
	var out []CapNotice
	for _, p := range stored {
		d, s, err := decodeProxy(p)
		if err != nil || s.CappedAt == "" {
			continue
		}
		out = append(out, CapNotice{ProxyID: p.ID, Name: d.Name, Message: capMessage(d, s.CapReason, m.proxy.unstopped[p.ID])})
	}
	return out
}

// capMessage is the notice of a proxy at its cap. It says "Stopped" only when
// every copy stopped; otherwise it names each copy it could not stop yet, with
// the reason it was kept. The caller holds lastMu, which guards still.
func capMessage(d proxies.Definition, reason string, still map[string]string) string {
	reason = orText(reason, d.Name+" reached its traffic cap")
	if len(still) == 0 {
		return "Stopped: " + reason + "."
	}
	names := make([]string, 0, len(still))
	for slug := range still {
		names = append(names, slug)
	}
	sort.Strings(names)
	for i, slug := range names {
		if why := still[slug]; why != "" {
			names[i] = slug + " (" + why + ")"
		}
	}
	return reason + ". Could not stop yet, retrying every minute: " + strings.Join(names, ", ") + "."
}

func copyRunning(c runtime.ProxiedCopy) bool {
	return c.Status == "running" || c.Status == "restarting" || c.TunnelStatus == "running" || c.TunnelStatus == "restarting"
}

// ProxyTick is the once-a-minute pass: read the proxied copies (which also starts an
// earner whose tunnel came back), add each tunnel's traffic to its proxy, stop the
// copies of a proxy at its cap, and start a new period where the reset day came. It
// returns the proxies that crossed their cap in this pass.
//
// While a cap holds, every pass that still sees a copy of that proxy running stops it
// again, so a copy started behind the app's back cannot keep spending the allowance.
func (m *Manager) ProxyTick(ctx context.Context) ([]CapNotice, error) {
	p, err := m.proxier()
	if err != nil {
		return nil, nil
	}
	status, err := p.ProxiedStatus(ctx)
	if err != nil {
		return nil, err
	}
	m.proxy.lastMu.Lock()
	m.proxy.last = status
	m.proxy.lastMu.Unlock()
	m.noteTrips(ctx, p, status)

	stored, err := m.store.ListProxies()
	if err != nil {
		return nil, err
	}
	now := proxyNow()
	var crossedNow []CapNotice
	for _, sp := range stored {
		id := sp.ID
		var readings []proxies.Traffic
		var mine []runtime.ProxiedCopy
		for _, c := range status {
			if c.ProxyID != id {
				continue
			}
			mine = append(mine, c)
			readings = append(readings, proxies.Traffic{
				TunnelID: c.TunnelContainerID, StartedAt: c.TunnelStartedAt,
				Rx: c.NetRxBytes, Tx: c.NetTxBytes, ExitIP: c.ExitIP, ExitCountry: c.ExitCountry,
			})
		}
		m.proxy.proxyMu.Lock()
		d, s, err := m.loadProxy(id)
		if err != nil {
			m.proxy.proxyMu.Unlock()
			continue
		}
		reset := proxies.ResetDue(d, s, now.UTC())
		if reset {
			s = proxies.ResetState(s, now.UTC())
		}
		next, crossed := proxies.Account(s, d, readings, now)
		saveErr := m.saveState(id, next)
		m.proxy.proxyMu.Unlock()
		if saveErr != nil {
			continue
		}
		if reset && next.CappedAt == "" {
			_, _ = m.releaseCapped(ctx, id, d, false)
		} else if next.CappedAt == "" {
			// A reset whose start failed leaves the copy marked as the cap's and down;
			// while the proxy stays uncapped, every pass tries again.
			m.restartCapStoppedDown(ctx, p, id, d, mine)
		}
		if next.CappedAt == "" {
			m.startDownCopies(ctx, p, id, mine)
		}
		if next.CappedAt == "" {
			continue
		}
		targets := map[string]bool{}
		for _, c := range mine {
			if copyRunning(c) {
				targets[c.Slug] = true
			}
		}
		if crossed {
			// Every recorded copy is asked to stop. Only those that were running are
			// marked as stopped by the cap (see stopCapped), so one the owner stopped
			// stays stopped.
			if records, err := m.store.ListProxiedCopies(id); err == nil {
				for _, r := range records {
					targets[r.Slug] = true
				}
			}
		}
		m.stopCapped(ctx, p, id, d, targets)
		if crossed {
			m.proxy.lastMu.Lock()
			msg := capMessage(d, next.CapReason, m.proxy.unstopped[id])
			m.proxy.lastMu.Unlock()
			crossedNow = append(crossedNow, CapNotice{ProxyID: id, Name: d.Name, Message: msg})
		}
	}
	return crossedNow, nil
}

// restartCapStoppedDown starts this proxy's copies that are still marked as stopped
// by the cap and are not running. A copy the owner stopped is never marked, so it
// stays stopped; one that is running is left alone.
func (m *Manager) restartCapStoppedDown(ctx context.Context, p runtime.ProxyProvider, id int64, d proxies.Definition, status []runtime.ProxiedCopy) {
	records, err := m.store.ListProxiedCopies(id)
	if err != nil {
		return
	}
	// Only a running earner counts: a tunnel left up by a start that timed out is not
	// a copy that runs, so its mark stays and the next pass tries again.
	running := map[string]bool{}
	for _, c := range status {
		running[c.Slug] = c.Status == "running" || c.Status == "restarting"
	}
	var ownIP string
	detected := false // one lookup per pass, even when it fails
	for _, r := range records {
		if !r.StoppedByCap || r.Tripped {
			continue
		}
		if running[r.Slug] {
			// Started, but clearing its mark failed: clear it now, or a later crash
			// of the copy would be read as the cap's stop.
			if hctx, h, release, ok := m.tickHold(ctx, "clear", r.Slug); ok {
				m.clearCapMark(hctx, h, p, id, r.Slug)
				release()
			}
			continue
		}
		if !detected {
			ownIP, detected = detectOwnIP(ctx), true
		}
		m.retryCapStart(ctx, p, id, r.Slug, ownIP)
	}
}

// tickBeforeHold runs right before the proxy tick tries a service's lock for
// change (trip, clear, retry, down, cap-stop): after the read it decided
// from, before its change. A test makes another process's change there.
var tickBeforeHold = func(change, slug string) {}

// tickHold is tryLockSlug for one of the proxy tick's changes, which never
// waits for a lock: a service another change holds is left to the next pass.
// The change runs with the context it returns, which autoBound bounds: the
// runtime's calls have no deadline of their own, and every change of the
// service in every Desktop process waits for this lock. release also ends
// that context.
func (m *Manager) tickHold(ctx context.Context, change, slug string) (context.Context, HeldSlug, func(), bool) {
	tickBeforeHold(change, slug)
	return m.tryLockWithin(ctx, slug)
}

// copyNow is slug's copy through one proxy as it is now, read under slug's
// lock (readCopyNow): the proxy, the copy's record and its containers. The
// tick and the status read decide from an earlier read, made before the lock;
// another change of the service may have started, stopped, marked or removed
// the copy since. So each change they make is made only if copyNow still
// calls for it.
type copyNow struct {
	def proxies.Definition
	// state is the proxy's: its cap.
	state proxies.State
	// record is the copy's row, when recorded is set.
	record   store.ProxiedCopy
	recorded bool
	// live is what the engine reports of the copy, when listed is set.
	live   runtime.ProxiedCopy
	listed bool
}

// readCopyNow reads slug's copy through proxy id now, under slug's lock,
// which h holds. It reads the engine with p.ReadProxied, which only reads.
func (m *Manager) readCopyNow(ctx context.Context, h HeldSlug, p runtime.ProxyProvider, id int64, slug string) (copyNow, error) {
	if err := m.held(h, slug); err != nil {
		return copyNow{}, err
	}
	var now copyNow
	m.proxy.proxyMu.Lock()
	d, s, err := m.loadProxy(id)
	m.proxy.proxyMu.Unlock()
	if err != nil {
		return copyNow{}, err
	}
	now.def, now.state = d, s
	records, err := m.store.ListProxiedCopies(id)
	if err != nil {
		return copyNow{}, err
	}
	for _, r := range records {
		if r.Slug == slug {
			now.record, now.recorded = r, true
		}
	}
	live, err := p.ReadProxied(ctx)
	if err != nil {
		return copyNow{}, err
	}
	for _, c := range live {
		if c.ProxyID == id && c.Slug == slug {
			now.live, now.listed = c, true
		}
	}
	return now, nil
}

// capped is a proxy at its cap now.
func (c copyNow) capped() bool { return c.state.CappedAt != "" }

// earnerRuns is a copy whose earner runs now, or is about to run again.
func (c copyNow) earnerRuns() bool {
	return c.listed && (c.live.Status == "running" || c.live.Status == "restarting")
}

// trippedUnrecorded is a copy its tunnel watchdog stopped, which the record
// does not say yet.
func (c copyNow) trippedUnrecorded() bool {
	return c.listed && c.live.Tripped && c.recorded && !c.record.Tripped
}

// tunnelDown is a copy whose tunnel is down while it should run, which only
// the app starts again (startDownCopies).
func (c copyNow) tunnelDown() bool {
	return c.listed && tunnelDown(c.live)
}

// tunnelDown is startDownCopies' test of one copy as the engine reported it.
func tunnelDown(c runtime.ProxiedCopy) bool {
	return c.AppStarts && !c.Tripped && c.Status != "missing" && c.TunnelStatus != "missing" &&
		c.TunnelStatus != "running" && c.TunnelStatus != "restarting"
}

// clearCapMark clears the cap's mark of slug's copy through proxy id, which
// the status read saw running, under slug's lock: only if, read again there,
// the copy still runs and is still marked, and the proxy is not capped, as a
// cap that came back keeps the mark.
func (m *Manager) clearCapMark(ctx context.Context, h HeldSlug, p runtime.ProxyProvider, id int64, slug string) {
	now, err := m.readCopyNow(ctx, h, p, id, slug)
	if err != nil || now.capped() || !now.recorded || !now.record.StoppedByCap || !now.earnerRuns() {
		return
	}
	if err := m.store.SetProxiedCopyCapped(h, id, slug, false); err != nil {
		m.store.RecordEvent(slug, "proxied_mark_error", err.Error())
	}
}

// noteTrip records that a copy's tunnel watchdog stopped it, once, under
// slug's lock, which h holds.
func (m *Manager) noteTrip(h HeldSlug, id int64, slug string) {
	if m.held(h, slug) != nil {
		return
	}
	if err := m.store.SetProxiedCopyTripped(h, id, slug); err != nil {
		m.store.RecordEvent(slug, "proxied_mark_error", err.Error())
		return
	}
	m.store.RecordEvent(slug, "proxied_tripped", fmt.Sprintf("proxy %d", id))
}

// noteTrips records every copy the status read saw tripped and not recorded
// yet. Each is read again under its service's lock first: an owner's Start in
// another process may have started it and cleared its marks since the read,
// and a mark from the old read would keep it from coming back.
func (m *Manager) noteTrips(ctx context.Context, p runtime.ProxyProvider, status []runtime.ProxiedCopy) {
	var records []store.ProxiedCopy
	for _, c := range status {
		if !c.Tripped {
			continue
		}
		if records == nil {
			var err error
			if records, err = m.store.ListProxiedCopies(0); err != nil {
				return
			}
		}
		for _, r := range records {
			if r.ProxyID == c.ProxyID && r.Slug == c.Slug && !r.Tripped {
				// A tick never waits for a lock: a busy service's trip is
				// noted by the next status read.
				if hctx, h, release, ok := m.tickHold(ctx, "trip", c.Slug); ok {
					if now, err := m.readCopyNow(hctx, h, p, c.ProxyID, c.Slug); err == nil && now.trippedUnrecorded() {
						m.noteTrip(h, c.ProxyID, c.Slug)
					}
					release()
				}
			}
		}
	}
}

// startDownCopies starts this proxy's copies whose tunnel is down while they should
// run: one with no restart policy (runtime sidecarCreate) after a reboot, a daemon
// restart, a crash or a gate that went down. Never one its owner or the cap stopped,
// nor one its tunnel watchdog stopped, which waits for its owner's Start.
func (m *Manager) startDownCopies(ctx context.Context, p runtime.ProxyProvider, id int64, status []runtime.ProxiedCopy) {
	var down []string
	for _, c := range status {
		if tunnelDown(c) {
			down = append(down, c.Slug)
		}
	}
	if len(down) == 0 {
		return
	}
	ownIP := detectOwnIP(ctx)
	for _, slug := range down {
		m.startDownCopy(ctx, p, id, slug, ownIP)
	}
}

// startDownCopy is one start of startDownCopies, under the service's lock, with
// its record and its proxy read again there: an owner's Stop or the cap that got
// to it first wins, in this Desktop process or another one. A service whose lock
// is taken is left to the next pass.
func (m *Manager) startDownCopy(ctx context.Context, p runtime.ProxyProvider, id int64, slug, ownIP string) {
	ctx, h, release, ok := m.tickHold(ctx, "down", slug)
	if !ok {
		return
	}
	defer release()
	m.startDownCopyHeld(ctx, h, p, id, slug, ownIP)
}

// startDownCopyHeld is startDownCopy under slug's lock. The copy is read again
// there, its containers included: one a cap retry or an owner's Start started
// since the tick's read runs now, and a start would restart it.
func (m *Manager) startDownCopyHeld(ctx context.Context, h HeldSlug, p runtime.ProxyProvider, id int64, slug, ownIP string) {
	now, err := m.readCopyNow(ctx, h, p, id, slug)
	if err != nil || now.capped() || !now.recorded || !now.tunnelDown() {
		return
	}
	r := now.record
	if r.StoppedByCap || r.StoppedByOwner || r.Tripped || m.tickRefusal(r) != nil {
		return
	}
	// Not an event on failure: the start is retried every minute, and events feed
	// the health score.
	if _, err := p.StartProxied(ctx, h, slug, id, m.stopTimeout(slug), specOf(now.def), ownIP, true); runtime.IsTunnelTripped(err) {
		m.noteTrip(h, id, slug)
	}
}

// tickRefusal is why a recorded copy may not start: a tick its service needs now that
// it was not added with. A copy added before the tick existed (Honeygain's account
// risk) stays stopped until its owner adds it again with the tick. A service no
// longer in the catalog needs none here.
func (m *Manager) tickRefusal(c store.ProxiedCopy) error {
	svc, ok := m.catalog.Get(c.Slug)
	if !ok {
		return nil
	}
	missing := proxies.MissingAcknowledgements(svc, c.Acknowledged)
	if len(missing) == 0 {
		return nil
	}
	return errors.New(proxies.MissingText(svc, missing))
}

// copyTickRefusal is tickRefusal for the record of slug through proxy id; none when
// there is no record. err is a failed lookup, which says nothing about the tick.
func (m *Manager) copyTickRefusal(id int64, slug string) (refused, err error) {
	records, err := m.store.ListProxiedCopies(id)
	if err != nil {
		return nil, err
	}
	for _, r := range records {
		if r.Slug == slug {
			return m.tickRefusal(r), nil
		}
	}
	return nil, nil
}

// retryCapStart starts one cap-stopped copy, unless an owner's Start or Stop, or a
// reset, got to it first: the mark is read again under the service's lock, which
// those hold for their whole run. A service whose lock is taken is left to the
// next pass. It reports whether the copy was started.
func (m *Manager) retryCapStart(ctx context.Context, p runtime.ProxyProvider, id int64, slug, ownIP string) bool {
	ctx, h, release, ok := m.tickHold(ctx, "retry", slug)
	if !ok {
		return false
	}
	defer release()
	return m.retryCapStartHeld(ctx, h, p, id, slug, ownIP)
}

// retryCapStartHeld is retryCapStart under slug's lock.
func (m *Manager) retryCapStartHeld(ctx context.Context, h HeldSlug, p runtime.ProxyProvider, id int64, slug, ownIP string) bool {
	// The copy as it is now: an edit while the retry waited reaches the copy, a cap
	// that came back stops the retry, and a copy another change started already
	// is not started again, which would restart it.
	now, err := m.readCopyNow(ctx, h, p, id, slug)
	if err != nil || now.capped() || !now.recorded {
		return false
	}
	r := now.record
	// Not an event either: releaseCapped recorded why it stays stopped.
	if !r.StoppedByCap || r.Tripped || m.tickRefusal(r) != nil {
		return false
	}
	if now.earnerRuns() {
		m.clearCapMark(ctx, h, p, id, slug)
		return false
	}
	d := now.def
	if _, err := p.StartProxied(ctx, h, slug, id, m.stopTimeout(slug), specOf(d), ownIP, true); err != nil {
		if runtime.IsTunnelTripped(err) {
			m.noteTrip(h, id, slug)
		}
		// Not an event: the reset or stop that left the copy marked recorded the first
		// failure, retries run every minute, and events feed the health score.
		return false
	}
	// Cleared inside the service's lock, which stopCapped also takes, and only while the
	// cap is still lifted: a cap that came back during the start keeps the mark, so
	// the next stop and reset still treat the copy as the cap's.
	m.proxy.proxyMu.Lock()
	_, after, err := m.loadProxy(id)
	m.proxy.proxyMu.Unlock()
	if err == nil && after.CappedAt == "" {
		if err := m.store.SetProxiedCopyCapped(h, id, slug, false); err != nil {
			// The next pass sees it running and marked, and clears it then.
			m.store.RecordEvent(slug, "proxied_mark_error", err.Error())
		}
	}
	return true
}

func (m *Manager) stopCapped(ctx context.Context, p runtime.ProxyProvider, id int64, d proxies.Definition, targets map[string]bool) {
	slugs := make([]string, 0, len(targets))
	for slug := range targets {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)
	for _, slug := range slugs {
		m.stopCappedCopy(ctx, p, id, d, slug)
	}
}

// stopCappedCopy stops one copy at the cap under its service's lock, so a
// retry's start and mark clear never interleave with the stop and its mark. A
// service whose lock is taken stays in the notice, and the next pass stops it.
func (m *Manager) stopCappedCopy(ctx context.Context, p runtime.ProxyProvider, id int64, d proxies.Definition, slug string) {
	ctx, h, release, ok := m.tickHold(ctx, "cap-stop", slug)
	if !ok {
		m.proxy.lastMu.Lock()
		if m.proxy.unstopped == nil {
			m.proxy.unstopped = map[int64]map[string]string{}
		}
		if m.proxy.unstopped[id] == nil {
			m.proxy.unstopped[id] = map[string]string{}
		}
		m.proxy.unstopped[id][slug] = "another change of the service is running"
		m.proxy.lastMu.Unlock()
		return
	}
	defer release()
	m.stopCappedCopyHeld(ctx, h, p, id, d, slug)
}

// stopCappedCopyHeld is stopCappedCopy under slug's lock. The cap is read
// again there first: a reset or a cap change that lifted it while the pass
// waited leaves the copy running, never stopped and started again.
func (m *Manager) stopCappedCopyHeld(ctx context.Context, h HeldSlug, p runtime.ProxyProvider, id int64, d proxies.Definition, slug string) {
	if m.held(h, slug) != nil {
		return
	}
	// Only the proxy's cap is read: a copy at the cap is stopped even when its
	// record cannot be read.
	m.proxy.proxyMu.Lock()
	_, s, err := m.loadProxy(id)
	m.proxy.proxyMu.Unlock()
	if err == nil && s.CappedAt == "" {
		m.proxy.lastMu.Lock()
		delete(m.proxy.unstopped[id], slug)
		m.proxy.lastMu.Unlock()
		return
	}
	{
		wasRunning, err := p.StopProxied(ctx, h, slug, id, m.stopTimeout(slug))
		m.proxy.lastMu.Lock()
		if m.proxy.unstopped == nil {
			m.proxy.unstopped = map[int64]map[string]string{}
		}
		if m.proxy.unstopped[id] == nil {
			m.proxy.unstopped[id] = map[string]string{}
		}
		switch {
		case err == nil, runtime.IsNoProxiedCopy(err):
			delete(m.proxy.unstopped[id], slug)
		default:
			m.proxy.unstopped[id][slug] = truncateText(maskSecrets(err.Error(), d), 200)
		}
		m.proxy.lastMu.Unlock()
		if err != nil || !wasRunning {
			return
		}
		// A reset or a cap change may have lifted the cap while the stop ran; then
		// the copy goes back up instead of being marked.
		m.proxy.proxyMu.Lock()
		fresh, s, loadErr := m.loadProxy(id)
		stillCapped := loadErr == nil && s.CappedAt != ""
		if stillCapped {
			_ = m.store.SetProxiedCopyCapped(h, id, slug, true)
		}
		m.proxy.proxyMu.Unlock()
		if stillCapped {
			m.store.RecordEvent(slug, "proxied_capped", fmt.Sprintf("proxy %d", id))
		} else if loadErr == nil {
			refused, lookErr := m.copyTickRefusal(id, slug)
			switch {
			case lookErr != nil:
				// Unknown whether it may start: marked, so the next pass reads its
				// record again and starts it if it may.
				m.store.RecordEvent(slug, "proxied_start_error", lookErr.Error())
				_ = m.store.SetProxiedCopyCapped(h, id, slug, true)
			case refused != nil:
				// Stopped, and not marked: it waits for its owner, not for the cap.
				m.store.RecordEvent(slug, "proxied_start_error", refused.Error())
			default:
				if _, err := p.StartProxied(ctx, h, slug, id, m.stopTimeout(slug), specOf(fresh), detectOwnIP(ctx), true); err != nil {
					if runtime.IsTunnelTripped(err) {
						// Its owner's to start now, never the cap's.
						m.noteTrip(h, id, slug)
						return
					}
					m.store.RecordEvent(slug, "proxied_start_error", maskSecrets(err.Error(), fresh))
					// Marked, so the next pass starts it; unmarked it would stay stopped.
					_ = m.store.SetProxiedCopyCapped(h, id, slug, true)
				}
			}
		}
	}
}
