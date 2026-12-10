package services

import (
	"context"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/ipscore"
)

// Each known exit carries the engine's score, worked out from one call when the
// list is read; an unknown exit carries none.
func TestListProxiesScoresEachKnownExit(t *testing.T) {
	m, _, _, id, _ := tripSetup(t, "")
	ctx := context.Background()

	views, err := m.ListProxies()
	if err != nil || len(views) != 1 {
		t.Fatalf("%+v %v", views, err)
	}
	if views[0].LastExitScore != nil {
		t.Fatal("a score with no engine wired in")
	}

	var calls [][]string
	m.SetExitScorer(func(ips []string) map[string]ipscore.Score {
		calls = append(calls, append([]string(nil), ips...))
		out := map[string]ipscore.Score{}
		for _, ip := range ips {
			out[ip] = ipscore.Score{IP: ip, Verdict: map[string]string{"203.0.113.9": ipscore.Poor, "203.0.113.7": ipscore.Fair}[ip], State: ipscore.LocalOnly, Mode: "local"}
		}
		return out
	})
	// Before any test or tick, no exit is known: nothing to score, no call.
	views, _ = m.ListProxies()
	if views[0].LastExitScore != nil || len(calls) != 0 {
		t.Fatalf("scored an unknown exit: %+v %v", views[0].LastExitScore, calls)
	}
	if views[0].Copies[0].ExitScore != nil {
		t.Fatal("a copy with no exit got a score")
	}

	if _, err := m.TestProxy(ctx, id); err != nil {
		t.Fatal(err)
	}
	views, _ = m.ListProxies()
	if v := views[0]; v.LastExitIP != "203.0.113.9" || v.LastExitScore == nil || v.LastExitScore.Verdict != ipscore.Poor || v.LastExitScore.IP != "203.0.113.9" {
		t.Fatalf("proxy exit score after a test: %s %+v", v.LastExitIP, v.LastExitScore)
	}
	// The tick reads the copy's exit inside its tunnel, and the proxy's last exit
	// follows it.
	if _, err := m.ProxyTick(ctx); err != nil {
		t.Fatal(err)
	}
	calls = nil
	views, err = m.ListProxies()
	if err != nil {
		t.Fatal(err)
	}
	c := views[0].Copies[0]
	if c.ExitIP != "203.0.113.7" || c.ExitScore == nil || c.ExitScore.Verdict != ipscore.Fair {
		t.Fatalf("copy exit score: %s %+v", c.ExitIP, c.ExitScore)
	}
	if v := views[0]; v.LastExitScore == nil || v.LastExitScore.IP != v.LastExitIP {
		t.Fatalf("proxy exit score after the tick: %s %+v", v.LastExitIP, v.LastExitScore)
	}
	if len(calls) != 1 {
		t.Fatalf("%d engine calls for one read, want 1", len(calls))
	}
	// One address asked once, however many views show it.
	seen := map[string]bool{}
	for _, ip := range calls[0] {
		if seen[ip] {
			t.Fatalf("asked about %s twice: %v", ip, calls[0])
		}
		seen[ip] = true
	}
}
