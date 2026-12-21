package managedworkspace

import (
	"os"

	"golang.org/x/sys/unix"
)

// A whole-file write query conflicts with both read and write record locks.
// OFD queries also see POSIX locks owned by the current process.
func recordLocksIdle(f *os.File) bool {
	lock := unix.Flock_t{Type: unix.F_WRLCK}
	err := unix.FcntlFlock(f.Fd(), unix.F_OFD_GETLK, &lock)
	if err == unix.EINVAL {
		err = unix.FcntlFlock(f.Fd(), unix.F_GETLK, &lock)
	}
	return err == nil && lock.Type == unix.F_UNLCK
}
