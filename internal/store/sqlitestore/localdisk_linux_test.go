package sqlitestore

import (
	"context"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"berimbau/internal/store"
)

// TestRefusesARemoteDisk names the file system of the test's directory a remote one.
func TestRefusesARemoteDisk(t *testing.T) {
	root := t.TempDir()
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil {
		t.Fatal(err)
	}
	magic := int64(fs.Type) & 0xffffffff
	remote[magic] = "a network"
	err := (&Store{Root: root}).Create(context.Background(), store.NewPage{Path: "a.md"})
	delete(remote, magic)
	if err == nil || !strings.Contains(err.Error(), "is on a network, where SQLite can lose events") {
		t.Errorf("error %v", err)
	}
	if left, err := os.ReadDir(root); err != nil || len(left) != 0 {
		t.Errorf("left in the root: %v, %v", left, err)
	}
}
