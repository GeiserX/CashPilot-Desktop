//go:build !darwin && !windows

package main

import (
	"fmt"
	"os"
	"runtime"

	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
)

func goos() string { return runtime.GOOS }

// Linux has no Secure VM engine in the app yet.
func newSecureVMEngine(*App) (securevm.Engine, error) { return nil, nil }

func runMacVMMain(string, []string) int {
	fmt.Fprintln(os.Stderr, "--macvm runs only on macOS")
	return 2
}
