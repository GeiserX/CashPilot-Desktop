package linuxvm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
)

// The fixtures under testdata/status_guest_*.json are real producer output
// captured by sourcing the pinned CashPilot cc98a41b script
// (internal/linuxvm/script/cashpilot-vm) in bash and running status_json with
// guest_pid returning 2 (unknown), 0 (running) and 1 (stopped).
func readProducerStatusFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read producer fixture %s: %v", name, err)
	}
	return b
}

func TestProducerStatusFixturesParse(t *testing.T) {
	cases := []struct {
		file string
		want string
	}{
		{"status_guest_unknown.json", GuestUnknown},
		{"status_guest_running.json", GuestRunning},
		{"status_guest_stopped.json", GuestStopped},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			s, err := ParseStatus(readProducerStatusFixture(t, c.file))
			if err != nil {
				t.Fatalf("ParseStatus(%s) refused real producer JSON: %v", c.file, err)
			}
			if s.Guest != c.want {
				t.Fatalf("guest = %q, want %q", s.Guest, c.want)
			}
		})
	}
}

func TestProducerStatusFixturesMap(t *testing.T) {
	netCheck := func(st securevm.Status, id string) securevm.Tri {
		for _, c := range st.NetChecks {
			if c.ID == id {
				return c.State
			}
		}
		return ""
	}

	t.Run("guest=unknown shows unknown and never collapses to stopped or running", func(t *testing.T) {
		s, err := ParseStatus(readProducerStatusFixture(t, "status_guest_unknown.json"))
		if err != nil {
			t.Fatalf("ParseStatus: %v", err)
		}
		r := clone(heldReadingsFixture(t))
		r.Status = &s
		st := Map(r)
		if st.Network != securevm.NetUnknown {
			t.Fatalf("network = %q, want %q", st.Network, securevm.NetUnknown)
		}
		if st.Reason != i18n.T("go.linuxvm.guestUnknown") {
			t.Fatalf("reason = %q, want %q", st.Reason, i18n.T("go.linuxvm.guestUnknown"))
		}
		if st.Reason == i18n.T("go.linuxvm.guestStopped") {
			t.Fatalf("guest=unknown collapsed to guestStopped")
		}
		// guest_internet_up in the fixture is only 20 s old, yet internet must
		// stay unknown when the guest is not confirmed running.
		if got := netCheck(st, "internet"); got != securevm.Unknown {
			t.Fatalf("internet check = %q, want %q", got, securevm.Unknown)
		}
	})

	t.Run("guest=stopped shows disconnected with guestStopped", func(t *testing.T) {
		s, err := ParseStatus(readProducerStatusFixture(t, "status_guest_stopped.json"))
		if err != nil {
			t.Fatalf("ParseStatus: %v", err)
		}
		r := clone(heldReadingsFixture(t))
		r.Status = &s
		st := Map(r)
		if st.Network != securevm.NetDisconnected {
			t.Fatalf("network = %q, want %q", st.Network, securevm.NetDisconnected)
		}
		if st.Reason != i18n.T("go.linuxvm.guestStopped") {
			t.Fatalf("reason = %q, want %q", st.Reason, i18n.T("go.linuxvm.guestStopped"))
		}
		if got := netCheck(st, "internet"); got != securevm.Unknown {
			t.Fatalf("internet check = %q, want %q", got, securevm.Unknown)
		}
	})

	t.Run("guest=running shows connected and held", func(t *testing.T) {
		s, err := ParseStatus(readProducerStatusFixture(t, "status_guest_running.json"))
		if err != nil {
			t.Fatalf("ParseStatus: %v", err)
		}
		r := clone(heldReadingsFixture(t))
		r.Status = &s
		st := Map(r)
		if st.Network != securevm.NetConnected {
			t.Fatalf("network = %q, want %q", st.Network, securevm.NetConnected)
		}
		if st.Fence != securevm.FenceHeld {
			t.Fatalf("fence = %q (reason %q), want %q", st.Fence, st.Reason, securevm.FenceHeld)
		}
		if got := netCheck(st, "internet"); got != securevm.Yes {
			t.Fatalf("internet check = %q, want %q", got, securevm.Yes)
		}
	})
}

func TestProducerStatusFixturesEngine(t *testing.T) {
	setupLab := func(t *testing.T, fixture string) *engineLab {
		t.Helper()
		l := newEngineLab(t)
		inBytes, err := json.Marshal(installFixture(t))
		if err != nil {
			t.Fatal(err)
		}
		l.writeFile(InstallFile, string(inBytes), 0o644)
		l.writeFile(KeyFile, l.key+"\n", 0o400)
		l.writeFile(StatusFile, string(readProducerStatusFixture(t, fixture)), 0o644)
		return l
	}

	t.Run("guest=unknown skips worker and stays unknown/unproven", func(t *testing.T) {
		l := setupLab(t, "status_guest_unknown.json")
		st := l.status()
		if l.worker.calls != 0 {
			t.Fatalf("engine called worker %d times on guest=unknown, want 0", l.worker.calls)
		}
		if st.Network != securevm.NetUnknown {
			t.Fatalf("network = %q, want %q", st.Network, securevm.NetUnknown)
		}
		if st.Fence != securevm.FenceUnproven {
			t.Fatalf("fence = %q, want %q", st.Fence, securevm.FenceUnproven)
		}
		if want := i18n.T("go.linuxvm.guestUnknown"); st.Reason != want {
			t.Fatalf("reason = %q, want %q", st.Reason, want)
		}
		for _, c := range st.NetChecks {
			if c.State != securevm.Unknown {
				t.Fatalf("netCheck %s = %q, want %q", c.ID, c.State, securevm.Unknown)
			}
		}
	})

	t.Run("guest=stopped skips worker and stays disconnected", func(t *testing.T) {
		l := setupLab(t, "status_guest_stopped.json")
		st := l.status()
		if l.worker.calls != 0 {
			t.Fatalf("engine called worker %d times on guest=stopped, want 0", l.worker.calls)
		}
		if st.Network != securevm.NetDisconnected {
			t.Fatalf("network = %q, want %q", st.Network, securevm.NetDisconnected)
		}
		if st.Fence != securevm.FenceUnproven {
			t.Fatalf("fence = %q, want %q", st.Fence, securevm.FenceUnproven)
		}
	})

	t.Run("guest=running queries worker and reaches connected/held", func(t *testing.T) {
		l := setupLab(t, "status_guest_running.json")
		st := l.status()
		if l.worker.calls == 0 {
			t.Fatal("engine did not call worker on guest=running")
		}
		if st.Network != securevm.NetConnected {
			t.Fatalf("network = %q (reason %q), want %q", st.Network, st.Reason, securevm.NetConnected)
		}
		if st.Fence != securevm.FenceHeld {
			t.Fatalf("fence = %q (reason %q), want %q", st.Fence, st.Reason, securevm.FenceHeld)
		}
	})
}
