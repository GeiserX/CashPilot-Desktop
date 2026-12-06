//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"

	"github.com/GeiserX/CashPilot-Desktop/internal/i18n"
	"github.com/GeiserX/CashPilot-Desktop/internal/linuxvm"
	"github.com/GeiserX/CashPilot-Desktop/internal/securevm"
)

func goos() string { return runtime.GOOS }

// newSecureVMEngine is the QEMU/KVM engine (internal/linuxvm), which runs the
// CashPilot server's own script in its Desktop mode.
func newSecureVMEngine(*App) (securevm.Engine, error) {
	return linuxvm.NewEngine(linuxHostCopies), nil
}

// linuxHostCopies is the list of host copies of the allowlisted earners that
// gates the install command (design "Before the command is shown"). The
// allowlist and the one predicate that defines a host copy come with the
// gate in step 5. Until then this build cannot check this computer's
// earners, so the install command stays hidden, with this reason.
func linuxHostCopies(context.Context) ([]string, error) {
	return nil, errors.New(i18n.T("go.linuxvm.hostCopiesUnchecked"))
}

func runMacVMMain(string, []string) int {
	fmt.Fprintln(os.Stderr, "--macvm runs only on macOS")
	return 2
}
