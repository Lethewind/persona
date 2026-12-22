package memguard

import (
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// unlimitedV1 is the smallest value cgroup v1 reports for "no limit": it writes the largest page-aligned int64
// (9223372036854771712); anything this large is no limit on any real machine.
const unlimitedV1 = int64(1) << 60

// CgroupMemoryLimit is the tightest memory limit, in bytes, on the cgroup self names (the text of /proc/self/cgroup)
// and on each cgroup above it, as sysmon's cgroupPids walks the pids controller: a limit on a parent holds the process
// too. Under v2 ("0::/a/b") the files are memory.max below root; under v1 ("N:memory:/a/b") memory.limit_in_bytes
// below root/memory, and v1 wins when both are named (a hybrid host). In a container with its own cgroup namespace self
// names "/", and the walk reads the container's own limit at the root. False when no cgroup on the way has a limit
// (the host's root has none, and macOS has no such files).
func CgroupMemoryLimit(root string, self []byte, read func(string) ([]byte, error)) (int64, bool) {
	rel, base, file := "", "", ""
	for _, line := range strings.Split(string(self), "\n") {
		f := strings.SplitN(line, ":", 3)
		if len(f) != 3 {
			continue
		}
		if f[0] == "0" && f[1] == "" && base == "" {
			rel, base, file = f[2], root, "memory.max"
		}
		for _, c := range strings.Split(f[1], ",") {
			if c == "memory" {
				rel, base, file = f[2], filepath.Join(root, "memory"), "memory.limit_in_bytes"
			}
		}
	}
	// Reject traversal before cleaning so an invalid membership cannot select
	// a different cgroup or silently fall back to the mount root.
	if base == "" || !strings.HasPrefix(rel, "/") || path.Clean(rel) != rel {
		return 0, false
	}
	best, found := int64(0), false
	for d := rel; ; d = path.Dir(d) {
		b, err := read(filepath.Join(base, d, file))
		if limit, ok := ParseMemoryLimit(b); err == nil && ok && (!found || limit < best) {
			best, found = limit, true
		}
		if d == "/" {
			break
		}
	}
	return best, found
}

// ParseMemoryLimit returns a positive finite byte count, or zero and false
// for unlimited, nonpositive or malformed cgroup values.
func ParseMemoryLimit(b []byte) (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || n <= 0 || n >= unlimitedV1 {
		return 0, false
	}
	return n, true
}
