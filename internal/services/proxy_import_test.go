package services

// The web app's route tests for a pasted list (tests/test_proxy_import.py, TestRoute),
// against the Manager the Wails bindings call. The parser's own cases are in
// internal/proxies/import_test.go; a failed insert adding none is in
// internal/store/proxies_test.go.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeiserX/CashPilot-Desktop/internal/proxies"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

const (
	importTestPassword = "pa:ss@w/rd'$\"#,x" // ggignore: a made-up test value
	importTestUser     = "user-country-us-sid-4f2a"
)

var importTestList = strings.Join([]string{
	"socks5://" + quoteAll(importTestUser) + ":" + quoteAll(importTestPassword) + "@gate.example.net:7000",
	"gate.example.net:7000:user-sid-b:pw",
	"gate.example.net:7000:user-sid-b:pw",
	"https://gate.example.net:443",
	"203.0.113.20:8080",
}, "\n")

// quoteAll percent-encodes every byte but letters, digits and _.-~, as a URL's user
// and password are written.
func quoteAll(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("_.-~", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

func TestImportProxiesDryRunAddsNothing(t *testing.T) {
	m, _, st := newProxyManager(t)
	out, err := m.ImportProxies(importTestList, map[string]string{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if stored, _ := st.ListProxies(); len(stored) != 0 || len(out.Added) != 0 {
		t.Fatalf("a check adds nothing: %d stored, %+v", len(stored), out.Added)
	}
	if want := (ProxyImportCounts{OK: 3, Duplicate: 1, Error: 1}); out.Counts != want {
		t.Fatalf("counts %+v, want %+v", out.Counts, want)
	}
	var numbers []int
	for _, l := range out.Lines {
		numbers = append(numbers, l.Line)
	}
	if fmt.Sprint(numbers) != "[1 2 3 4 5]" {
		t.Fatalf("lines %v", numbers)
	}
}

func TestImportProxiesAddsTheReadyLinesEncryptedWithSharedSettings(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(newFakeProxyProvider(), newTestCatalog(t), st)
	out, err := m.ImportProxies(importTestList, map[string]string{"name_prefix": "isp", "cap_gb": "5", "reset_day": "3"}, true)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := st.ListProxies()
	if err != nil || out.Counts.Added != 3 || len(stored) != 3 {
		t.Fatalf("added %d, stored %d, %v", out.Counts.Added, len(stored), err)
	}
	byName := map[string]proxies.Definition{}
	for _, p := range stored {
		d, s, err := decodeProxy(p)
		if err != nil {
			t.Fatal(err)
		}
		byName[d.Name] = d
		if s.PeriodStart == "" {
			t.Fatalf("a reset day starts its first period now: %s", d.Name)
		}
	}
	if len(byName) != 3 || byName["isp 1"].Name == "" || byName["isp 2"].Name == "" || byName["isp 3"].Name == "" {
		t.Fatalf("names %v", byName)
	}
	first := byName["isp 1"]
	if first.Username != importTestUser || first.Password != importTestPassword || first.CapGB == nil || *first.CapGB != 5 || first.ResetDay == nil || *first.ResetDay != 3 { // ggignore: a made-up test value
		t.Fatalf("first %+v", first)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), importTestPassword) || strings.Contains(string(raw), importTestUser) {
		t.Fatalf("the result must hold no secret: %s", raw)
	}
	_ = st.Close()
	files, _ := filepath.Glob(filepath.Join(dir, "cashpilot-desktop.db*"))
	var blobs []byte
	for _, f := range files {
		b, _ := os.ReadFile(f)
		blobs = append(blobs, b...)
	}
	if !strings.Contains(string(blobs), "proxies") || strings.Contains(string(blobs), importTestPassword) || strings.Contains(string(blobs), importTestUser) {
		t.Fatal("the user and password must be encrypted at rest")
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "cashpilot-desktop.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM proxies WHERE value LIKE '%gate.example.net%'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the definitions must be encrypted: %d %v", n, err)
	}
}

func TestImportProxiesASecondPasteFindsTheFirst(t *testing.T) {
	m, _, _ := newProxyManager(t)
	if _, err := m.ImportProxies(importTestList, map[string]string{}, true); err != nil {
		t.Fatal(err)
	}
	out, err := m.ImportProxies(importTestList, map[string]string{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if out.Counts.Added != 0 {
		t.Fatalf("added %d again", out.Counts.Added)
	}
	for _, l := range out.Lines {
		if (l.Line == 1 || l.Line == 2 || l.Line == 5) && l.DuplicateOfProxy == 0 {
			t.Fatalf("line %d must be marked as stored: %+v", l.Line, l)
		}
	}
}

func TestImportProxiesBadSharedSettingsRefuseTheWholePaste(t *testing.T) {
	m, _, st := newProxyManager(t)
	for _, values := range []map[string]string{
		{"cap_threshold_pct": "5"},
		{"reset_day": "40"},
		{"default_kind": "tailscale"},
	} {
		if _, err := m.ImportProxies(importTestList, values, true); err == nil || !proxies.IsInputError(err) {
			t.Fatalf("%v: want an input error, got %v", values, err)
		}
	}
	if stored, _ := st.ListProxies(); len(stored) != 0 {
		t.Fatalf("a refused paste adds nothing: %d", len(stored))
	}
}

// The default kind applies to a line with no scheme; an http pick adds HTTP proxies.
func TestImportProxiesUsesTheDefaultKind(t *testing.T) {
	m, _, _ := newProxyManager(t)
	out, err := m.ImportProxies("203.0.113.30:3128", map[string]string{"default_kind": "http"}, true)
	if err != nil || out.Counts.Added != 1 {
		t.Fatalf("%+v %v", out, err)
	}
	view, err := m.view(out.Added[0].ID)
	if err != nil || view.Kind != "http" || view.Name != "203.0.113.30:3128" {
		t.Fatalf("%+v %v", view, err)
	}
}

// Two Adds of one list at once (a double click, two windows) add it once: each reads
// the stored proxies only after the other has written them.
func TestImportProxiesTwoAddsAtOnceAddTheListOnce(t *testing.T) {
	m, _, st := newProxyManager(t)
	var wg sync.WaitGroup
	added := make([]int, 2)
	errs := make([]error, 2)
	for i := range added {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := m.ImportProxies(importTestList, map[string]string{}, true)
			added[i], errs[i] = out.Counts.Added, err
		}()
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	stored, _ := st.ListProxies()
	if added[0]+added[1] != 3 || len(stored) != 3 {
		t.Fatalf("added %v, %d stored; want the list once (3)", added, len(stored))
	}
}

// A host past 80 characters, pasted again with another session user, gets a new name
// rather than looping on the cut one, and its refused neighbours show nothing they read.
func TestImportProxiesALongHostGetsANewNameAndARefusedLineShowsNothing(t *testing.T) {
	m, _, _ := newProxyManager(t)
	host := strings.Repeat("a", 70) + ".example.net"
	run := func(text string) ProxyImportResult {
		t.Helper()
		type answer struct {
			out ProxyImportResult
			err error
		}
		done := make(chan answer, 1)
		go func() {
			out, err := m.ImportProxies(text, map[string]string{}, true)
			done <- answer{out, err}
		}()
		select {
		case a := <-done:
			if a.err != nil {
				t.Fatal(a.err)
			}
			return a.out
		case <-time.After(10 * time.Second):
			t.Fatal("ImportProxies did not return")
			return ProxyImportResult{}
		}
	}
	first := run(host + ":8080:user-sid-a:pw")
	second := run(host + ":8080:user-sid-b:pw\n" + host + ":8080:user-sid-c:pw\nalice@gate.example.net:8080")
	if first.Counts.Added != 1 || second.Counts.Added != 2 || second.Counts.Error != 1 {
		t.Fatalf("%+v / %+v", first.Counts, second.Counts)
	}
	names := map[string]bool{}
	for _, a := range append(first.Added, second.Added...) {
		view, err := m.view(a.ID)
		if err != nil || names[view.Name] || len([]rune(view.Name)) > 80 {
			t.Fatalf("%+v %v (names so far %v)", view, err, names)
		}
		names[view.Name] = true
	}
	refused := second.Lines[2]
	raw, _ := json.Marshal(refused)
	if refused.Host != "" || refused.Port != 0 || strings.Contains(string(raw), "alice") || strings.Contains(string(raw), "gate.example") {
		t.Fatalf("a refused line shows what it read: %s", raw)
	}
}
