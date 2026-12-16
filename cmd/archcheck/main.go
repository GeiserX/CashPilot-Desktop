// Command archcheck checks that each file is a program for one OS and CPU, by
// the machine field in its header. The release runs it on every Linux and
// Windows file before it packages it, so a file named for arm64 can never hold
// amd64 code. An Arm PC runs an x64 exe emulated, so starting the file proves
// nothing; its header does. scripts/mac-build-check.sh does the same for macOS.
//
//	go run ./cmd/archcheck -os windows -arch arm64 "build/bin/CashPilot Desktop.exe"
package main

import (
	"debug/elf"
	"debug/pe"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

// elfMachines and peMachines are the header values of the targets the release
// builds.
var (
	elfMachines = map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}
	peMachines  = map[string]uint16{"amd64": pe.IMAGE_FILE_MACHINE_AMD64, "arm64": pe.IMAGE_FILE_MACHINE_ARM64}
)

// check returns nil when path is an executable for goos/goarch.
func check(path, goos, goarch string) error {
	switch goos {
	case "linux":
		want, ok := elfMachines[goarch]
		if !ok {
			return fmt.Errorf("archcheck knows no ELF machine for %s/%s", goos, goarch)
		}
		f, err := elf.Open(path)
		if err != nil {
			return fmt.Errorf("%s is not an ELF program: %w", path, err)
		}
		defer f.Close()
		if f.Machine != want {
			return fmt.Errorf("%s is for %v, not %s/%s (%v)", path, f.Machine, goos, goarch, want)
		}
		if f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN {
			return fmt.Errorf("%s is an ELF %v, not a program", path, f.Type)
		}
	case "windows":
		want, ok := peMachines[goarch]
		if !ok {
			return fmt.Errorf("archcheck knows no PE machine for %s/%s", goos, goarch)
		}
		f, err := pe.Open(path)
		if err != nil {
			return fmt.Errorf("%s is not a PE program: %w", path, err)
		}
		defer f.Close()
		if f.Machine != want {
			return fmt.Errorf("%s is for PE machine %#04x, not %s/%s (%#04x)", path, f.Machine, goos, goarch, want)
		}
		if f.Characteristics&pe.IMAGE_FILE_EXECUTABLE_IMAGE == 0 {
			return fmt.Errorf("%s is a PE file but not an executable image", path)
		}
	default:
		return fmt.Errorf("archcheck knows no machine for %s/%s", goos, goarch)
	}
	return nil
}

func run(args []string) error {
	fs := flag.NewFlagSet("archcheck", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	goos := fs.String("os", "", "the OS each file must be for: linux or windows")
	goarch := fs.String("arch", "", "the CPU each file must be for: amd64 or arm64")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("usage: archcheck -os linux|windows -arch amd64|arm64 FILE...")
	}
	var errs []error
	for _, path := range fs.Args() {
		if err := check(path, *goos, *goarch); err != nil {
			errs = append(errs, err)
			continue
		}
		fmt.Printf("ok    %s is a %s/%s program\n", path, *goos, *goarch)
	}
	return errors.Join(errs...)
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
