package mcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	receiptFileVersion = 1
	receiptFileName    = "mcp_receipts.json"
	maxReceipts        = 256
)

// toolReceipt records one mcp_tools.do execution so replays with the same request_id return the exact original result
// without re-running the write, conflicting reuse of a request_id is refused, and a pending receipt blocks silent
// re-execution if a process crashes or fails to persist the committed result after the write ran.
type toolReceipt struct {
	RequestID    string    `json:"request_id"`
	Contribution string    `json:"contribution"`
	ArgsHash     string    `json:"args_hash"`
	ResultText   string    `json:"result_text"`
	At           time.Time `json:"at"`
	Pending      bool      `json:"pending,omitempty"`
}

type receiptFile struct {
	Version int           `json:"version"`
	Entries []toolReceipt `json:"entries"`
}

// receiptStore keeps bounded, atomically persisted receipts in the data directory (or in memory when dir is empty).
// Every mutation persists atomically to disk before updating in-memory state, keeping memory and disk in sync.
// Callers serialize access with ExtHandler.doMu.
type receiptStore struct {
	dir       string
	entries   []toolReceipt
	byID      map[string]int
	loadErr   error
	writeFile func(path string, data []byte) error // defaults to writeFileAtomic; overridable in tests
}

func openReceiptStore(dir string) *receiptStore {
	rs := &receiptStore{
		dir:  dir,
		byID: map[string]int{},
	}
	if dir == "" {
		return rs
	}
	raw, err := os.ReadFile(rs.path())
	if errors.Is(err, fs.ErrNotExist) {
		return rs
	}
	if err != nil {
		rs.loadErr = fmt.Errorf("无法读取执行回执 %s：%w", rs.path(), err)
		return rs
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return rs
	}
	var f receiptFile
	if err := json.Unmarshal(raw, &f); err != nil {
		rs.loadErr = fmt.Errorf("执行回执文件 %s 损坏，未覆盖：%w", rs.path(), err)
		return rs
	}
	if f.Version > receiptFileVersion {
		rs.loadErr = fmt.Errorf("执行回执文件 %s 来自更新版本的家庭管家（格式 %d），未覆盖", rs.path(), f.Version)
		return rs
	}
	if len(f.Entries) > maxReceipts {
		f.Entries = f.Entries[len(f.Entries)-maxReceipts:]
	}
	rs.entries = append([]toolReceipt(nil), f.Entries...)
	rs.reindex()
	return rs
}

func (rs *receiptStore) path() string { return filepath.Join(rs.dir, receiptFileName) }

func (rs *receiptStore) reindex() {
	rs.byID = make(map[string]int, len(rs.entries))
	for i, e := range rs.entries {
		rs.byID[e.RequestID] = i
	}
}

func (rs *receiptStore) lookup(requestID string) (toolReceipt, bool, error) {
	if rs.loadErr != nil {
		return toolReceipt{}, false, rs.loadErr
	}
	idx, ok := rs.byID[requestID]
	if !ok {
		return toolReceipt{}, false, nil
	}
	return rs.entries[idx], true, nil
}

// persist writes next atomically to disk (when dir is set) and updates in-memory state only after the disk write
// succeeds, preventing memory/disk divergence on write failures.
func (rs *receiptStore) persist(next []toolReceipt) error {
	if rs.dir != "" {
		raw, err := json.MarshalIndent(receiptFile{Version: receiptFileVersion, Entries: next}, "", "  ")
		if err != nil {
			return err
		}
		raw = append(raw, '\n')
		write := rs.writeFile
		if write == nil {
			write = writeFileAtomic
		}
		if err := write(rs.path(), raw); err != nil {
			return err
		}
	}
	rs.entries = next
	rs.reindex()
	return nil
}

// begin durably records a pending reservation for entry before a write runs. It does not evict existing committed
// entries so that aborting a failed write leaves the previous window intact.
func (rs *receiptStore) begin(entry toolReceipt) error {
	if rs.loadErr != nil {
		return rs.loadErr
	}
	entry.Pending = true
	next := slices.Clone(rs.entries)
	if idx, ok := rs.byID[entry.RequestID]; ok {
		next[idx] = entry
	} else {
		next = append(next, entry)
	}
	return rs.persist(next)
}

// abort removes a pending reservation after a write failed without mutating household storage.
func (rs *receiptStore) abort(requestID string) error {
	if rs.loadErr != nil {
		return rs.loadErr
	}
	idx, ok := rs.byID[requestID]
	if !ok || !rs.entries[idx].Pending {
		return nil
	}
	next := slices.Delete(slices.Clone(rs.entries), idx, idx+1)
	return rs.persist(next)
}

// commit finalizes a receipt as committed, enforces the maxReceipts bound, and persists atomically before updating memory.
func (rs *receiptStore) commit(entry toolReceipt) error {
	entry.Pending = false
	return rs.record(entry)
}

func (rs *receiptStore) record(entry toolReceipt) error {
	if rs.loadErr != nil {
		return rs.loadErr
	}
	next := slices.Clone(rs.entries)
	if idx, ok := rs.byID[entry.RequestID]; ok {
		next[idx] = entry
	} else {
		next = append(next, entry)
	}
	if over := len(next) - maxReceipts; over > 0 {
		next = append([]toolReceipt(nil), next[over:]...)
	}
	return rs.persist(next)
}

// writeFileAtomic writes data to a temporary sibling file, syncs it, renames it into place, and syncs the directory.
func writeFileAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	closed := false
	defer func() {
		if err != nil {
			if !closed {
				_ = tmp.Close()
			}
			_ = os.Remove(tmpName)
		}
	}()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	closed = true
	if err = os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, derr := os.Open(dir); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// canonicalArgsHash validates raw as a single JSON value (treating empty or null as "{}"), re-encodes it with sorted
// object keys and no extraneous whitespace, and returns the hex-encoded SHA-256 digest.
func canonicalArgsHash(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		sum := sha256.Sum256([]byte("{}"))
		return hex.EncodeToString(sum[:]), nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", invalidParams(fmt.Sprintf("参数不对：%v", err))
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return "", invalidParams("参数不对：有多余的 JSON 内容")
	}
	canonical, err := json.Marshal(v)
	if err != nil {
		return "", invalidParams(fmt.Sprintf("参数不对：%v", err))
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}
