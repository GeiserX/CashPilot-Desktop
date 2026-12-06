//go:build darwin

package linuxvm

import (
	"os"
	"syscall"
)

// fileStamp is fi's device, inode and change time. The engine runs on Linux
// only; this keeps the tests honest on the macOS runners.
func fileStamp(fi os.FileInfo) (dev, ino uint64, ctime int64, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, 0, false
	}
	return uint64(st.Dev), st.Ino, syscall.TimespecToNsec(st.Ctimespec), true
}
