package history

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// LastRoundFileName is the small, privacy-safe round summary written under
// the history sidecar after each executor round.
const LastRoundFileName = "last-round.json"

// LastRoundSummary is the complete on-disk last-round document. It contains
// only timestamps, mode/reason enums and counters: no chat ids, paths, source
// identifiers, message content, model answers or error bodies.
type LastRoundSummary struct {
	StartedAt               string `json:"started_at"`
	FinishedAt              string `json:"finished_at"`
	Mode                    string `json:"mode"`
	EffectiveMemoryYieldMiB int64  `json:"effective_memory_yield_mib"`
	MemoryPeakMiB           int64  `json:"memory_peak_mib"`
	DeferredWindow          bool   `json:"deferred_window"`
	Yielded                 bool   `json:"yielded"`
	YieldReason             string `json:"yield_reason"`
	ExcludedBySource        int    `json:"excluded_by_source"`
	ExcludedByBlockedChat   int    `json:"excluded_by_blocked_chat,omitempty"`
	ExcludedByChatMetaError int    `json:"excluded_by_chat_meta_error,omitempty"`
	SkippedByPrivacy        int    `json:"skipped_by_privacy,omitempty"`
	SkippedUnsafeArchive    int    `json:"skipped_unsafe_archive,omitempty"`
	Processed               int    `json:"processed"`
	Replayed                int    `json:"replayed"`
	ModelCalls              int    `json:"model_calls"`
	Committed               int    `json:"committed"`
	ErrorCount              int    `json:"error_count"`
}

// safeLastRoundYieldReason reduces cooperative yield reasons to fixed enum
// values. The primary-pass reason may carry a pass name in the executor report;
// the persisted summary keeps only the stable prefix. Unknown values collapse
// to "other" so an injected reason can never smuggle free text into the file.
func safeLastRoundYieldReason(reason string) string {
	reason = strings.TrimSpace(reason)
	switch reason {
	case "", "memory_pressure", "pause_background", historyCheckpointStopReason:
		return reason
	}
	if strings.HasPrefix(reason, "primary_pass_running") {
		return "primary_pass_running"
	}
	return "other"
}

// writeLastRound atomically replaces last-round.json with owner-only
// permissions. Failures are non-fatal to the executor and are reported through
// its addError path by the caller.
func writeLastRound(store *Store, summary LastRoundSummary) error {
	return writeJSONAtomic(store.Path(LastRoundFileName), summary)
}

// ReadLastRound loads the optional summary from a data directory. Callers that
// preserve compatibility with older sidecars should treat any error (missing,
// unreadable or malformed file) as "no last-round summary".
func ReadLastRound(dataDir string) (*LastRoundSummary, error) {
	b, err := os.ReadFile(filepath.Join(dataDir, DirName, LastRoundFileName))
	if err != nil {
		return nil, err
	}
	var summary LastRoundSummary
	if err := json.Unmarshal(b, &summary); err != nil {
		return nil, err
	}
	return &summary, nil
}
