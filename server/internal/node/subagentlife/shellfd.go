package subagentlife

// Which background command each of Claude Code's task shells runs (#24262). The shell's command line does not name the
// task, but Claude Code hands it the task's own output file as stdout and stderr: fd 1 of the shell is
// ".../tasks/<task id>.output", the file the tool result names ("Output is being written to: …"). Linux reads it from
// /proc; elsewhere one lsof answers for every shell the node has not seen before (bgWatch caches it by pid). Windows
// has no such shell to read. A Monitor's shell has pipes on fd 1 and 2 (Claude Code reads both itself): nothing names
// its task, and goneTasks takes such a shell as one it cannot tell.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// shellStdout is the file each of pids writes its stdout to (fd 1), "" when that is no file (a pipe, a socket). A pid
// missing from the result could not be read: it is gone, or there is no way to read it here.
func shellStdout(pids []int) map[int]string {
	out := map[int]string{}
	if len(pids) == 0 || runtime.GOOS == "windows" {
		return out
	}
	if runtime.GOOS == "linux" {
		for _, pid := range pids {
			path, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/fd/1")
			switch {
			case err != nil:
			case filepath.IsAbs(path):
				out[pid] = strings.TrimSuffix(path, " (deleted)")
			default:
				out[pid] = "" // pipe:[…], socket:[…]
			}
		}
		return out
	}
	list := make([]string, len(pids))
	for i, pid := range pids {
		list[i] = strconv.Itoa(pid)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// lsof exits 1 when one of the pids has gone since the ps; the others are still listed.
	b, _ := exec.CommandContext(ctx, "lsof", "-w", "-a", "-p", strings.Join(list, ","), "-d", "1", "-Fpn").Output()
	return parseLsofNames(b)
}

// parseLsofNames reads lsof -F p/n output: each process's "p<pid>" line, then "n<name>" for its descriptor; a name that
// is no path ("->0x…" for a pipe) is "".
func parseLsofNames(b []byte) map[int]string {
	out := map[int]string{}
	pid := 0
	for _, line := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(line, "p"):
			if pid, _ = strconv.Atoi(line[1:]); pid > 0 {
				out[pid] = ""
			}
		case pid > 0 && strings.HasPrefix(line, "n") && filepath.IsAbs(line[1:]) && out[pid] == "":
			out[pid] = line[1:]
		}
	}
	return out
}
