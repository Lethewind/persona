//go:build darwin

package larkgate

import (
	"os"
	"syscall"
	"time"
)

const SfDataless = 0x40000000

func Dataless(st os.FileInfo) bool {
	s, ok := st.Sys().(*syscall.Stat_t)
	return ok && s.Flags&SfDataless != 0
}

// FileInfoSys reads the owner, status-change time and creation time that macOS
// keeps for every file. A failed type assertion yields the zero FileOwner with
// OK false; a successful stat always carries the current uid/gid.
func FileInfoSys(info os.FileInfo, _ string) FileOwner {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return FileOwner{}
	}
	return FileOwner{
		UID:        int(st.Uid),
		GID:        int(st.Gid),
		OK:         true,
		Ctime:      FileChangeTime(info),
		Birth:      time.Unix(st.Birthtimespec.Unix()),
		BirthKnown: true,
	}
}

func FileChangeTime(info os.FileInfo) time.Time {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Ctimespec.Unix())
	}
	return time.Time{}
}
