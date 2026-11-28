package runtime

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/catalog"
	"github.com/GeiserX/CashPilot-Desktop/internal/proxies"
)

// The catalog as shipped, behind a proxy, as the web's table says it: Bitping and
// Mysterium run in an isolated tunnel after their ticks, Mysterium only through a
// Tailscale exit node, and the services that need an inbound port or the GPU stay
// refused. Each earner that runs is checked through the runtime's own backstop too.
func TestTheCatalogBehindAProxy(t *testing.T) {
	withTestTunnel(t)
	cat, err := catalog.LoadEmbedded(os.DirFS(filepath.Join("..", "..")))
	if err != nil {
		t.Fatalf("load catalog: %v", err)
	}
	tail := ProxySpec{Kind: "tailscale", AuthKey: "tskey-SECRET", ExitNode: "100.64.0.9"}
	for _, c := range []struct {
		slug  string
		ticks []string
		proxy ProxySpec
	}{
		{"bitping", []string{proxies.AckNetRaw}, testSpec()},
		{"mysterium", []string{proxies.AckNetAdmin, proxies.AckTunDevice, proxies.AckNoInbound}, tail},
	} {
		svc, ok := cat.Get(c.slug)
		if !ok {
			t.Fatalf("the catalog has no %s entry", c.slug)
		}
		if why := proxies.Refusal(svc); why != "" {
			t.Fatalf("%s is refused: %s", c.slug, why)
		}
		if got := proxies.Acknowledgements(svc); !slices.Equal(got, c.ticks) {
			t.Fatalf("%s ticks = %v, want %v", c.slug, got, c.ticks)
		}
		if !isolatedEarner(svc) {
			t.Fatalf("%s must run in an isolated tunnel", c.slug)
		}
		env := map[string]string{}
		for _, e := range svc.Docker.Env {
			env[e.Key] = "x"
		}
		req := ProxiedDeploy{Slug: c.slug, ProxyID: 3, Service: svc, Env: env, Proxy: c.proxy, OwnIP: "192.0.2.1", Acknowledged: c.ticks}
		opts, err := earnerCreate(req, "inner", svc.Docker.Image, "linux")
		if err != nil {
			t.Fatalf("%s: the runtime refused it: %v", c.slug, err)
		}
		if len(opts.HostConfig.PortBindings) != 0 {
			t.Fatalf("%s: a copy publishes nothing: %v", c.slug, opts.HostConfig.PortBindings)
		}
	}
	mysterium, _ := cat.Get("mysterium")
	if proxies.KindRefusal(mysterium, "socks5") == "" || proxies.KindRefusal(mysterium, "http") == "" {
		t.Fatal("Mysterium must be refused through SOCKS5 and HTTP")
	}
	for _, slug := range []string{"storj", "sia-hostd", "anyone-protocol", "srbminer-multi"} {
		if svc, ok := cat.Get(slug); ok && proxies.Refusal(svc) == "" {
			t.Errorf("%s must stay refused behind a proxy", slug)
		}
	}
}
