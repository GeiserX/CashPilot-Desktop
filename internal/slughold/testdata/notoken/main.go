// Package main is a failing example for TestAChangeWithoutAToken: each line
// below changes a service without its token, and must not compile.
package main

import (
	"context"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/store"
)

func main() {
	ctx := context.Background()
	var p *runtime.DockerProvider
	var prov runtime.Provider = p
	var s *store.Store
	_ = p.Stop(ctx, "honeygain", 0)                            // a runtime writer with no token
	stop := p.Start                                            // a method value
	_ = stop(ctx, "honeygain")                                 // called with no token
	_ = prov.Remove(ctx, "honeygain", runtime.RemoveOptions{}) // through the interface
	_ = s.SetProxiedCopyTripped(1, "honeygain")                // a proxied copy's store writer
}
