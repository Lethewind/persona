package managedworkspace

import (
	"os"

	"golang.org/x/sys/unix"
)

func recordLocksIdle(f *os.File) bool {
	lock := unix.Flock_t{Type: unix.F_WRLCK}
	return unix.FcntlFlock(f.Fd(), unix.F_GETLK, &lock) == nil && lock.Type == unix.F_UNLCK
}
