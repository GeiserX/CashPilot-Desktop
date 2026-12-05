//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestOpenPrivateArchiveRejectsAnUnexpectedAccessRule(t *testing.T) {
	dir, me := sharedFolder(t)
	path := filepath.Join(dir, "unexpected.tar")
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + me.String() + ")(A;;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	f, err := openPrivateArchive(path, me, sd)
	if f != nil {
		_ = f.Close()
		t.Fatal("opened an archive readable by Everyone")
	}
	if !errors.Is(err, errArchivePermissions) {
		t.Fatalf("expected a permissions error, got %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the rejected archive should be removed, got %v", err)
	}
}

func TestCheckArchivePermissionsRejectsTheWrongUser(t *testing.T) {
	f, err := createArchive(filepath.Join(t.TempDir(), "identity.tar"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	other, err := windows.CreateWellKnownSid(windows.WinWorldSid)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkArchivePermissions(windows.Handle(f.Fd()), other); err == nil || err.Error() != "expected full access for the current user only" {
		t.Fatalf("expected the archive's user to differ from the supplied SID, got %v", err)
	}
}

func TestUnverifiedArchiveReportsReadAndCleanupFailures(t *testing.T) {
	dir, me := sharedFolder(t)
	path := filepath.Join(dir, "unverified.tar")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	// This handle has neither READ_CONTROL nor DELETE, so both native
	// operations fail with access denied on an otherwise usable file.
	handle, err := windows.CreateFile(p, windows.FILE_READ_DATA, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	permissionErr := checkArchivePermissions(handle, me)
	if !errors.Is(permissionErr, windows.ERROR_ACCESS_DENIED) {
		_ = windows.CloseHandle(handle)
		t.Fatalf("expected the DACL read to be denied, got %v", permissionErr)
	}
	err = discardUnverifiedArchive(path, handle, permissionErr)
	if !errors.Is(err, errArchivePermissions) || !strings.Contains(err.Error(), "could not remove the empty archive") {
		t.Fatalf("expected both the permissions and cleanup failures, got %v", err)
	}
	// The file is still present, but the failed cleanup closed its exclusive handle.
	if err := os.Remove(path); err != nil {
		t.Fatalf("could not remove the archive after the handle was closed: %v", err)
	}
}

func TestCreateArchiveRejectsMalformedPaths(t *testing.T) {
	for _, path := range []string{"invalid\x00.tar", "\\\\?\\C:\\invalid\x00.tar"} {
		if f, err := createArchive(path); f != nil || err == nil {
			if f != nil {
				_ = f.Close()
			}
			t.Fatalf("accepted invalid archive path %q", path)
		}
	}
}

func TestArchiveWindowsPathExtendsLongUNCPaths(t *testing.T) {
	path := "\\\\backup.example\\archives\\" + strings.Repeat("a", 125) + "\\" + strings.Repeat("b", 125) + "\\identity.tar"
	want := "\\\\?\\UNC\\" + path[2:]
	if got, err := archiveWindowsPath(path); err != nil || got != want {
		t.Fatalf("extended UNC path = %q, %v; want %q", got, err, want)
	}
}

func TestCreateArchiveAtAnExtendedLengthPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("a", 125), strings.Repeat("b", 125))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "identity.tar")
	f, err := createArchive(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

// sharedFolder makes an empty folder whose access rules pass read access for
// Everyone down to every new file, like a shared output folder.
func sharedFolder(t *testing.T) (string, *windows.SID) {
	t.Helper()
	dir := t.TempDir()
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	me := u.User.Sid
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + me.String() + ")(A;OICI;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	return dir, me
}

// everyoneCanRead reports whether any rule on the file names Everyone.
func everyoneCanRead(t *testing.T, path string) bool {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	for i := uint32(0); dacl != nil && i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		if (*windows.SID)(unsafe.Pointer(&ace.SidStart)).IsWellKnown(windows.WinWorldSid) {
			return true
		}
	}
	return false
}

// In a folder that shares new files with Everyone, a new archive still has only
// one rule: full access for the current user, not inherited from the folder.
func TestCreateArchiveIgnoresTheFolderRules(t *testing.T) {
	dir, me := sharedFolder(t)

	// Control: a plain 0600 file in this folder takes the folder's rules. This is
	// the gap createArchive closes; if it stops holding, the test proves nothing.
	plain := filepath.Join(dir, "plain.tar")
	f, err := os.OpenFile(plain, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if !everyoneCanRead(t, plain) {
		t.Fatal("the folder did not pass its rules to a plain file; the setup is wrong")
	}

	path := filepath.Join(dir, "identity.tar")
	f, err = createArchive(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if everyoneCanRead(t, path) {
		t.Fatal("the archive took the folder's Everyone rule")
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatal("the archive's DACL is not protected from inheritance")
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if dacl == nil {
		t.Fatal("the archive has a null DACL, which grants everyone access")
	}
	if dacl.AceCount != 1 {
		t.Fatalf("the archive has %d rules, want exactly one", dacl.AceCount)
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(dacl, 0, &ace); err != nil {
		t.Fatal(err)
	}
	const fileAllAccess = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1ff
	if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE ||
		ace.Header.AceFlags&windows.INHERITED_ACE != 0 ||
		ace.Mask != fileAllAccess ||
		!(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(me) {
		t.Fatalf("unexpected rule: type %d flags %#x mask %#x", ace.Header.AceType, ace.Header.AceFlags, ace.Mask)
	}
}
