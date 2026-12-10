package services

import (
	"encoding/json"

	"github.com/GeiserX/CashPilot-Desktop/internal/proxies"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

// A pasted list of proxies (proxies.ParseImport), the web app's POST
// /api/proxies/import (GeiserX/CashPilot#1210). The owner checks the list first and
// adds nothing until they confirm. Add is sent the text and settings that were
// checked and reads them again, so what is added is what the parser reads now,
// never a list of lines the window kept.

// importShared are the settings one paste shares across its proxies; the rest come
// from each line. Clean reads them under the same names as the Add a proxy form.
var importShared = []string{"rotating", "cap_gb", "cap_threshold_pct", "reset_day"}

// ProxyImportAdded is one proxy a paste added: its line and its new id.
type ProxyImportAdded struct {
	Line int   `json:"line"`
	ID   int64 `json:"id"`
}

// ProxyImportCounts sum up a paste: lines ready to add, duplicates of an earlier line
// or a stored proxy, refused lines, and proxies added.
type ProxyImportCounts struct {
	OK        int `json:"ok"`
	Duplicate int `json:"duplicate"`
	Error     int `json:"error"`
	Added     int `json:"added"`
}

// ProxyImportResult is what checking or adding a paste reports. It never holds a
// user, a password or a line's text: only what the preview table shows.
type ProxyImportResult struct {
	Lines  []proxies.ImportView `json:"lines"`
	Added  []ProxyImportAdded   `json:"added"`
	Counts ProxyImportCounts    `json:"counts"`
}

// ImportProxies reads a pasted list and, when apply is set, adds every ready line in
// one transaction. values carry default_kind (socks5 or http, for a line with no
// scheme), name_prefix, and the shared settings in importShared. A refused paste or
// bad shared settings fail the whole request and add nothing.
func (m *Manager) ImportProxies(text string, values map[string]string, apply bool) (ProxyImportResult, error) {
	kind := values["default_kind"]
	if kind == "" {
		kind = "socks5"
	}
	lines, err := proxies.ParseImport(text, kind)
	if err != nil {
		return ProxyImportResult{}, err
	}
	shared := map[string]string{}
	for _, k := range importShared {
		if v, ok := values[k]; ok {
			shared[k] = v
		}
	}
	// The shared settings are checked once, on a stand-in, so a bad cap is one error
	// for the request rather than the same error on every line.
	if _, err := proxies.Clean(proxies.ImportValues(proxies.ImportLine{Kind: "socks5", Host: "example.net", Port: 1}, "x", shared), nil); err != nil {
		return ProxyImportResult{}, err
	}
	// One paste at a time, from the read of the stored proxies to the insert: two
	// Adds that overlapped would each read the list before the other wrote it, and
	// both would add every line.
	m.proxy.importMu.Lock()
	defer m.proxy.importMu.Unlock()
	stored, err := m.store.ListProxies()
	if err != nil {
		return ProxyImportResult{}, err
	}
	definitions := make(map[int64]proxies.Definition, len(stored))
	taken := make([]string, 0, len(stored))
	for _, p := range stored {
		d, _, err := decodeProxy(p)
		if err != nil {
			return ProxyImportResult{}, err
		}
		definitions[p.ID] = d
		taken = append(taken, d.Name)
	}
	proxies.MarkStored(lines, proxies.ExistingKeys(definitions))
	names := proxies.ImportNames(lines, values["name_prefix"], taken)

	type ready struct {
		line int
		item store.NewProxy
	}
	var items []ready
	for i := range lines {
		l := &lines[i]
		if !l.OK() {
			continue
		}
		d, err := proxies.Clean(proxies.ImportValues(*l, names[l.Number], shared), nil)
		if err != nil {
			// Clean's messages name a field, never its value.
			l.Refuse(err.Error())
			continue
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return ProxyImportResult{}, err
		}
		var state []byte
		if d.ResetDay != nil && *d.ResetDay > 0 {
			// As for one proxy: a reset day starts its first period now, or the first
			// tick would take it for a missed reset.
			if state, err = json.Marshal(proxies.ResetState(proxies.State{}, proxyNow().UTC())); err != nil {
				return ProxyImportResult{}, err
			}
		}
		items = append(items, ready{l.Number, store.NewProxy{Definition: raw, State: state}})
	}

	out := ProxyImportResult{Lines: make([]proxies.ImportView, 0, len(lines)), Added: []ProxyImportAdded{}}
	if apply && len(items) > 0 {
		batch := make([]store.NewProxy, len(items))
		for i, r := range items {
			batch[i] = r.item
		}
		ids, err := m.store.InsertProxies(batch)
		if err != nil {
			return ProxyImportResult{}, err
		}
		for i, r := range items {
			out.Added = append(out.Added, ProxyImportAdded{Line: r.line, ID: ids[i]})
		}
	}
	for _, l := range lines {
		out.Lines = append(out.Lines, l.View())
		if l.DuplicateOfLine != 0 || l.DuplicateOfProxy != 0 {
			out.Counts.Duplicate++
		}
		if l.Error != "" {
			out.Counts.Error++
		}
	}
	out.Counts.OK = len(items)
	out.Counts.Added = len(out.Added)
	return out, nil
}
