//go:build windows

package main

// syncDir does nothing on Windows. os.Rename there is MoveFileEx with
// MOVEFILE_REPLACE_EXISTING, which replaces the file in one step, and Windows
// has no fsync for a directory handle.
func syncDir(string) error { return nil }
