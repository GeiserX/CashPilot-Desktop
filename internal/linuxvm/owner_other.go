//go:build !unix

package linuxvm

import "os"

// fileOwner off Unix knows no uid, so no key is ever read there.
func fileOwner(os.FileInfo) (int, bool) { return 0, false }
