package enginesession

import (
	"os"
	"path/filepath"
	"strings"
)

// Canonical is addr with a unix socket's path absolute and after symlinks
// (realPath), so the names of one socket name one engine:
// /var/run/docker.sock and /run/docker.sock where /var/run links to /run, a
// link to colima's socket and the socket itself, or a relative DOCKER_HOST
// and the absolute path. Any other address, and a path that does not
// resolve, stay as they are.
func Canonical(addr string) string {
	path, ok := strings.CutPrefix(addr, "unix://")
	if !ok || path == "" {
		return addr
	}
	real, err := realPath(path)
	if err != nil {
		return addr
	}
	return "unix://" + real
}

// realPath is path after symlinks, absolute. A relative path is read from
// the working directory after symlinks, so a ".." after a link to a folder
// is the folder above the one the link names, as a dial reads it.
func realPath(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil || filepath.IsAbs(real) {
		return real, err
	}
	wd, err := os.Getwd()
	if err == nil {
		wd, err = filepath.EvalSymlinks(wd)
	}
	if err != nil {
		return "", err
	}
	return filepath.Join(wd, real), nil
}
