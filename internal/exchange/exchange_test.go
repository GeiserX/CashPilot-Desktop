package exchange

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	coinGeckoBody   = `{"mysterium":{"usd":0.25}}`
	frankfurterBody = `{"amount":1,"base":"USD","rates":{"EUR":0.9,"GBP":0.8}}`
)

// toggleHandler serves a canned JSON body but can be flipped to return HTTP 500
// to exercise the stale-graceful path. It is safe for concurrent use.
type toggleHandler struct {
	body string
	fail atomic.Bool
}

func (h *toggleHandler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	if h.fail.Load() {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, h.body)
}

// errRoundTripper fails every request at the transport layer.
type errRoundTripper struct{}

func (errRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("transport boom")
}

func approx(got, want float64) bool {
	return math.Abs(got-want) <= 1e-6
}

// newTestService wires a Service to two httptest servers, using only MYST so
// the crypto cache is exactly {"MYST": 0.25} after a refresh.
func newTestService(t *testing.T) (*Service, *toggleHandler, *toggleHandler) {
	t.Helper()
	cg := &toggleHandler{body: coinGeckoBody}
	fr := &toggleHandler{body: frankfurterBody}
	cgSrv := httptest.NewServer(cg)
	frSrv := httptest.NewServer(fr)
	t.Cleanup(cgSrv.Close)
	t.Cleanup(frSrv.Close)

	svc := NewService(
		WithBaseURLs(cgSrv.URL, frSrv.URL),
		WithHTTPClient(&http.Client{Timeout: 5 * time.Second}),
		WithCryptoIDs(map[string]string{"MYST": "mysterium"}),
	)
	return svc, cg, fr
}

func TestRefreshAndConvert(t *testing.T) {
	svc, _, _ := newTestService(t)

	if !svc.Stale() {
		t.Fatal("expected Stale() == true before the first refresh")
	}

	if err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh returned error: %v", err)
	}

	if svc.Stale() {
		t.Fatal("expected Stale() == false after a successful refresh")
	}

	// ToUSD: crypto multiplies (4 * 0.25 == 1.0).
	if got, ok := svc.ToUSD(4, "MYST"); !ok || !approx(got, 1.0) {
		t.Fatalf("ToUSD(4, MYST) = (%v, %v), want (1.0, true)", got, ok)
	}
	// ToUSD: fiat divides (10 / 0.9).
	if got, ok := svc.ToUSD(10, "EUR"); !ok || !approx(got, 10.0/0.9) {
		t.Fatalf("ToUSD(10, EUR) = (%v, %v), want (~11.11, true)", got, ok)
	}
	// ToUSD: USD is identity.
	if got, ok := svc.ToUSD(5, "USD"); !ok || !approx(got, 5) {
		t.Fatalf("ToUSD(5, USD) = (%v, %v), want (5, true)", got, ok)
	}
	// Reward points are non-convertible.
	if got, ok := svc.ToUSD(1, "GRASS"); ok {
		t.Fatalf("ToUSD(1, GRASS) = (%v, %v), want ok=false", got, ok)
	}
	// Unknown token is non-convertible.
	if got, ok := svc.ToUSD(1, "DOGE"); ok {
		t.Fatalf("ToUSD(1, DOGE) = (%v, %v), want ok=false", got, ok)
	}

	// ToDisplay routes crypto -> USD -> fiat: 4 MYST -> 1 USD -> 0.9 EUR.
	if got, ok := svc.ToDisplay(4, "MYST", "EUR"); !ok || !approx(got, 0.9) {
		t.Fatalf("ToDisplay(4, MYST, EUR) = (%v, %v), want (0.9, true)", got, ok)
	}
	// FromUSD into crypto divides: 1 USD / 0.25 == 4 MYST.
	if got, ok := svc.FromUSD(1, "MYST"); !ok || !approx(got, 4) {
		t.Fatalf("FromUSD(1, MYST) = (%v, %v), want (4, true)", got, ok)
	}

	// Convertible reflects membership.
	for _, c := range []string{"USD", "EUR", "MYST"} {
		if !svc.Convertible(c) {
			t.Fatalf("Convertible(%q) = false, want true", c)
		}
	}
	for _, c := range []string{"GRASS", "DOGE"} {
		if svc.Convertible(c) {
			t.Fatalf("Convertible(%q) = true, want false", c)
		}
	}

	// Snapshot is a deep copy that reflects the fetched rates.
	snap := svc.Snapshot()
	if !approx(snap.CryptoUSD["MYST"], 0.25) || !approx(snap.Fiat["EUR"], 0.9) || !approx(snap.Fiat["USD"], 1.0) {
		t.Fatalf("Snapshot rates mismatch: %+v", snap)
	}
	if snap.LastUpdated == "" {
		t.Fatal("Snapshot.LastUpdated should be set after a refresh")
	}
	snap.Fiat["EUR"] = 999 // mutate the copy...
	if got, ok := svc.ToUSD(10, "EUR"); !ok || !approx(got, 10.0/0.9) {
		t.Fatalf("Snapshot mutation leaked into the cache: ToUSD(10, EUR) = (%v, %v)", got, ok)
	}
}

func TestDefaultMoneroRate(t *testing.T) {
	cg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(","+r.URL.Query().Get("ids")+",", ",monero,") {
			t.Errorf("CoinGecko request did not include monero: %s", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `{"monero":{"usd":200}}`)
	}))
	t.Cleanup(cg.Close)
	fr := httptest.NewServer(&toggleHandler{body: frankfurterBody})
	t.Cleanup(fr.Close)
	svc := NewService(WithBaseURLs(cg.URL, fr.URL))
	if err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got, ok := svc.ToUSD(0.01, "XMR"); !ok || got != 2 {
		t.Fatalf("ToUSD(0.01, XMR) = (%v, %v), want (2, true)", got, ok)
	}
}

func TestDefaultKaspaRate(t *testing.T) {
	cg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(","+r.URL.Query().Get("ids")+",", ",kaspa,") {
			t.Errorf("CoinGecko request did not include kaspa: %s", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `{"kaspa":{"usd":0.05}}`)
	}))
	t.Cleanup(cg.Close)
	fr := httptest.NewServer(&toggleHandler{body: frankfurterBody})
	t.Cleanup(fr.Close)
	svc := NewService(WithBaseURLs(cg.URL, fr.URL))
	if err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got, ok := svc.ToUSD(40, "KAS"); !ok || got != 2 {
		t.Fatalf("ToUSD(40, KAS) = (%v, %v), want (2, true)", got, ok)
	}
}

func TestDefaultEthereumClassicRate(t *testing.T) {
	cg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(","+r.URL.Query().Get("ids")+",", ",ethereum-classic,") {
			t.Errorf("CoinGecko request did not include ethereum-classic: %s", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `{"ethereum-classic":{"usd":20}}`)
	}))
	t.Cleanup(cg.Close)
	fr := httptest.NewServer(&toggleHandler{body: frankfurterBody})
	t.Cleanup(fr.Close)
	svc := NewService(WithBaseURLs(cg.URL, fr.URL))
	if err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got, ok := svc.ToUSD(0.1, "ETC"); !ok || got != 2 {
		t.Fatalf("ToUSD(0.1, ETC) = (%v, %v), want (2, true)", got, ok)
	}
}

// unMineable pays in the coin the miner picks; the web prices the same five.
func TestDefaultUnMineableCoinRates(t *testing.T) {
	want := map[string]string{"BNB": "binancecoin", "DOGE": "dogecoin", "LTC": "litecoin", "SHIB": "shiba-inu", "TRX": "tron"}
	cg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ids := "," + r.URL.Query().Get("ids") + ","
		for _, id := range want {
			if !strings.Contains(ids, ","+id+",") {
				t.Errorf("CoinGecko request did not include %s: %s", id, r.URL.RawQuery)
			}
		}
		_, _ = io.WriteString(w, `{"binancecoin":{"usd":600},"dogecoin":{"usd":0.2},"litecoin":{"usd":80},"shiba-inu":{"usd":0.00001},"tron":{"usd":0.25}}`)
	}))
	t.Cleanup(cg.Close)
	fr := httptest.NewServer(&toggleHandler{body: frankfurterBody})
	t.Cleanup(fr.Close)
	svc := NewService(WithBaseURLs(cg.URL, fr.URL))
	if err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	for coin, usd := range map[string]float64{"BNB": 600, "DOGE": 2, "LTC": 80, "SHIB": 1, "TRX": 0.25} {
		amount := 1.0
		switch coin {
		case "DOGE":
			amount = 10
		case "SHIB":
			amount = 100000
		}
		if got, ok := svc.ToUSD(amount, coin); !ok || math.Abs(got-usd) > 1e-9 {
			t.Errorf("ToUSD(%v, %s) = (%v, %v), want (%v, true)", amount, coin, got, ok, usd)
		}
	}
}

func TestStaleGracefulOnHTTP500(t *testing.T) {
	svc, cg, fr := newTestService(t)

	if err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("initial Refresh returned error: %v", err)
	}

	// A 500 from CoinGecko must keep the last-good cache and return an error.
	cg.fail.Store(true)
	if err := svc.Refresh(context.Background()); err == nil {
		t.Fatal("expected Refresh to error on CoinGecko HTTP 500")
	}
	assertCachePreserved(t, svc)

	// A 500 from Frankfurter (crypto healthy again) is also fully rejected.
	cg.fail.Store(false)
	fr.fail.Store(true)
	if err := svc.Refresh(context.Background()); err == nil {
		t.Fatal("expected Refresh to error on Frankfurter HTTP 500")
	}
	assertCachePreserved(t, svc)
}

func TestRefreshTransportErrorKeepsUSD(t *testing.T) {
	svc := NewService(
		WithBaseURLs("http://example.invalid", "http://example.invalid"),
		WithHTTPClient(&http.Client{Transport: errRoundTripper{}}),
		WithCryptoIDs(map[string]string{"MYST": "mysterium"}),
	)

	if err := svc.Refresh(context.Background()); err == nil {
		t.Fatal("expected Refresh to return an error when the transport fails")
	}
	if !svc.Stale() {
		t.Fatal("cache should be stale after an all-failing refresh")
	}
	// USD is intrinsic and must convert even with an empty cache.
	if got, ok := svc.ToUSD(5, "USD"); !ok || !approx(got, 5) {
		t.Fatalf("ToUSD(5, USD) = (%v, %v), want (5, true)", got, ok)
	}
	if got, ok := svc.FromUSD(5, "USD"); !ok || !approx(got, 5) {
		t.Fatalf("FromUSD(5, USD) = (%v, %v), want (5, true)", got, ok)
	}
	// Anything requiring a fetched rate is non-convertible.
	if _, ok := svc.ToUSD(1, "EUR"); ok {
		t.Fatal("ToUSD(1, EUR) should be non-convertible with an empty cache")
	}
}

func TestEnsureFreshRefreshesOnce(t *testing.T) {
	svc, _, _ := newTestService(t)

	// First call kicks a background refresh (the cache was never fetched). It is
	// non-blocking, so poll until the async refresh has populated the cache.
	svc.EnsureFresh(context.Background())
	waitUntil(t, 2*time.Second, func() bool { return !svc.Stale() })
	before := svc.Snapshot().LastUpdated

	// A second call within CacheTTL sees a fresh cache and must NOT refetch.
	svc.EnsureFresh(context.Background())
	time.Sleep(50 * time.Millisecond) // give any (erroneous) background refresh a chance to run
	if after := svc.Snapshot().LastUpdated; after != before {
		t.Fatalf("EnsureFresh refetched inside CacheTTL: %q -> %q", before, after)
	}
}

// blockingRoundTripper blocks every request until release is closed, simulating a
// hung HTTP GET. It reports the first request via hit (buffered, size 1).
type blockingRoundTripper struct {
	release chan struct{}
	hit     chan struct{}
}

func (b *blockingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	select {
	case b.hit <- struct{}{}:
	default:
	}
	<-b.release
	return nil, errors.New("released")
}

// TestEnsureFreshNonBlocking pins fix 3: EnsureFresh must return promptly even
// when the underlying HTTP transport hangs forever, because it kicks the refresh
// onto a background goroutine guarded by a single-flight flag. A second call
// while the first refresh is still in flight must also return immediately and
// must not stack a second refresh.
func TestEnsureFreshNonBlocking(t *testing.T) {
	rt := &blockingRoundTripper{release: make(chan struct{}), hit: make(chan struct{}, 1)}
	defer close(rt.release) // let the background goroutine unwind at the end
	svc := NewService(
		WithBaseURLs("http://cg.invalid", "http://fr.invalid"),
		WithHTTPClient(&http.Client{Transport: rt}),
		WithCryptoIDs(map[string]string{"MYST": "mysterium"}),
	)

	returned := make(chan struct{})
	go func() {
		svc.EnsureFresh(context.Background())
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("EnsureFresh blocked on a hung HTTP transport; it must return immediately")
	}

	// The background refresh actually started (the transport was hit) and the cache
	// stays stale until it completes.
	select {
	case <-rt.hit:
	case <-time.After(2 * time.Second):
		t.Fatal("expected EnsureFresh to kick a background refresh")
	}
	if !svc.Stale() {
		t.Fatal("cache must remain stale while the background refresh is still hung")
	}

	// A second EnsureFresh while the first is still in flight must also return
	// immediately (single-flight: it does not stack or block).
	returned2 := make(chan struct{})
	go func() {
		svc.EnsureFresh(context.Background())
		close(returned2)
	}()
	select {
	case <-returned2:
	case <-time.After(2 * time.Second):
		t.Fatal("a second EnsureFresh blocked; single-flight must return immediately")
	}
}

// waitUntil polls cond up to timeout, failing the test if it never becomes true.
func waitUntil(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !cond() {
		t.Fatal("condition not met within timeout")
	}
}

func TestIsPoints(t *testing.T) {
	svc := NewService()
	// GRASS is a declared reward point (case-insensitive), regardless of rates.
	for _, c := range []string{"GRASS", "grass", "Grass"} {
		if !svc.IsPoints(c) {
			t.Fatalf("IsPoints(%q) = false, want true", c)
		}
	}
	// Priceable currencies (and unknown tokens) are never points — classification
	// is by intent, not by whether a live rate happens to exist.
	for _, c := range []string{"USD", "EUR", "MYST", "DOGE"} {
		if svc.IsPoints(c) {
			t.Fatalf("IsPoints(%q) = true, want false", c)
		}
	}
}

// TestConvertibleRequiresPositiveRate pins the L5 fix: a currency present in the
// cache with a non-positive rate is NOT convertible (it would "convert" to 0), so
// Convertible must apply the same rate>0 guard ToUSD/FromUSD enforce — otherwise it
// labels a zero-priced token convertible while the conversion yields 0.
func TestConvertibleRequiresPositiveRate(t *testing.T) {
	svc := NewService(WithCryptoIDs(map[string]string{"MYST": "mysterium"}))
	// Inject rates directly (single goroutine, no concurrent access): a crypto token
	// and a fiat currency both PRESENT but priced at 0, plus one healthy fiat.
	svc.mu.Lock()
	svc.cryptoUSD = map[string]float64{"MYST": 0}
	svc.fiat = map[string]float64{"USD": 1.0, "ZWL": 0, "EUR": 0.9}
	svc.mu.Unlock()

	// USD is intrinsic and a healthy positive fiat rate is convertible.
	if !svc.Convertible("USD") || !svc.Convertible("EUR") {
		t.Fatal("Convertible(USD)/Convertible(EUR) = false, want true")
	}
	// Present-but-zero rates must NOT be convertible (the bug returned true here), and
	// this must agree with ToUSD, which already guards rate>0.
	for _, c := range []string{"MYST", "ZWL"} {
		if svc.Convertible(c) {
			t.Fatalf("Convertible(%q) = true, want false (a zero rate is not usable)", c)
		}
		if _, ok := svc.ToUSD(1, c); ok {
			t.Fatalf("ToUSD(1, %q) ok = true, want false (must agree with Convertible)", c)
		}
	}
	// An unknown currency remains non-convertible.
	if svc.Convertible("DOGE") {
		t.Fatal("Convertible(DOGE) = true, want false")
	}
}

// assertCachePreserved checks the last-good rates survived a failed refresh.
func assertCachePreserved(t *testing.T, svc *Service) {
	t.Helper()
	if got, ok := svc.ToUSD(4, "MYST"); !ok || !approx(got, 1.0) {
		t.Fatalf("stale cache lost MYST: ToUSD(4, MYST) = (%v, %v)", got, ok)
	}
	if got, ok := svc.ToUSD(10, "EUR"); !ok || !approx(got, 10.0/0.9) {
		t.Fatalf("stale cache lost EUR: ToUSD(10, EUR) = (%v, %v)", got, ok)
	}
	if got, ok := svc.ToUSD(5, "USD"); !ok || !approx(got, 5) {
		t.Fatalf("USD must still convert: ToUSD(5, USD) = (%v, %v)", got, ok)
	}
}

// Pearl (PRL), mined by SRBMiner-Multi and KRig, is priced as the web prices it.
func TestDefaultPearlRate(t *testing.T) {
	cg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(","+r.URL.Query().Get("ids")+",", ",pearl-2,") {
			t.Errorf("CoinGecko request did not include pearl-2: %s", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `{"pearl-2":{"usd":0.5}}`)
	}))
	t.Cleanup(cg.Close)
	fr := httptest.NewServer(&toggleHandler{body: frankfurterBody})
	t.Cleanup(fr.Close)
	svc := NewService(WithBaseURLs(cg.URL, fr.URL))
	if err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got, ok := svc.ToUSD(4, "PRL"); !ok || got != 2 {
		t.Fatalf("ToUSD(4, PRL) = (%v, %v), want (2, true)", got, ok)
	}
}

// Quantus (QTC), mined by KRig, is priced as the web prices it.
func TestDefaultQuantusRate(t *testing.T) {
	cg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(","+r.URL.Query().Get("ids")+",", ",quantus,") {
			t.Errorf("CoinGecko request did not include quantus: %s", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `{"quantus":{"usd":0.5}}`)
	}))
	t.Cleanup(cg.Close)
	fr := httptest.NewServer(&toggleHandler{body: frankfurterBody})
	t.Cleanup(fr.Close)
	svc := NewService(WithBaseURLs(cg.URL, fr.URL))
	if err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got, ok := svc.ToUSD(4, "QTC"); !ok || got != 2 {
		t.Fatalf("ToUSD(4, QTC) = (%v, %v), want (2, true)", got, ok)
	}
}

// The Kryptex Pool GPU coins mined by SRBMiner-Multi are priced as the web prices them.
func TestDefaultKryptexGPUCoinRates(t *testing.T) {
	ids := map[string]string{"RVN": "ravencoin", "ERG": "ergo", "XEL": "xelis", "QUAI": "quai-network"}
	cg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := "," + r.URL.Query().Get("ids") + ","
		body := "{"
		for _, id := range ids {
			if !strings.Contains(got, ","+id+",") {
				t.Errorf("CoinGecko request did not include %s: %s", id, r.URL.RawQuery)
			}
			if len(body) > 1 {
				body += ","
			}
			body += `"` + id + `":{"usd":0.5}`
		}
		_, _ = io.WriteString(w, body+"}")
	}))
	t.Cleanup(cg.Close)
	fr := httptest.NewServer(&toggleHandler{body: frankfurterBody})
	t.Cleanup(fr.Close)
	svc := NewService(WithBaseURLs(cg.URL, fr.URL))
	if err := svc.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	for ticker := range ids {
		if got, ok := svc.ToUSD(4, ticker); !ok || got != 2 {
			t.Errorf("ToUSD(4, %s) = (%v, %v), want (2, true)", ticker, got, ok)
		}
	}
}
