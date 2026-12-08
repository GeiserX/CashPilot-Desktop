// Package enginesession is a verified session with one Docker engine: a moby
// client whose transport carries exactly one connection, dialled once
// (through the held socket file on Linux), with the engine's ID read twice on
// that same connection. Every request the client makes rides that
// connection. A redial and a hijack fail with ErrLost, and an engine the
// proxy variables send through a proxy fails with ErrProxied, so a restart
// or another engine at the address is never asked by mistake.
//
// The SDK builds every request (scheme, base path, Host header, API
// version); this package only decides where the bytes go. It never imports
// internal/runtime, internal/services or internal/store (TestPackageDeps).
package enginesession

import (
	"errors"
	"fmt"
)

var (
	// ErrLost is a session whose one connection is gone: the engine closed
	// it, restarted, or the session was closed. Every later request fails
	// with it. It is a plain error: never a net.Error and never a "not
	// found", so a lost connection never reads as a container that is gone.
	ErrLost = errors.New("the engine session's connection is gone")
	// ErrEngineChanged is an engine that is not the one a session was
	// pinned to (OpenPinned), found before any request other than _ping and
	// /info was sent.
	ErrEngineChanged = errors.New("the Docker engine changed")
	// ErrNoTarget is a session asked for with no engine to reach. It never
	// falls back to the SDK's default socket.
	ErrNoTarget = errors.New("no Docker engine to reach")
	// ErrNoTLS is an https:// engine with no TLS material: the SDK would
	// speak plain HTTP to it.
	ErrNoTLS = errors.New("an https:// Docker engine with no TLS certificates")
	// ErrUnsupported is an engine address the session cannot dial: ssh,
	// npipe and any scheme other than unix, tcp and https.
	ErrUnsupported = errors.New("a Docker engine address the session cannot dial")
	// ErrProxied is a tcp engine that HTTP_PROXY or HTTPS_PROXY sends the
	// SDK's requests to through a proxy. A proxy cannot be shown to reach
	// the engine a session read, so no session opens there.
	ErrProxied = errors.New("the Docker engine is reached through a proxy")
	// ErrNotSocket is a socket path whose file is no socket. It is an
	// ErrEngineChanged too.
	ErrNotSocket = fmt.Errorf("no socket: %w", ErrEngineChanged)
)
