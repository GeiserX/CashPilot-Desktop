//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// createArchive makes a new archive file only the current user can open.
//
// On Windows the 0600 of os.OpenFile sets no access rules: the file takes the
// rules the folder passes down, so a plaintext archive in a shared folder could
// be readable by other accounts. Here the file gets a protected DACL with one
// full-access rule for the current user, set by CreateFile itself, so there is
// no moment when the inherited rules apply. CREATE_NEW refuses a path that
// already exists, so an earlier restore is never replaced.
func createArchive(path string) (*os.File, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	me := user.User.Sid
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + me.String() + ")")
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	return openPrivateArchive(path, me, sd)
}

func openPrivateArchive(path string, me *windows.SID, sd *windows.SECURITY_DESCRIPTOR) (*os.File, error) {
	fullPath, err := archiveWindowsPath(path)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	p, err := windows.UTF16PtrFromString(fullPath)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	access := uint32(windows.GENERIC_WRITE | windows.DELETE | windows.FILE_READ_ATTRIBUTES | windows.READ_CONTROL)
	h, err := windows.CreateFile(p, access, 0, &sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	if err := checkArchivePermissions(h, me); err != nil {
		return nil, discardUnverifiedArchive(path, h, err)
	}
	return os.NewFile(uintptr(h), path), nil
}

// Remove the empty archive through its handle so cleanup cannot reach a
// replacement at the same name.
func discardUnverifiedArchive(path string, handle windows.Handle, cause error) error {
	deleteFile := byte(1)
	deleteErr := windows.SetFileInformationByHandle(handle, windows.FileDispositionInfo, &deleteFile, 1)
	closeErr := windows.CloseHandle(handle)
	if deleteErr != nil {
		deleteErr = fmt.Errorf("could not remove the empty archive: %w", deleteErr)
	}
	return &os.PathError{Op: "secure create", Path: path, Err: errors.Join(errArchivePermissions, cause, deleteErr, closeErr)}
}

// Some destinations ignore the supplied access rules. Read them back on the
// new file itself before returning a handle that can receive decrypted data.
func checkArchivePermissions(file windows.Handle, me *windows.SID) error {
	sd, err := windows.GetSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	control, _, err := sd.Control()
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if control&windows.SE_DACL_PROTECTED == 0 || acl == nil || acl.AceCount != 1 {
		return errors.New("expected one private access rule")
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(acl, 0, &ace); err != nil {
		return err
	}
	const fileAllAccess = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1ff
	if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE ||
		ace.Header.AceFlags != 0 || ace.Mask != fileAllAccess ||
		!(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(me) {
		return errors.New("expected full access for the current user only")
	}
	return nil
}

// Like os.OpenFile, accept paths beyond the legacy Windows length limit.
func archiveWindowsPath(path string) (string, error) {
	if strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) || strings.HasPrefix(path, `\??\`) {
		return path, nil
	}
	path, err := windows.FullPath(path)
	if err != nil || len(path) < 248 {
		return path, err
	}
	if strings.HasPrefix(path, `\\`) {
		return `\\?\UNC\` + path[2:], nil
	}
	return `\\?\` + path, nil
}
