package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// KBProjectCacheEntry is one project's resolved metadata plus the list observation it came from. It is
// performance data only: Projects remains the authoritative exit-project list and is what state snapshots hash.
type KBProjectCacheEntry struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Aliases       []string `json:"aliases,omitempty"`
	Dirs          []string `json:"dirs,omitempty"`
	MergedInto    string   `json:"merged_into,omitempty"`
	ListUpdatedAt string   `json:"list_updated_at,omitempty"`
	FetchedAt     string   `json:"fetched_at,omitempty"`
}

// KBProjectsCache is the persistent incremental project resolution cache. FullReconciledAt is the last complete
// refresh: until it ages out, an unchanged list row needs no entity Get.
type KBProjectsCache struct {
	FullReconciledAt string                `json:"full_reconciled_at,omitempty"`
	Entries          []KBProjectCacheEntry `json:"entries,omitempty"`
}

// KBProjectsFile is ledger/kb-projects.json. The split store owns Projects; Cache is maintained by the source
// refresh path and preserved across ordinary state saves.
type KBProjectsFile struct {
	Projects []entry.KBProject `json:"projects"`
	Cache    *KBProjectsCache  `json:"cache,omitempty"`
}

// LoadKBProjectsFile reads the project ledger file. A missing or empty file is an empty value.
func LoadKBProjectsFile(dir string) (*KBProjectsFile, error) {
	f := &KBProjectsFile{}
	if dir == "" {
		return f, nil
	}
	b, err := os.ReadFile(splitPath(dir, LedgerKBProjectsFile))
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return f, nil
	}
	if err := json.Unmarshal(b, f); err != nil {
		return nil, err
	}
	return f, nil
}

// UpdateKBProjectsFile updates only the performance cache in the project ledger. The authoritative Projects slice is
// always preserved: source refreshes that do not hold the store lock must never change it. It writes neither
// state.json nor the authoritative project list, and synchronizes the split manifest's hash row after the write.
func (s *Store) UpdateKBProjectsFile(_ []entry.KBProject, cache *KBProjectsCache) (bool, error) {
	if s == nil || s.Dir == "" || cache == nil {
		return false, nil
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if s.txnActive.Load() {
		return false, ErrTxnActive
	}
	changed, err := updateKBProjectsFileLocked(s.Dir, cache)
	if err != nil || !changed || s.split == nil {
		return changed, err
	}
	f, err := LoadKBProjectsFile(s.Dir)
	if err != nil {
		return true, err
	}
	b, err := encodeJSONValue(f)
	if err != nil {
		return true, err
	}
	rt := s.split
	sum := splitSHA256Hex(b)
	row := SplitFile{Bytes: int64(len(b)), Records: len(f.Projects), SHA256: sum}
	if rt.sums == nil {
		rt.sums = map[string]string{}
	}
	if rt.sizes == nil {
		rt.sizes = map[string]int64{}
	}
	if rt.files == nil {
		rt.files = map[string]SplitFile{}
	}
	rt.sums[LedgerKBProjectsFile] = sum
	rt.sizes[LedgerKBProjectsFile] = int64(len(b))
	rt.files[LedgerKBProjectsFile] = row
	if rt.man != nil {
		if err := rt.writeManifestLedgerRowUpdate(s.nowTime(), rt.man.Seq, LedgerKBProjectsFile, row); err != nil {
			return true, err
		}
	}
	return true, nil
}

// StageKBProjectsCache hands the daily pass's cache update to the Stage 5 ledger write. The cache is consumed once by
// writeSidecars; BeginTxn, AbortTxn and reload discard a value that cannot commit.
func (s *Store) StageKBProjectsCache(cache *KBProjectsCache) {
	if s == nil || cache == nil {
		return
	}
	cp := cloneKBProjectsCache(cache)
	s.saveMu.Lock()
	s.stagedKBCache = cp
	s.saveMu.Unlock()
}

func cloneKBProjectsCache(cache *KBProjectsCache) *KBProjectsCache {
	if cache == nil {
		return nil
	}
	cp := &KBProjectsCache{FullReconciledAt: cache.FullReconciledAt,
		Entries: make([]KBProjectCacheEntry, len(cache.Entries))}
	for i, ce := range cache.Entries {
		ce.Aliases = append([]string(nil), ce.Aliases...)
		ce.Dirs = append([]string(nil), ce.Dirs...)
		cp.Entries[i] = ce
	}
	return cp
}

func updateKBProjectsFileLocked(dir string, cache *KBProjectsCache) (bool, error) {
	path := splitPath(dir, LedgerKBProjectsFile)
	f := &KBProjectsFile{}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if uerr := json.Unmarshal(raw, f); uerr != nil {
			// Atomic replacement makes a torn file unlikely; a malformed one is rebuilt from the next good read.
			f = &KBProjectsFile{}
		}
	}
	if cache != nil {
		f.Cache = cache
	}
	b, err := encodeJSONValue(f)
	if err != nil {
		return false, err
	}
	if bytes.Equal(bytes.TrimSpace(raw), bytes.TrimSpace(b)) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, err
	}
	if err := writeJSONAtomic(path, f); err != nil {
		return false, err
	}
	return true, nil
}

// preserveKBProjectsCacheOnSave keeps the separately maintained cache when a state save rewrites Projects.
// Cache data never participates in state fingerprints or rehydration equality.
func preserveKBProjectsCacheOnSave(dir string, b []byte) []byte {
	old, err := LoadKBProjectsFile(dir)
	if err != nil || old == nil || old.Cache == nil {
		return b
	}
	return mergeKBProjectsCache(b, old.Cache)
}

func mergeKBProjectsCache(b []byte, cache *KBProjectsCache) []byte {
	if cache == nil {
		return b
	}
	var f KBProjectsFile
	if err := json.Unmarshal(b, &f); err != nil {
		return b
	}
	f.Cache = cache
	nb, err := encodeJSONValue(&f)
	if err != nil {
		return b
	}
	return nb
}
