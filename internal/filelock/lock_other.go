//go:build !windows

package filelock

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// flock is unix.Flock; SetFlockForTest replaces it.
var flock = unix.Flock

// SetFlockForTest makes every lock and unlock call f instead of flock(2),
// until restore runs. For tests that need an error the file system gives.
func SetFlockForTest(f func(fd int, how int) error) (restore func()) {
	prev := flock
	flock = f
	return func() { flock = prev }
}

// tryLock takes an exclusive flock on f without waiting. flock belongs to the open
// file, so a second open of the same file conflicts even in the same process.
// EWOULDBLOCK is another holder (ErrBusy); any other error is a failure.
func tryLock(f *os.File) error {
	err := flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return ErrBusy
	}
	return err
}

func unlock(f *os.File) {
	_ = flock(int(f.Fd()), unix.LOCK_UN)
}
