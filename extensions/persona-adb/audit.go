package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// auditEntry is one append-only JSONL audit record. The hub data directory is
// supplied by the SDK at Init; the file lives under it and never leaves the
// machine. Command output is not recorded in full by default: only byte count
// and sha256 are kept, matching the plan's privacy default.
type auditEntry struct {
	Time        string   `json:"time"`
	Tool        string   `json:"tool"`
	Op          string   `json:"op"`
	Serial      string   `json:"serial,omitempty"`
	Machine     string   `json:"machine,omitempty"`
	Argv        []string `json:"argv,omitempty"`
	Confirmed   bool     `json:"confirmed"`
	ConfirmMode string   `json:"confirm_mode,omitempty"`
	OK          bool     `json:"ok"`
	ExitCode    int      `json:"exit_code,omitempty"`
	OutBytes    int      `json:"out_bytes,omitempty"`
	OutSHA256   string   `json:"out_sha256,omitempty"`
	DurationMS  int64    `json:"duration_ms"`
	Error       string   `json:"error,omitempty"`
	SessionID   string   `json:"session_id,omitempty"`
}

type auditLog struct {
	mu   sync.Mutex
	path string
}

func newAuditLog(dataDir string) *auditLog {
	if dataDir == "" {
		return &auditLog{}
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "audit"), 0o700); err != nil {
		return &auditLog{}
	}
	return &auditLog{path: filepath.Join(dataDir, "audit", "persona-adb.jsonl")}
}

func (a *auditLog) append(e auditEntry) {
	if a == nil || a.path == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	f, err := os.OpenFile(a.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	b = append(b, '\n')
	_, _ = f.Write(b)
}

func (a *auditLog) tail(limit int) []auditEntry {
	if a == nil || a.path == "" {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	raw, err := os.ReadFile(a.path)
	if err != nil {
		return nil
	}
	lines := splitLines(raw)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	out := make([]auditEntry, 0, len(lines))
	for _, ln := range lines {
		var e auditEntry
		if json.Unmarshal(ln, &e) == nil {
			out = append(out, e)
		}
	}
	return out
}

func splitLines(b []byte) [][]byte {
	var out [][]byte
	start := 0
	for i, c := range b {
		if c == '\n' {
			if i > start {
				out = append(out, b[start:i])
			}
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, b[start:])
	}
	return out
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }
