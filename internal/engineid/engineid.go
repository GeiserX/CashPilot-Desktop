// Package engineid names one Docker engine as a session read it, so a fact
// read on one session can be compared with one read on another (Same). It
// imports only the standard library, so the store, the allowlist and the
// sweep can all use it.
package engineid

// SocketID names one socket file by its device and inode, as fstat of the
// held file gave them. Zero is no socket file: an engine over tcp.
type SocketID struct {
	Dev uint64 `json:"dev"`
	Ino uint64 `json:"ino"`
}

// Ref names one engine a session read: Addr is its address (unix:///abs
// after symlinks, or tcp://h:p[/base]), Socket is the socket file the
// session dialled there, zero over tcp, and Daemon is the ID the engine gave
// on /info, the same on two reads on the session's one connection. Docker
// keeps that ID across restarts. "" is an engine that gave none, or a new
// one on each read, as Podman's compat API does, or one that refuses /info.
// An engine is never named again by resolving Addr later (Same).
type Ref struct {
	Addr   string
	Socket SocketID
	Daemon string
}

// Verifiable reports a ref that names something to check its engine by: the
// ID the engine gave, or the socket file the session read. A tcp engine that
// gave no ID names nothing.
func (r Ref) Verifiable() bool { return r.Daemon != "" || r.Socket != (SocketID{}) }

// Same reports r and o as one engine: the same address, and the same ID when
// either names one. When neither names an ID, they must be the same socket
// file: another socket file at the path is then another engine. A missing
// name is never proof: an ID on one side only, or a ref that names nothing to
// check (Verifiable), is never the same as anything, itself included. So an
// engine that starts again, with a new socket file at its path, is the same
// engine, and another engine bound at that path, or one whose ID a read could
// not take, is not.
func (r Ref) Same(o Ref) bool {
	if r.Addr != o.Addr || !r.Verifiable() || !o.Verifiable() {
		return false
	}
	if r.Daemon != "" || o.Daemon != "" {
		return r.Daemon == o.Daemon
	}
	return r.Socket == o.Socket
}
