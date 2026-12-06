//go:build linux

package linuxvm

import (
	"os"
	"syscall"
)

// fileStamp is fi's device, inode and change time.
func fileStamp(fi os.FileInfo) (dev, ino uint64, ctime int64, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, 0, false
	}
	return uint64(st.Dev), uint64(st.Ino), syscall.TimespecToNsec(st.Ctim), true
}
