//go:build !windows

package main

import "os"

// createArchive makes a new archive file only the current user can read. O_EXCL
// refuses a path that already exists, so an earlier restore is never replaced.
func createArchive(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}
