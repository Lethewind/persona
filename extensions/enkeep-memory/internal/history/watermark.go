package history

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// ChatWatermark is the per-chat reconciliation watermark: the KB meta
// message count at last complete scan, the chat's last message time and when the check ran.
// Count growth is the cheap signal that a chat has new days to locate.
//
// The optional fields are all omitempty so watermark.json written by earlier discovery passes stays
// readable:
//   - Source records the KB source id observed for the chat (list or meta). A lightweight
//     source-filter skip record sets Source+CheckedAt with Scanned=false, so a restrictive
//     source allow-list does not re-spend kb.get on the same out-of-scope chat every round;
//     opening the allow-list later makes Scanned=false chats re-enter planning.
//   - Scanned is true after a chat has completed its chain walk (or incremental early-stop
//     walk on an already-scanned chat) and Messages/LastAt reflect the meta snapshot.
//   - FullScannedAt records when the chat last completed a full-chain walk all the way to
//     the oldest day (not bumped by incremental early-stop walks). Empty on legacy Scanned
//     records falls back to CheckedAt because earlier builds always walked full chains.
//   - ResumeDay is the next oldest day still to scan when a round budget truncated the
//     prev-chain walk; ResumeFullScan preserves full-chain mode across resumed rounds;
//     ScanMessages/ScanLastAt are the meta snapshot that scan started from and
//     ScanAccountedDelta carries the cumulative message-count delta already observed above
//     ResumeDay so incremental early-stop stays exact across resumed rounds.
//   - FullCountMatched records that the last completed full-chain walk's raw per-day message
//     total equaled the scan snapshot's meta message count. Legacy records leave it false,
//     which disables early-stop until a full-chain reconciliation establishes the match.
//     ScanRawMessages carries the raw message total already read by a resumed walk.
type ChatWatermark struct {
	Messages      int64  `json:"messages"`
	LastAt        string `json:"last_at,omitempty"`
	CheckedAt     string `json:"checked_at,omitempty"`
	Source        string `json:"source,omitempty"`
	Scanned       bool   `json:"scanned,omitempty"`
	FullScannedAt string `json:"full_scanned_at,omitempty"`

	ResumeDay          string `json:"resume_day,omitempty"`
	ResumeFullScan     bool   `json:"resume_full_scan,omitempty"`
	ScanMessages       int64  `json:"scan_messages,omitempty"`
	ScanLastAt         string `json:"scan_last_at,omitempty"`
	ScanAccountedDelta int64  `json:"scan_accounted_delta,omitempty"`
	FullCountMatched   bool   `json:"full_count_matched,omitempty"`
	ScanRawMessages    int64  `json:"scan_raw_messages,omitempty"`
}

// WatermarkStore is the atomic JSON sidecar history/watermark.json mapping chat id to
// its watermark. Reads are plain file reads; Update serializes read-modify-write.
type WatermarkStore struct {
	path string
	mu   sync.Mutex
}

// NewWatermarkStore roots the store at path (typically <history>/watermark.json).
func NewWatermarkStore(path string) *WatermarkStore {
	return &WatermarkStore{path: path}
}

// Path returns the sidecar path.
func (w *WatermarkStore) Path() string { return w.path }

// Load returns the full watermark map. A missing or empty file yields an empty map; a
// corrupt file is returned as an error so the caller can rebuild from a KB listing.
func (w *WatermarkStore) Load() (map[string]ChatWatermark, error) {
	b, err := os.ReadFile(w.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]ChatWatermark{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]ChatWatermark{}
	if len(bytes.TrimSpace(b)) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]ChatWatermark{}
	}
	return out, nil
}

// Save atomically replaces the whole watermark map.
func (w *WatermarkStore) Save(m map[string]ChatWatermark) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if m == nil {
		m = map[string]ChatWatermark{}
	}
	return writeJSONAtomic(w.path, m)
}

// Update applies fn to the current watermark of chatID and atomically persists the map.
// If fn returns the zero value the entry is deleted.
func (w *WatermarkStore) Update(chatID string, fn func(ChatWatermark) ChatWatermark) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	m, err := w.loadLocked()
	if err != nil {
		return err
	}
	wm := fn(m[chatID])
	if wm == (ChatWatermark{}) {
		delete(m, chatID)
	} else {
		m[chatID] = wm
	}
	return writeJSONAtomic(w.path, m)
}

// Get returns one chat's watermark.
func (w *WatermarkStore) Get(chatID string) (ChatWatermark, bool, error) {
	m, err := w.Load()
	if err != nil {
		return ChatWatermark{}, false, err
	}
	wm, ok := m[chatID]
	return wm, ok, nil
}

func (w *WatermarkStore) loadLocked() (map[string]ChatWatermark, error) {
	b, err := os.ReadFile(w.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]ChatWatermark{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]ChatWatermark{}
	if len(bytes.TrimSpace(b)) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]ChatWatermark{}
	}
	return out, nil
}

// EnsureDir creates the parent directory.
func (w *WatermarkStore) EnsureDir() error {
	return os.MkdirAll(filepath.Dir(w.path), 0o700)
}
