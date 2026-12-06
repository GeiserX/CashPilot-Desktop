//go:build !darwin && !windows && !linux

package main

import (
	"fmt"
	"os"
	"runtime"

	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
)

func goos() string { return runtime.GOOS }

// These systems (the BSDs, for example) have no Secure VM engine.
func newSecureVMEngine(*App) (securevm.Engine, error) { return nil, nil }

func runMacVMMain(string, []string) int {
	fmt.Fprintln(os.Stderr, "--macvm runs only on macOS")
	return 2
}
