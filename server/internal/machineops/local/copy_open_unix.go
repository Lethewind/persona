//go:build !windows

package local

import (
	"os"
	"syscall"
)

// openNoBlockFile opens a path for reading without waiting on it or following a
// link. The flags match the node nodekit safe-open helper.
func openNoBlockFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
}

// openNoBlockInRootFile opens path beneath root with the same non-blocking,
// no-follow flags.
func openNoBlockInRootFile(root *os.Root, path string) (*os.File, error) {
	return root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
}
