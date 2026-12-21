//go:build windows

package local

import "os"

// openNoBlockFile opens a path for reading. Windows has no O_NOFOLLOW flag for
// ordinary files and no FIFO wait to avoid here; the caller resolves and pins
// the path through the os.Root / boundary guards. This matches nodekit's
// Windows safe-open fallback.
func openNoBlockFile(path string) (*os.File, error) { return os.Open(path) }

// openNoBlockInRootFile opens path beneath root for reading.
func openNoBlockInRootFile(root *os.Root, path string) (*os.File, error) {
	return root.OpenFile(path, os.O_RDONLY, 0)
}
