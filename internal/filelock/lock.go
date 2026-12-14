package filelock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"
)

const pollInterval = 100 * time.Millisecond

// ErrBusy is a lock another holder keeps now. Any other error from TryAcquire
// or Wait is one that waiting does not cure: a folder or file that cannot be
// made or opened, or a lock the file system refuses.
var ErrBusy = errors.New("another holder keeps the lock")

// Acquire locks path for this process until release is called. It returns false
// if the file cannot be opened or locked, or another holder keeps it past wait.
// The file must stay in place so every process locks the same file.
func Acquire(ctx context.Context, path string, wait time.Duration) (release func(), ok bool) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	release, err := Wait(ctx, path)
	if err != nil {
		return func() {}, false
	}
	return release, true
}

// TryAcquire locks path for this process only if no other holder has it now.
// It fails with ErrBusy while another holder keeps it.
func TryAcquire(path string) (release func(), err error) {
	f, err := open(path)
	if err != nil {
		return nil, err
	}
	if err := tryLock(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return unlocker(f), nil
}

// Wait locks path for this process, waiting while another holder keeps it,
// until ctx is done. Only that wait is retried: any other failure returns at
// once.
func Wait(ctx context.Context, path string) (release func(), err error) {
	f, err := open(path)
	if err != nil {
		return nil, err
	}
	for {
		err := tryLock(f)
		if err == nil {
			return unlocker(f), nil
		}
		if !errors.Is(err, ErrBusy) {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func open(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
}

func unlocker(f *os.File) func() {
	return func() {
		unlock(f)
		_ = f.Close()
	}
}
