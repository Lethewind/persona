package node

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// agyProcLocksPath is the Linux kernel lock table inspected by agyPresenceLockState; tests may override it.
var agyProcLocksPath = "/proc/locks"

// agyPresenceLocks reads the process's open files from /proc.
func agyPresenceLocks(ctx context.Context, pid int) string {
	files, _ := agyOpenFiles(ctx, pid)
	return agyPresenceConversation(files)
}

// agyOpenFiles are the paths pid has open, from /proc/<pid>/fd; false when they cannot be read.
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

// agyPresenceLockState tests presence/<conversation>.lock without taking flock: it stats the lock file and matches its
// (major, minor, inode) against /proc/locks (#14561). If /proc/locks cannot be read, it returns agyLockUnknown so the
// caller falls back to transcript activity instead of calling flock.
func agyPresenceLockState(path string) agyLockState {
	info, state := agyPresenceFile(path)
	if info == nil {
		return state
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return agyLockUnknown
	}
	data, err := os.ReadFile(agyProcLocksPath)
	if err != nil {
		return agyLockUnknown
	}
	if procLocksHasDevIno(data, unix.Major(uint64(st.Dev)), unix.Minor(uint64(st.Dev)), uint64(st.Ino)) {
		return agyLockHeld
	}
	return agyLockFree
}

// agyPresenceLockStates is agyPresenceLockState for each of paths, with /proc/locks read once for all of them, and
// only when one of the lock files exists. Every file is stat-ed before the read, as agyPresenceLockState does for its
// one: a lock file an agy CLI creates and takes after the read is then missing, never free.
func agyPresenceLockStates(paths []string) []agyLockState {
	states := make([]agyLockState, len(paths))
	files := make([]lockedFile, len(paths))
	exist := false
	for i, path := range paths {
		info, state := agyPresenceFile(path)
		if info == nil {
			states[i] = state
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			states[i] = agyLockUnknown
			continue
		}
		files[i], exist = lockedFile{Major: unix.Major(uint64(st.Dev)), Minor: unix.Minor(uint64(st.Dev)), Ino: uint64(st.Ino)}, true
		states[i] = agyLockFree // until /proc/locks says otherwise
	}
	if !exist {
		return states
	}
	data, err := os.ReadFile(agyProcLocksPath)
	var held map[lockedFile]bool
	if err == nil {
		held = procLocksHeld(data)
	}
	for i := range paths {
		if states[i] != agyLockFree {
			continue
		}
		switch {
		case err != nil:
			states[i] = agyLockUnknown
		case held[files[i]]:
			states[i] = agyLockHeld
		}
	}
	return states
}
