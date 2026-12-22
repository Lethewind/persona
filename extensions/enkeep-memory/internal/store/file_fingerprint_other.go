//go:build !linux && !darwin && !freebsd && !netbsd

package store

import "os"

func statPlatformMeta(os.FileInfo) (dev, ino uint64, ctimeNano int64) {
	return 0, 0, 0
}
