package engineid_test

import (
	"testing"

	"github.com/GeiserX/CashPilot-Desktop/internal/engineid"
)

// Two reads of an engine are one engine at one address with the same ID, or,
// when neither names an ID, on the same socket file. A missing name is never
// proof: an ID on one side only, or a read that names nothing to check, is
// never the same engine, itself included.
func TestSameTruthTable(t *testing.T) {
	const at = "unix:///var/run/docker.sock"
	const tcp = "tcp://203.0.113.7:2376"
	sock := engineid.SocketID{Dev: 1, Ino: 7}
	other := engineid.SocketID{Dev: 1, Ino: 8}
	first := engineid.Ref{Addr: at, Socket: sock, Daemon: "engine-a"}
	noID := engineid.Ref{Addr: at, Socket: sock}
	for _, c := range []struct {
		name       string
		r, o       engineid.Ref
		same       bool
		verifiable bool // of r
	}{
		{"zero and zero", engineid.Ref{}, engineid.Ref{}, false, false},
		{"the same read", first, first, true, true},
		{"the same ID on another socket file (a restart)", first, engineid.Ref{Addr: at, Socket: other, Daemon: "engine-a"}, true, true},
		{"another ID at the path", first, engineid.Ref{Addr: at, Socket: other, Daemon: "engine-b"}, false, true},
		{"another ID on the same socket file", first, engineid.Ref{Addr: at, Socket: sock, Daemon: "engine-b"}, false, true},
		{"an ID on one side only, the same socket file", first, noID, false, true},
		{"an ID on one side only, another socket file", first, engineid.Ref{Addr: at, Socket: other}, false, true},
		{"no ID on either side, the same socket file", noID, noID, true, true},
		{"no ID on either side, another socket file", noID, engineid.Ref{Addr: at, Socket: other}, false, true},
		{"another address, the same ID and socket file", first, engineid.Ref{Addr: "unix:///run/user/1000/docker.sock", Socket: sock, Daemon: "engine-a"}, false, true},
		{"tcp, the same ID", engineid.Ref{Addr: tcp, Daemon: "engine-a"}, engineid.Ref{Addr: tcp, Daemon: "engine-a"}, true, true},
		{"tcp, an ID on one side only", engineid.Ref{Addr: tcp, Daemon: "engine-a"}, engineid.Ref{Addr: tcp}, false, true},
		{"tcp with no ID, itself", engineid.Ref{Addr: tcp}, engineid.Ref{Addr: tcp}, false, false},
		{"a socket never read, itself", engineid.Ref{Addr: at}, engineid.Ref{Addr: at}, false, false},
	} {
		if got, back := c.r.Same(c.o), c.o.Same(c.r); got != c.same || back != c.same {
			t.Errorf("%s: Same = %v, back %v, want %v", c.name, got, back, c.same)
		}
		if got := c.r.Verifiable(); got != c.verifiable {
			t.Errorf("%s: Verifiable = %v, want %v", c.name, got, c.verifiable)
		}
	}
}
