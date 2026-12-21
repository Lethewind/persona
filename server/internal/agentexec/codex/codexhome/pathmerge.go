package codexhome

import (
	"path/filepath"
	"runtime"
	"strings"
)

// PathStat is the filesystem fact the path-merge rule needs for one rollout
// path. OK means Stat succeeded; Missing specifically marks os.ErrNotExist.
// A failed Stat that is neither missing (permission/mount/I/O) leaves OK=false
// and Missing=false, which the rule treats as "unknown": the candidate wins.
// The underlying record is unexported and exposed through the alias so the
// library adds no exported-field record.
type PathStat = pathStat

type pathStat struct {
	OK      bool
	Missing bool
	ModTime int64 // unix nanos; compared only when both stats are OK
}

// MergeRolloutPath decides which cached rollout path a registry registration
// keeps when a new metadata/SQLite/remote path disagrees with the cached one.
//
// A process may still hold an older segment, or SQLite/remote metadata may
// still name a stale .jsonl path after Codex compressed it to .jsonl.zst. The
// rule never replaces a live existing path with a missing or older one:
//   - an empty candidate keeps the old path;
//   - on Windows the same path compared case-insensitively (cleaned) is the old;
//   - if the old path stats OK and the candidate is confirmed missing, keep old;
//   - if both stats OK, keep whichever is newer by mtime, breaking equal mtimes
//     by the lexicographically larger path (the older segment convention);
//   - any other stat failure leaves the candidate as the recorded path.
//
// The node supplies the Stat facts; this is the pure decision.
func MergeRolloutPath(oldPath, newPath string, oldStat, newStat PathStat) string {
	if newPath == "" {
		return oldPath
	}
	if oldPath == "" || oldPath == newPath {
		return newPath
	}
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Clean(oldPath), filepath.Clean(newPath)) {
		return oldPath
	}
	if oldStat.OK {
		if newStat.Missing {
			return oldPath
		}
		if newStat.OK {
			if oldStat.ModTime > newStat.ModTime || oldStat.ModTime == newStat.ModTime && oldPath > newPath {
				return oldPath
			}
		}
	}
	return newPath
}
