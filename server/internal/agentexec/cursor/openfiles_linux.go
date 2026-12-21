//go:build linux

package cursor

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
)

func agyOpenFiles(_ context.Context, pid int) ([]string, bool) {
	dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false
	}
	files := make([]string, 0, len(entries))
	for _, e := range entries {
		if target, err := os.Readlink(filepath.Join(dir, e.Name())); err == nil {
			files = append(files, target)
		}
	}
	return files, true
}

func cursorStoresQuiet(ctx context.Context, files []string) bool {
	info, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil || !procListsAll(info) {
		return false
	}
	return procStoresQuiet(ctx, "/proc", files)
}
