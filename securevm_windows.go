//go:build windows

package main

import (
	"fmt"
	"os"
	"runtime"

	"github.com/GeiserX/CashPilot-Desktop/internal/config"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
	"github.com/GeiserX/CashPilot-Desktop/internal/winvm"
)

func goos() string { return runtime.GOOS }

// newSecureVMEngine is the Hyper-V engine (internal/winvm). Whether this PC
// can host it comes from the app's last reading of the PC.
func newSecureVMEngine(a *App) (securevm.Engine, error) {
	return winvm.NewEngine(config.SecureVMPasswords{}, func() winvm.HostVerdict {
		return a.hostCache().cached().SecureVMHost
	})
}

func runMacVMMain(string, []string) int {
	fmt.Fprintln(os.Stderr, "--macvm runs only on macOS")
	return 2
}
