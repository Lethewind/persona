package history

import (
	"context"
	"errors"
	"hash/fnv"
	"strings"
	"time"
)

// History discovery layer: the read-only KB
// abstraction, the nightly 1/7 rotation bucket and the cross-chat read budget. The concrete
// adapter over internal/kbsrc lives in kb_adapter.go; tests use an in-memory fake. This
// package never calls a model and never touches state.json.

// ErrKBChatNotFound is returned by a KBReader when a chat or its metadata does not exist.
// The package already has a generic ErrNotFound from the sidecar digest-key log; the KB boundary
// keeps its own named sentinel so call sites read clearly.
var ErrKBChatNotFound = errors.New("history: kb chat not found")

// ErrDayNotFound is returned by a KBReader when a requested day file has no messages.
var ErrDayNotFound = errors.New("history: kb day not found")

const (
	// DefaultMaxKBGetsPerRun bounds the number of kb.get meta reads in one discovery round
	// (at most 400 kb.get calls per night; one logical kb.list pass is always enough
	// because the adapter pages internally).
	DefaultMaxKBGetsPerRun = 400

	// RotationBuckets is the nightly rotation width: each chat lands in one of seven stable
	// buckets and every bucket gets a routine metadata check once per week.
	RotationBuckets = 7

	// DefaultFullReconcileDays is the periodic full-chain reconciliation interval (28 days):
	// each scanned chat lands in one of 28 stable daily buckets so steady-state full walks
	// stay well within per-day discovery capacity while still catching in-place edits whose
	// message count and last_at did not change.
	DefaultFullReconcileDays = 28

	// DayLayout is the accepted KB calendar-day format (Hub day files are YYYY-MM-DD).
	DayLayout = "2006-01-02"
)

// KBChat is one chat row from a full kb.list kind=chats pass. Updated is the list entry's
// updated timestamp, which for chats the Hub derives from last_at.
type KBChat struct {
	ID      string
	Source  string
	Updated time.Time
}

// KBMeta is the chat metadata read by kb.get: the authoritative source id, the cumulative
// message count (the cheap growth signal) and the chat's last message time.
type KBMeta struct {
	ID       string
	Name     string
	Source   string
	Messages int64
	LastAt   time.Time
}

// KBMessage is one message row returned by kb.day. Text is the normalized row text the
// curator later parses (speaker prefix included), so fingerprints stay aligned with the
// content the history executor will consume.
type KBMessage struct {
	N    int
	Text string
}

// KBDay is one day's messages plus the prev/next day-chain links.
type KBDay struct {
	Day      string
	Prev     string
	Next     string
	Messages []KBMessage
}

// KBReader is the clean read-only KB surface the discovery and location layers depend on.
// ListChats performs the single full chats listing (paging inside the adapter);
// GetChatMeta reads one chat's meta; ReadDay reads one day file and its prev chain.
type KBReader interface {
	ListChats(ctx context.Context) ([]KBChat, error)
	GetChatMeta(ctx context.Context, chatID string) (KBMeta, error)
	ReadDay(ctx context.Context, chatID, day string) (KBDay, error)
}

// SourceAllowedFunc reports whether a KB source id is covered by the lane's source list.
// A nil func means every source is allowed. The app wires curate.HistoryLaneConfig.SourceAllowed
// so event-time and discovery-time filtering share one implementation.
type SourceAllowedFunc func(source string) bool

// StableBucket returns the stable 0..mod-1 hash bucket of a chat id. FNV-1a is used because
// the assignment must be deterministic across runs and processes (no random salt) and good
// enough to spread chat ids evenly; mod <= 0 falls back to RotationBuckets.
func StableBucket(chatID string, mod int) int {
	if mod <= 0 {
		mod = RotationBuckets
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(chatID))
	return int(h.Sum64() % uint64(mod))
}

// NightBucket returns the rotation bucket selected for t: the non-negative UTC day count
// since the epoch modulo mod. Consecutive calendar nights advance the bucket by one and the
// cycle is exactly mod nights (the year boundary is irrelevant because the count is
// continuous). Negative times (before 1970) are folded to a non-negative day count.
func NightBucket(t time.Time, mod int) int {
	if mod <= 0 {
		mod = RotationBuckets
	}
	days := t.UTC().Unix() / 86400
	if days < 0 {
		days = -days
	}
	return int(days % int64(mod))
}

// FormatInstant renders a time as RFC3339Nano UTC for watermark stamps. A zero time
// formats to the empty string so a chat with no last_at never pollutes watermark.json with
// the Go zero-year timestamp.
func FormatInstant(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// formatInstant is the package-local shorthand used by the discovery/location layer.
func formatInstant(t time.Time) string { return FormatInstant(t) }

// ValidDay reports whether s is a strict YYYY-MM-DD calendar day.
func ValidDay(s string) bool {
	t, err := time.Parse(DayLayout, s)
	return err == nil && t.Format(DayLayout) == s
}

// IsHistoryDay reports whether day is strictly before the configured YYYY-MM-DD horizon.
// It mirrors curate.HistoryLaneConfig.IsHistoryDay (the history package stays dependency
// free of the curate package); an empty horizon classifies nothing as historical.
func IsHistoryDay(day, horizon string) bool {
	horizon = strings.TrimSpace(horizon)
	if horizon == "" {
		return false
	}
	h, err := time.Parse(DayLayout, horizon)
	if err != nil {
		return false
	}
	d, err := time.Parse(DayLayout, strings.TrimSpace(day))
	if err != nil {
		return false
	}
	return d.Before(h)
}

// validHorizon reports whether the configured boundary is a real YYYY-MM-DD day.
// An empty or malformed value must not enable current-era cleanup/skipping.
func validHorizon(horizon string) bool {
	return ValidDay(strings.TrimSpace(horizon))
}

// SameInstant reports whether t equals the RFC3339 timestamp stored in a watermark string.
// A parse failure falls back to canonical RFC3339 string equality so a value written by an
// older build still compares honestly.
func SameInstant(t time.Time, stamped string) bool {
	stamped = strings.TrimSpace(stamped)
	if stamped == "" {
		return t.IsZero()
	}
	if wm, ok := parseWatermarkTime(stamped); ok {
		return t.Equal(wm)
	}
	return t.UTC().Format(time.RFC3339Nano) == stamped
}

// parseWatermarkTime parses an RFC3339Nano or RFC3339 timestamp stored in watermark.json.
func parseWatermarkTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// utcDayNumber returns the UTC calendar-day index of t (days since Unix epoch).
func utcDayNumber(t time.Time) int64 {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC).Unix() / 86400
}

// normalizeSourceKey canonicalizes a KB source identifier for grouping and reporting.
func normalizeSourceKey(src string) string {
	return strings.ToLower(strings.TrimSpace(src))
}

// safeSummarySourceKey restricts source keys emitted into discovery summary logs to a
// strict character/length allow-list ([a-z0-9._-]{1,32}), bucketing unexpected values
// under "other" so malformed or account-bearing strings never appear in logs.
func safeSummarySourceKey(src string) string {
	s := normalizeSourceKey(src)
	if s == "" {
		return "unknown"
	}
	if len(s) > 32 {
		return "other"
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			continue
		}
		return "other"
	}
	return s
}

// RunBudget accumulates the read budget of one discovery round across all chats. A zero
// Max* value means unlimited (HistoryLaneConfig preserves 0 as "unlimited" through Normalize).
// The counters count KB day reads actually processed: each read costs one kb.day RPC and the
// canonical text bytes fingerprinted.
type RunBudget struct {
	MaxBytes int
	MaxDays  int

	Bytes int
	Days  int

	// Truncated is set when the round had to stop mid-chain because a budget was reached.
	Truncated bool
}

// DayAllowed reports whether another day read may start under the remaining budget.
func (b *RunBudget) DayAllowed() bool {
	if b.MaxDays > 0 && b.Days >= b.MaxDays {
		return false
	}
	if b.MaxBytes > 0 && b.Bytes >= b.MaxBytes {
		return false
	}
	return true
}
