package main

import "github.com/GeiserX/CashPilot-Desktop/internal/runtime"

// gateText is err as the user reads it. A refusal of the Secure VM gate
// (internal/runtime/securevm_gate.go) comes back from the Docker client
// wrapped as "error during connect"; this drops those words and keeps the
// gate's own sentence. Any other error stays as it is.
func gateText(err error) error {
	if refusal, ok := runtime.SecureVMRefusal(err); ok {
		return refusal
	}
	return err
}
