//go:build linux

package main

import (
	"fmt"
	"os"
	"runtime"

	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm"
	cpruntime "github.com/GeiserX/CashPilot-Desktop/internal/runtime"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
)

func goos() string { return runtime.GOOS }

// newSecureVMEngine is the QEMU/KVM engine (internal/linuxvm), which runs the
// CashPilot server's own script in its Desktop mode. The host-copy list on
// every engine gates its install command, and its status reads start the
// sweep of host copies (securevm_sweep.go).
func newSecureVMEngine(a *App) (securevm.Engine, error) {
	d := linuxvm.Deps{HostCopies: cpruntime.ListHostCopies}
	if a != nil && a.secureVMSweeper != nil {
		d.InstallSeen = a.secureVMSweeper.seen
	}
	return linuxvm.NewEngineWith(d), nil
}

func runMacVMMain(string, []string) int {
	fmt.Fprintln(os.Stderr, "--macvm runs only on macOS")
	return 2
}
