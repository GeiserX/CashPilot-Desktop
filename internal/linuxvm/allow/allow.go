// Package allow is the list of earners that may run in the Linux Secure VM,
// and the one rule that says whether a container on this computer is a host
// copy of one of them (docs/design/secure-linux-vm.md, "Placing an earner"
// and "Before the command is shown"). The gate in internal/runtime, the
// host-copy list before Install and Place all use this rule.
//
// It imports only the standard library, so internal/runtime can use it.
package allow

import (
	"slices"
	"strings"
)

// Slugs are the earners that may run in the VM. Each keeps no data, needs no
// device or GPU and asks for 256 MiB or less. TestAllowlistIsStateless checks
// that against the catalog.
var Slugs = []string{
	"earnfm",
	"iproyal",
	"packetstream",
	"proxybase",
	"proxylite",
	"proxyrack",
	"repocket",
	"traffmonetizer",
}

// Allowed reports whether slug may run in the VM.
func Allowed(slug string) bool { return slices.Contains(Slugs, slug) }

// Images are the image repositories of the allowlisted earners, as
// Repository gives them. traffmonetizer's arm64 and arm tags use the same
// repository. TestAllowImagesMatchCatalog checks them against the catalog.
var Images = map[string]string{
	"earnfm":         "earnfm/earnfm-client",
	"iproyal":        "iproyal/pawns-cli",
	"packetstream":   "packetstream/psclient",
	"proxybase":      "ghcr.io/proxybaseorg/peer-cli",
	"proxylite":      "proxylite/proxyservice",
	"proxyrack":      "proxyrack/pop",
	"repocket":       "repocket/repocket",
	"traffmonetizer": "traffmonetizer/cli_v2",
}

// Collisions are catalog slugs that start with an allowlisted slug and a
// dash. A container name goes to the longest slug that fits, so
// cashpilot-proxybase-xyz is ProxyBase Markets, not a copy of proxybase.
// TestNameCollisionsAreListed keeps this list complete.
var Collisions = []string{"proxybase-xyz"}

// The labels the rule reads. They are runtime's LabelService, LabelManaged
// and LabelRuntime; runtime's tests keep both in step.
const (
	LabelService   = "cashpilot.service"
	LabelManaged   = "cashpilot.managed"
	LabelRuntime   = "cashpilot.runtime"
	DesktopRuntime = "existing-docker"
)

// Repository is the image repository of ref, in lower case, without a
// registry prefix for Docker Hub, a tag or a digest. Podman reports
// docker.io/... references, Docker does not.
func Repository(ref string) string {
	r := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ref)), "/")
	r, _, _ = strings.Cut(r, "@")
	if i := strings.LastIndex(r, ":"); i > strings.LastIndex(r, "/") {
		r = r[:i]
	}
	for _, p := range []string{"docker.io/", "index.docker.io/", "registry-1.docker.io/"} {
		if rest, ok := strings.CutPrefix(r, p); ok {
			r = rest
			break
		}
	}
	return r
}

// imageSlug is the allowlisted earner whose repository ref has.
func imageSlug(ref string) (string, bool) {
	repo := Repository(ref)
	if repo == "" {
		return "", false
	}
	for _, slug := range Slugs {
		if Images[slug] == repo {
			return slug, true
		}
	}
	return "", false
}

// NameSlug is the allowlisted earner a container name belongs to. Every name
// Desktop gives an earner's container is cashpilot-<slug>, or starts with
// cashpilot-<slug>- (copies, proxied copies, set-aside and wallet helpers)
// or cashpilot-tunnel-<slug>- (tunnels). The rest of the name goes to the
// longest catalog slug that fits, so a slug in Collisions never counts.
// A name that only looks like a copy, such as a custom service named
// repocket-anything, counts too: that fails closed.
func NameSlug(name string) (string, bool) {
	n := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "/")
	for _, prefix := range []string{"cashpilot-tunnel-", "cashpilot-"} {
		rest, ok := strings.CutPrefix(n, prefix)
		if !ok {
			continue
		}
		if slug := longestSlug(rest); Allowed(slug) {
			return slug, true
		}
	}
	return "", false
}

// longestSlug is the longest of Slugs and Collisions that rest is, or starts
// with followed by a dash; "" for none.
func longestSlug(rest string) string {
	best := ""
	for _, s := range append(slices.Clone(Slugs), Collisions...) {
		if (rest == s || strings.HasPrefix(rest, s+"-")) && len(s) > len(best) {
			best = s
		}
	}
	return best
}

// IsHostCopy is the one rule that says a container is a copy of an
// allowlisted earner. Any one of three things is enough: its
// cashpilot.service label names one, its name is one of the names Desktop
// gives one (NameSlug), or its image repository is one of theirs. The
// runtime label does not count, because a container from Desktop's
// exported compose file carries no runtime label. slug is from the label,
// else the name, else the image.
func IsHostCopy(labels map[string]string, name, image string) (slug string, ok bool) {
	if s := strings.ToLower(strings.TrimSpace(labels[LabelService])); Allowed(s) {
		return s, true
	}
	if s, ok := NameSlug(name); ok {
		return s, true
	}
	return imageSlug(image)
}

// Ours reports a container Desktop made: cashpilot.managed=true and
// cashpilot.runtime=existing-docker, the rule of runtime.IsDesktopContainer.
func Ours(labels map[string]string) bool {
	return labels[LabelManaged] == "true" && labels[LabelRuntime] == DesktopRuntime
}

// HostCopy is one host copy of an allowlisted earner on one engine.
type HostCopy struct {
	// Engine is the engine's address ("unix:///var/run/docker.sock"), or ""
	// for the engine Desktop resolves for its own work.
	Engine string
	// Addr is the address the list dialled: Engine, or the resolved
	// engine's own at the time of the list.
	Addr  string
	ID    string
	Name  string
	Slug  string
	State string
	// Ours is a container Desktop made (Ours), which Desktop may remove.
	Ours bool
	// Context is the Docker context that named the resolved engine over
	// tcp when DOCKER_HOST did not, and Config is the Docker CLI config
	// folder whose context store holds it. Both are "" on a unix socket and
	// on every other engine.
	Context string
	Config  string
	// CertPath is DOCKER_CERT_PATH, as an absolute path, when DOCKER_HOST
	// named the resolved engine over tcp, and TLSVerify is whether DOCKER_TLS_VERIFY was set:
	// the TLS Desktop spoke to it with. "" and false on a unix socket and on
	// every other engine.
	CertPath  string
	TLSVerify bool
	// Podman is a copy the list read through one of Podman's socket paths,
	// whatever the socket's own name after symlinks. Its removal command
	// uses podman.
	Podman bool
	// Socket is the socket file the list read, on a unix socket; zero over
	// tcp. A remove goes only to that file.
	Socket SocketID
	// Daemon is the ID the engine gave the list (EngineRef.Daemon).
	Daemon string
}

// Ref is the engine the list read c on: its address, socket file and ID.
func (c HostCopy) Ref() EngineRef { return EngineRef{Addr: c.Addr, Socket: c.Socket, Daemon: c.Daemon} }

// SocketID names one socket file by its device and inode.
type SocketID struct {
	Dev uint64 `json:"dev"`
	Ino uint64 `json:"ino"`
}

// EngineRef names one engine the list read: Addr is its address as
// HostCopy.Addr names it, Socket is the socket file the list read there,
// zero over tcp, and Daemon is the ID the engine gave on /info, the same on
// two reads in that list. Docker keeps that ID across restarts. "" is an
// engine that gave none, or a new one on each read, as Podman's compat API
// does, or one that refuses /info. A read of /info that fails in any other
// way fails the list. An engine is never named again by resolving Addr
// later (Same).
type EngineRef struct {
	Addr   string
	Socket SocketID
	Daemon string
}

// Verifiable reports a ref that names something to check its engine by:
// the ID the engine gave, or the socket file the list read. A tcp engine
// that gave no ID names nothing.
func (r EngineRef) Verifiable() bool { return r.Daemon != "" || r.Socket != (SocketID{}) }

// Same reports r and o as one engine: the same address, and the same ID
// when either names one. When neither names an ID, they must be the same
// socket file: another socket file at the path is then another engine. A
// missing name is never proof: an ID on one side only, or a ref that names
// nothing to check (Verifiable), is never the same as anything, itself
// included. So an engine that starts again, with a new socket file at its
// path, is the same engine, and another engine bound at that path, or one
// whose ID a read could not take, is not.
func (r EngineRef) Same(o EngineRef) bool {
	if r.Addr != o.Addr || !r.Verifiable() || !o.Verifiable() {
		return false
	}
	if r.Daemon != "" || o.Daemon != "" {
		return r.Daemon == o.Daemon
	}
	return r.Socket == o.Socket
}

// Scan is the host copies on every engine Desktop can open, and the sockets
// it may not open, which it skipped. Read are the engines the list read,
// as HostCopy.Ref names them, empty ones too.
type Scan struct {
	Copies  []HostCopy
	Skipped []string
	Read    []EngineRef
}
