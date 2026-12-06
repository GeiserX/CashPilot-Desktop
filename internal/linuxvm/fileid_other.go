//go:build !linux && !darwin

package linuxvm

import "os"

// fileStamp off Linux and macOS reads no device, inode or change time;
// changedFrom then compares the file, its size and its mtime.
func fileStamp(os.FileInfo) (dev, ino uint64, ctime int64, ok bool) { return 0, 0, 0, false }
