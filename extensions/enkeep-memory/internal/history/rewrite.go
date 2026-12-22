package history

import (
	"os"
	"path/filepath"
)

// rewriteJSONLAtomic replaces a JSONL file with the given raw lines (each written with a
// trailing newline) via temp file + fsync + rename + directory sync. It is used by the history
// compaction paths (dirty-set consumption and queue compaction); the append-only logs' own
// AppendLine path keeps using O_APPEND and never rewrites. Callers must serialize rewrites
// against their own typed append mutex so no append lands on the old inode after rename.
func rewriteJSONLAtomic(path string, lines [][]byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-jsonl-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	for _, line := range lines {
		if len(line) > 0 {
			if _, err := tmp.Write(line); err != nil {
				_ = tmp.Close()
				return err
			}
		}
		if _, err := tmp.Write([]byte{'\n'}); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}
