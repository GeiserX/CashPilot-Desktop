//go:build windows

package main

import (
	"errors"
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
	sddl, err := archiveSDDL()
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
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
	access := uint32(windows.GENERIC_WRITE | windows.DELETE | windows.FILE_READ_ATTRIBUTES)
	h, err := windows.CreateFile(p, access, 0, &sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	var flags uint32
	err = windows.GetVolumeInformationByHandle(h, nil, 0, nil, nil, &flags, nil, 0)
	if err == nil && flags&windows.FILE_PERSISTENT_ACLS == 0 {
		err = windows.ERROR_NOT_SUPPORTED
	}
	if err != nil {
		// Nothing has been written. Remove this empty file through its own
		// handle so cleanup cannot reach a replacement at the same name.
		deleteFile := byte(1)
		deleteErr := windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &deleteFile, 1)
		closeErr := windows.CloseHandle(h)
		return nil, &os.PathError{Op: "secure create", Path: path, Err: errors.Join(errArchivePermissions, err, deleteErr, closeErr)}
	}
	return os.NewFile(uintptr(h), path), nil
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

// archiveSDDL is a protected DACL (no rule inherited from the folder) with full
// access for the account this process runs as, and nothing else.
func archiveSDDL() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return "D:P(A;;FA;;;" + u.User.Sid.String() + ")", nil
}
