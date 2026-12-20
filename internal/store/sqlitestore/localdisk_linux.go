package sqlitestore

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// remote are the file systems another machine, or Windows under WSL, serves.
var remote = map[int64]string{
	unix.V9FS_MAGIC:       "9p (a Windows drive, in WSL)",
	unix.NFS_SUPER_MAGIC:  "nfs",
	unix.SMB_SUPER_MAGIC:  "smb",
	unix.SMB2_SUPER_MAGIC: "smb",
	unix.CIFS_SUPER_MAGIC: "smb",
}

// localDisk refuses a dir on a file system where SQLite's locks and shared memory do not
// hold, which loses events when two processes write.
func localDisk(dir string) error {
	var s unix.Statfs_t
	if err := unix.Statfs(dir, &s); err != nil {
		return fmt.Errorf("%s: %w", dir, err)
	}
	if name, is := remote[int64(s.Type)&0xffffffff]; is {
		return fmt.Errorf(`%s is on %s, where SQLite can lose events: keep the store on a local disk, or use kind = "file"`, dir, name)
	}
	return nil
}
