//go:build !linux

package runtime

// secureVMGateOn is off: on macOS and Windows the Secure VM runs its own
// apps, and Desktop never starts an earner in it, so there is nothing to gate.
const secureVMGateOn = false
