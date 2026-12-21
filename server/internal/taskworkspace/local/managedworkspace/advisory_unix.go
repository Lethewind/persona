//go:build linux || darwin

package managedworkspace

import (
	"os"
	"syscall"
)

// Never create, follow, truncate or unlink another tool's lock file.
func advisoryIdle(path string) bool {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return os.IsNotExist(err)
	}
	defer f.Close()
	info, err := f.Stat()
	return err == nil && info.Mode().IsRegular() && recordLocksIdle(f) && syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}
