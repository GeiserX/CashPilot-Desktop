//go:build !windows

package main

import (
	"errors"
	"os"
	"syscall"
)

// dirHandle is the part of an open directory syncDir uses, so a test can fail it.
type dirHandle interface {
	Sync() error
	Close() error
}

func openDir(dir string) (dirHandle, error) { return os.Open(dir) }

// syncDir persists dir's entries. On POSIX a file's fsync covers its data, not the
// directory entry a rename gave it: after a power cut the chosen name can still
// be missing, or still hold the previous file. On macOS Go syncs with
// F_FULLFSYNC (fsync where that is not supported).
func syncDir(dir string) error { return syncDirWith(openDir, dir) }

func syncDirWith(open func(string) (dirHandle, error), dir string) error {
	d, err := open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	// POSIX fsync gives EINVAL for a file that cannot be synced, and some file
	// systems give ENOTSUP or ENOSYS for a directory: there is nothing more to
	// persist with, as on Windows.
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		err = nil
	}
	return errors.Join(err, d.Close())
}
