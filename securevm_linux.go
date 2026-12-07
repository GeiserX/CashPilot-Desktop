//go:build linux

package main

import (
	"fmt"
	"os"
	"runtime"

	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
)

func goos() string { return runtime.GOOS }

// newSecureVMEngine is the QEMU/KVM engine (internal/linuxvm), which runs the
// CashPilot server's own script in its Desktop mode, over the App
// (securevm_linuxdeps.go): the host-copy list on every engine, the sweep of
// host copies, the placement records, the catalog and the saved settings.
func newSecureVMEngine(a *App) (securevm.Engine, error) {
	return struct{ securevm.Engine }{linuxvm.NewEngineWith(a.linuxVMDeps())}, nil // MUTANT M3
}

func runMacVMMain(string, []string) int {
	fmt.Fprintln(os.Stderr, "--macvm runs only on macOS")
	return 2
}
