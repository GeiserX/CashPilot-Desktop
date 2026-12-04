//go:build windows

package winvm

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"golang.org/x/sys/windows"

	"github.com/GeiserX/CashPilot-Desktop/internal/runtime"
)

// NewEngine is the product engine for the user running the app. host is the
// app's last reading of this PC.
func NewEngine(passwords PasswordStore, host func() HostVerdict) (*Engine, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return nil, err
	}
	return NewEngineWith(EngineDeps{
		Names: ProductNames(), Exe: exe, TempDir: os.TempDir(),
		Elevate: runtime.RunElevatedContext, UserSID: userSID, Passwords: passwords,
		Images: isoImages, Host: host, Console: openConsole,
	}), nil
}

func userSID() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	if u.User.Sid == nil {
		return "", errors.New("the process token names no user")
	}
	return u.User.Sid.String(), nil
}

// The ISO travels in CPD_ISO, never in the script. Mounting an ISO needs no
// admin; an ISO the user already mounted stays mounted.
const (
	isoEnv         = "CPD_ISO"
	scriptMountISO = `$ErrorActionPreference = 'Stop'
$img = Get-DiskImage -ImagePath $env:CPD_ISO
$was = [bool]$img.Attached
if (-not $was) { $img = Mount-DiskImage -ImagePath $env:CPD_ISO -StorageType ISO -Access ReadOnly -PassThru }
$letter = ($img | Get-Volume | Select-Object -First 1).DriveLetter
[Console]::Out.Write(([string]$was).ToLower() + ' ' + $letter)`
	scriptDismountISO = `$ErrorActionPreference = 'Stop'
Dismount-DiskImage -ImagePath $env:CPD_ISO | Out-Null`
)

func encodePS(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		b[2*i], b[2*i+1] = byte(c), byte(c>>8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func isoPowerShell(ctx context.Context, script, iso string) (string, error) {
	cmd, err := hostPowerShellCommand(ctx, "-EncodedCommand", encodePS(script))
	if err != nil {
		return "", err
	}
	cmd.Env = append(cmd.Env, isoEnv+"="+iso)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// isoImages mounts the ISO, reads its install image's edition list, and
// unmounts it again unless it was mounted before.
func isoImages(ctx context.Context, iso string) ([]WIMImage, error) {
	out, err := isoPowerShell(ctx, scriptMountISO, iso)
	if err != nil {
		return nil, err
	}
	was, letter, ok := strings.Cut(out, " ")
	if !ok || len(letter) != 1 || !(letter[0] >= 'A' && letter[0] <= 'Z' || letter[0] >= 'a' && letter[0] <= 'z') {
		return nil, fmt.Errorf("the ISO mounted without a drive letter (%q)", out)
	}
	if was != "true" {
		defer func() { _, _ = isoPowerShell(context.WithoutCancel(ctx), scriptDismountISO, iso) }()
	}
	var last error
	for _, name := range []string{"install.wim", "install.esd"} {
		f, err := os.Open(letter + `:\sources\` + name)
		if err != nil {
			last = err
			continue
		}
		images, err := ReadWIMImages(f)
		f.Close()
		return images, err
	}
	return nil, fmt.Errorf("the ISO has no sources\\install.wim or install.esd: %w", last)
}

// openConsole opens Hyper-V's VM window (vmconnect). It runs as the user,
// who is in Hyper-V Administrators.
func openConsole(_ context.Context, vm string) error {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	cmd := hidden(context.Background(), filepath.Join(sys, "vmconnect.exe"), "localhost", vm)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
