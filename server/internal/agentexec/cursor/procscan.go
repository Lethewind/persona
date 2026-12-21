package cursor

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// procListsAll checks the proc mount first. With hidepid, a successful
// directory read can omit entire processes without reporting an error.
func procListsAll(info []byte) bool {
	mounted := false
	for line := range strings.SplitSeq(string(info), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[4] != "/proc" {
			continue
		}
		_, post, ok := strings.Cut(line, " - ")
		fs := strings.Fields(post)
		if !ok || len(fields) < 6 || len(fs) < 3 || fields[3] != "/" || fs[0] != "proc" {
			return false
		}
		for _, opts := range []string{fields[5], fs[2]} {
			for opt := range strings.SplitSeq(opts, ",") {
				if strings.HasPrefix(opt, "hidepid") && opt != "hidepid=0" && opt != "hidepid=off" {
					return false
				}
			}
		}
		mounted = true
	}
	return mounted
}

// procStoresQuiet compares kernel paths with the physical stores. A
// missing optional sidecar is normal, but a broken link is not a clean read.
func procStoresQuiet(ctx context.Context, root string, stores []string) bool {
	targets := make([]string, 0, len(stores))
	for _, store := range stores {
		if ctx.Err() != nil {
			return false
		}
		name, err := filepath.Abs(store)
		if err != nil {
			return false
		}
		realDB, err := filepath.EvalSymlinks(name)
		if err != nil {
			return false
		}
		// SQLite can put regular sidecars next to the link or the target.
		// Cover both directories even if a sidecar appears during the scan.
		dir, err := filepath.EvalSymlinks(filepath.Dir(name))
		if err != nil {
			return false
		}
		alias := filepath.Join(dir, filepath.Base(name))
		bases := []string{realDB}
		if alias != realDB {
			bases = append(bases, alias)
		}
		for _, base := range bases {
			targets = append(targets, base)
			for _, suffix := range []string{"-wal", "-shm"} {
				path := base + suffix
				if _, err := os.Lstat(path); os.IsNotExist(err) {
					continue
				} else if err != nil {
					return false
				}
				physical, err := filepath.EvalSymlinks(path)
				if err != nil {
					return false
				}
				if physical != path {
					targets = append(targets, physical)
				}
			}
		}
	}
	found, complete := inspectOpenPaths(ctx, root, targets, 0)
	return complete && len(found) == 0 && ctx.Err() == nil
}

// A Linux user service normally cannot list another account's descriptor
// table (including PID 1's). Only classify a denied directory. A readable
// table is always inspected, and errors on individual descriptors still veto.
func unrelatedProcTable(proc *os.Root, readErr error, uid int) bool {
	if uid <= 0 || !os.IsPermission(readErr) {
		return false
	}
	status, err := proc.ReadFile("status")
	if err != nil {
		return false
	}
	found := false
	for line := range strings.SplitSeq(string(status), "\n") {
		ids, ok := strings.CutPrefix(line, "Uid:")
		if !ok {
			continue
		}
		// Real, effective, saved and filesystem IDs must all be known and
		// unrelated. Directory ownership alone misclassifies non-dumpable tasks.
		fields := strings.Fields(ids)
		if found || len(fields) != 4 {
			return false
		}
		for _, s := range fields {
			id, err := strconv.ParseUint(s, 10, 32)
			if err != nil || id == uint64(uid) || id == 1<<32-1 {
				return false
			}
		}
		found = true
	}
	return found
}

// inspectOpenPaths reports matches separately from coverage. A disappearing
// process, denied descriptor or cancelled scan cannot establish absence.
func inspectOpenPaths(ctx context.Context, root string, targets []string, excludePID int) (map[string]int, bool) {
	if len(targets) == 0 {
		return nil, false
	}
	wanted := make(map[string]string, len(targets)*3)
	remaining := 0
	for _, raw := range targets {
		if raw == "" {
			continue
		}
		clean := filepath.Clean(raw)
		if _, exists := wanted[clean]; exists {
			continue
		}
		remaining++
		wanted[clean] = clean
		wanted[clean+"-wal"] = clean
		wanted[clean+"-shm"] = clean
	}
	if remaining == 0 {
		return nil, false
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, false
	}
	complete, listedSelf := true, false
	selfPID := os.Getpid()
	uid := os.Geteuid()
	if uid != os.Getuid() {
		uid = -1
	}
	found := make(map[string]int, remaining)
	for _, entry := range entries {
		if ctx.Err() != nil {
			return found, false
		}
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if pid == selfPID {
			listedSelf = true
			continue
		}
		if err != nil || pid <= 0 || (excludePID > 0 && pid == excludePID) {
			continue
		}
		// Keep the table and any identity lookup on the same process.
		// Resolving the PID twice could mix a denial with a replacement's UID.
		proc, err := os.OpenRoot(filepath.Join(root, entry.Name()))
		if err != nil {
			complete = false
			continue
		}
		fds, err := fs.ReadDir(proc.FS(), "fd")
		if err != nil && (len(fds) != 0 || !unrelatedProcTable(proc, err, uid)) {
			complete = false
		}
		for _, fd := range fds {
			if ctx.Err() != nil || len(found) == remaining {
				break
			}
			target, err := proc.Readlink(filepath.Join("fd", fd.Name()))
			if err != nil {
				complete = false
				continue
			}
			cleanTarget := strings.TrimSuffix(target, " (deleted)")
			if canonical, ok := wanted[cleanTarget]; ok {
				if _, already := found[canonical]; !already {
					found[canonical] = pid
				}
			}
		}
		proc.Close()
		if len(found) == remaining {
			return found, false
		}
	}
	return found, complete && listedSelf && ctx.Err() == nil
}
