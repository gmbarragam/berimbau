package sqlitestore

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// localDisk refuses a dir on a file system where SQLite's locks and shared memory do not
// hold, which loses events when two processes write.
func localDisk(dir string) error {
	var s unix.Statfs_t
	if err := unix.Statfs(dir, &s); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	if s.Flags&unix.MNT_LOCAL == 0 {
		return fmt.Errorf(`%s is on a network drive, where SQLite can lose events: keep the store on a local disk, or use kind = "file"`, dir)
	}
	return nil
}
