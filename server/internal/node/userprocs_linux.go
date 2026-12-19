//go:build linux

package node

import (
	"bytes"
	"errors"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// readProcArgv walks a procfs root and returns pid -> argv for the processes owned by uid. Other users' processes
// are skipped before their cmdline is read (one fstatat each); this matches `ps -U <uid>` on macOS, and their environ
// could not be read anyway. Processes with an empty cmdline (zombies, kernel threads) are left out.
//
// The walk runs every 30 s over every process on the machine, so it allocates only what it returns: the names, not a
// DirEntry and a FileInfo each; the uid from a Stat_t of its own; every cmdline read into one buffer, not a new one
// per process grown for the long command lines of browsers and language servers.
func readProcArgv(root string, uid uint32) map[int][]string {
	out, _ := readProcArgvChecked(root, uid)
	return out
}

// readProcArgvChecked is readProcArgv and whether every entry of this user's processes was readable. A process that
// exits while the walk reads it is complete knowledge (it cannot be a live process); any other stat or cmdline
// failure is not, as an unread process could be a claude.
func readProcArgvChecked(root string, uid uint32) (map[int][]string, bool) {
	out := map[int][]string{}
	complete := true
	d, err := os.Open(root)
	if err != nil {
		return out, false
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return out, false
	}
	// Resolve names relative to the directory we already opened. Building full paths
	// would also copy the root into both NUL-terminated syscall arguments per PID.
	dirfd := int(d.Fd())
	var st unix.Stat_t
	var buf bytes.Buffer
	for _, name := range names {
		pid, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		if err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				complete = false
			}
			continue // exited since the directory was read, or unreadable
		}
		if st.Uid != uid {
			continue // another user's
		}
		if err := readInto(&buf, dirfd, name+"/cmdline"); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				complete = false
			}
			continue // exited while being read, or unreadable
		}
		if buf.Len() == 0 {
			continue
		}
		// Strip one terminator, preserving any trailing empty arguments.
		out[pid] = strings.Split(strings.TrimSuffix(buf.String(), "\x00"), "\x00")
	}
	return out, complete
}

// Procfs reports a size of zero. Read until EOF, reusing the buffer across processes.
func readInto(buf *bytes.Buffer, dirfd int, path string) error {
	fd, err := unix.Openat(dirfd, path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	for err == unix.EINTR {
		fd, err = unix.Openat(dirfd, path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	}
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	buf.Reset()
	_, err = buf.ReadFrom(f)
	return err
}

// readProcEnviron is pid's environment as /proc/<pid>/environ holds it (NAME=value strings, each ending in a NUL);
// an error satisfying os.IsNotExist when the process has exited. The Claude and Codex scans read it only for their
// own processes; it is never logged.
func readProcEnviron(pid int) (string, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	return string(b), err
}
