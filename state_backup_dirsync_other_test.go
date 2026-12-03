//go:build !windows

package main

import (
	"errors"
	"strings"
	"syscall"
	"testing"
)

type fakeDir struct {
	syncErr, closeErr error
	calls             []string
}

func (d *fakeDir) Sync() error  { d.calls = append(d.calls, "sync"); return d.syncErr }
func (d *fakeDir) Close() error { d.calls = append(d.calls, "close"); return d.closeErr }

func TestSyncDirSyncsAndReportsFailures(t *testing.T) {
	eio := syscall.EIO
	for _, tc := range []struct {
		name              string
		openErr           error
		syncErr, closeErr error
		want              error
	}{
		{name: "synced"},
		{name: "sync fails", syncErr: eio, want: eio},
		{name: "close fails", closeErr: eio, want: eio},
		{name: "directory cannot be opened", openErr: syscall.ENOENT, want: syscall.ENOENT},
		{name: "file system cannot sync a directory (EINVAL)", syncErr: syscall.EINVAL},
		{name: "file system cannot sync a directory (ENOTSUP)", syncErr: syscall.ENOTSUP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &fakeDir{syncErr: tc.syncErr, closeErr: tc.closeErr}
			var opened string
			err := syncDirWith(func(dir string) (dirHandle, error) {
				opened = dir
				if tc.openErr != nil {
					return nil, tc.openErr
				}
				return d, nil
			}, "/backups")
			if opened != "/backups" {
				t.Errorf("opened %q", opened)
			}
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if tc.openErr == nil && strings.Join(d.calls, ",") != "sync,close" {
				t.Errorf("calls = %v, want sync then close", d.calls)
			}
		})
	}
}

// A real directory on this machine's file system can be synced.
func TestSyncDirOnARealDirectory(t *testing.T) {
	if err := syncDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
}
