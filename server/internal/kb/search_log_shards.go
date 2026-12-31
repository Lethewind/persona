package kb

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A watch event supplies a name, not the entry type seen by a full walk.
// Keep rejected paths dirty so older postings cannot put them back.
func skipDirtyLogShard(root, rel string) bool {
	return strings.HasPrefix(rel, KindProject+"/") && isProjectLogShardRel(rel) &&
		!statLogShard(filepath.Join(root, rel)).ok
}

func (r *searchRequest) dirtyLogShard(rel string) bool {
	return r != nil && strings.HasPrefix(rel, KindProject+"/") && r.dirty[rel] && isProjectLogShardRel(rel)
}

func (r *searchRequest) statCandidate(rel, path string) fileTime {
	if r.dirtyLogShard(rel) {
		return statLogShard(path)
	}
	return statFile(path)
}

// Lstat only checks the last component. A ranked walk also skips links
// in place of projects, the project directory or its logs directory.
func validLogShardDirs(path string) bool {
	logs := filepath.Dir(path)
	project := filepath.Dir(logs)
	for _, dir := range []string{filepath.Dir(project), project, logs} {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

func statLogShard(path string) fileTime {
	if !validLogShardDirs(path) {
		return fileTime{}
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return fileTime{}
	}
	return fileTime{mod: info.ModTime().UnixNano(), size: info.Size(), ok: true}
}

// A replacement can preserve size and mtime. Read through the same strict
// handle as the timeline before considering cached text or parsed rows.
func (s *tieredScan) readDirtyLogShard(path string, st fileTime) *findText {
	if !st.ok || !validLogShardDirs(path) {
		return nil
	}
	start := time.Now()
	f, info, err := openRegularFileStrict(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	if info.Size() != st.size || info.ModTime().UnixNano() != st.mod {
		return nil
	}
	s.engine.find.reads.Add(1)
	s.stats.noteDiskRead()
	raw, err := io.ReadAll(io.LimitReader(f, st.size+1))
	after, statErr := f.Stat()
	ok := err == nil && int64(len(raw)) == st.size && statErr == nil &&
		after.Size() == st.size && after.ModTime().UnixNano() == st.mod
	s.stats.readDone(start, ok)
	if !ok {
		return nil
	}
	return newFindText(fileStat{path: path, mod: st.mod, size: st.size}, string(searchableReplayText(path, raw)))
}
