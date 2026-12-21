//go:build darwin

package cursor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func agyOpenFiles(ctx context.Context, pid int) ([]string, bool) {
	// Use the absolute /usr/sbin path and honor ctx: a minimal launchd PATH may
	// not contain lsof, and a hung probe must be canceled by the caller timeout.
	out, err := exec.CommandContext(ctx, "/usr/sbin/lsof", "-n", "-P", "-p", strconv.Itoa(pid), "-Fn").Output()
	if err != nil {
		return nil, false
	}
	var files []string
	for line := range strings.SplitSeq(string(out), "\n") {
		if path, ok := strings.CutPrefix(line, "n"); ok {
			files = append(files, path)
		}
	}
	return files, true
}

// Limit lsof to the session stores, and keep one open ourselves so that an
// inaccessible process table cannot masquerade as a successful empty scan.
func cursorStoresQuiet(ctx context.Context, files []string) bool {
	sample, err := os.Open(files[0])
	if err != nil {
		return false
	}
	defer sample.Close()
	args := []string{"-n", "-P", "-Fp", "--"}
	for _, file := range files {
		args = append(args, filepath.Clean(file))
		for _, suffix := range []string{"-wal", "-shm"} {
			if _, err := os.Stat(file + suffix); err == nil {
				args = append(args, file+suffix)
			} else if !os.IsNotExist(err) {
				return false
			}
		}
	}
	data, err := exec.CommandContext(ctx, "/usr/sbin/lsof", args...).Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(data)) == "p"+strconv.Itoa(os.Getpid())
}
