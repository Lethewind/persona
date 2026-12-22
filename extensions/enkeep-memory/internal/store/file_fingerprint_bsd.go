//go:build darwin || freebsd || netbsd

package store

import (
	"os"
	"syscall"
)

func statPlatformMeta(fi os.FileInfo) (dev, ino uint64, ctimeNano int64) {
	if fi == nil {
		return 0, 0, 0
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, 0, 0
	}
	return uint64(st.Dev), uint64(st.Ino), int64(st.Ctimespec.Sec)*1e9 + int64(st.Ctimespec.Nsec)
}
