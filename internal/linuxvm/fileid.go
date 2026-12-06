package linuxvm

import (
	"errors"
	"os"
)

// fileID is a file's identity at one moment: absent, or its device, inode,
// size and change time. remove writes remove.json through a rename, so each
// new result is a new inode with a new change time. The wall clock can step
// back, so Desktop never orders files by their mtime.
type fileID struct {
	// state is "absent", "present" or "unread".
	state string
	fi    os.FileInfo
	dev   uint64
	ino   uint64
	size  int64
	ctime int64 // nanoseconds
	// stamped is whether dev, ino and ctime were read (Unix only).
	stamped bool
}

// noteFile is path's identity now. It never follows a symlink.
func noteFile(path string) fileID {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fileID{state: "absent"}
	case err != nil:
		return fileID{state: "unread"}
	}
	return idOf(fi)
}

// idOf is the identity of a file Lstat found.
func idOf(fi os.FileInfo) fileID {
	id := fileID{state: "present", fi: fi, size: fi.Size()}
	id.dev, id.ino, id.ctime, id.stamped = fileStamp(fi)
	return id
}

// changedFrom is whether id is another file than before. A before that
// could not be read never counts as changed: Desktop cannot prove it.
func (id fileID) changedFrom(before fileID) bool {
	switch {
	case before.state == "unread" || id.state != "present":
		return false
	case before.state == "absent":
		return true
	case id.stamped && before.stamped:
		return id.dev != before.dev || id.ino != before.ino || id.size != before.size || id.ctime != before.ctime
	}
	// Off Unix: the same file with the same size and mtime is unchanged.
	return !os.SameFile(id.fi, before.fi) || id.size != before.size || !id.fi.ModTime().Equal(before.fi.ModTime())
}
