package linuxvm

import (
	"os"
	"path/filepath"
	"testing"
)

// Each field of a file's identity counts on its own: a new remove.json can
// match the old one on all but one of them.
func TestChangedFromComparesEachIdentityField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "remove.json")
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	stamped := fileID{state: "present", fi: fi, dev: 1, ino: 2, size: 3, ctime: 4, stamped: true}
	with := func(f func(*fileID)) fileID {
		id := stamped
		f(&id)
		return id
	}
	cases := []struct {
		name       string
		before, id fileID
		want       bool
	}{
		{"absent, then present", fileID{state: "absent"}, stamped, true},
		// Desktop cannot prove a file it could not read before is another.
		{"unread, then present", fileID{state: "unread"}, stamped, false},
		{"unread, then a real file", fileID{state: "unread"}, idOf(fi), false},
		{"present, then absent", stamped, fileID{state: "absent"}, false},
		{"present, then unread", stamped, fileID{state: "unread"}, false},
		{"the same", stamped, stamped, false},
		{"another device", stamped, with(func(id *fileID) { id.dev++ }), true},
		{"another inode", stamped, with(func(id *fileID) { id.ino++ }), true},
		{"another size", stamped, with(func(id *fileID) { id.size++ }), true},
		{"another change time", stamped, with(func(id *fileID) { id.ctime++ }), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.id.changedFrom(c.before); got != c.want {
				t.Fatalf("changedFrom = %v, want %v", got, c.want)
			}
		})
	}
}
