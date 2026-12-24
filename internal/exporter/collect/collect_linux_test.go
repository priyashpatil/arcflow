package collect

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// A socket systemd listens on for a service it started goes to that
// service; one only PID 1 holds stays with it, and a shared one otherwise
// goes to the lowest PID.
func TestSocketOwners(t *testing.T) {
	root := t.TempDir()
	hold := func(pid int, inodes ...int) {
		dir := filepath.Join(root, strconv.Itoa(pid), "fd")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for i, ino := range inodes {
			if err := os.Symlink("socket:["+strconv.Itoa(ino)+"]", filepath.Join(dir, strconv.Itoa(i+3))); err != nil {
				t.Fatal(err)
			}
		}
	}
	hold(1, 10, 11)
	hold(400, 10)
	hold(500, 12)
	hold(501, 12)
	owners := map[uint32]int{}
	for _, pid := range []int{1, 400, 500, 501} {
		socketInodes(root, pid, owners)
	}
	for ino, want := range map[uint32]int{10: 400, 11: 1, 12: 500} {
		if owners[ino] != want {
			t.Errorf("socket %d owned by %d, want %d", ino, owners[ino], want)
		}
	}
}
