// Codex rollout rate-limit parsing. These functions read the token_count rate_limits payload that
// Codex writes into a rollout tail; the file tailing itself stays in the node root.

package usagequota

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// codexLimitSample is one token_count event's rate_limits.
type codexLimitSample struct {
	At      time.Time
	Plan    string
	Windows []proto.UsageWindow
}

// CodexLimitSample is the exported alias of codexLimitSample for white-box tests outside the
// package; the node shim keeps its own field-shaped view.
type CodexLimitSample = codexLimitSample

// CodexTailBytes is how much of a rollout's end is searched for the last token_count event.
const CodexTailBytes = 512 << 10

// LastCodexSampleFromTail scans a rollout tail backward for the newest Codex-owned token_count
// rate_limits line. The caller is responsible for slicing the file's last CodexTailBytes and
// removing the first (cut) line; the scan itself is the exact line walk the node used.
func LastCodexSampleFromTail(buf []byte) (CodexLimitSample, bool) {
	for end := len(buf); end > 0; {
		start := bytes.LastIndexByte(buf[:end], '\n') + 1
		if s, ok := ParseCodexRateLimits(buf[start:end]); ok {
			return s, true
		}
		end = start - 1
	}
	return CodexLimitSample{}, false
}

// codexLimitWindow is the raw primary/secondary window of a Codex rate_limits payload.
type codexLimitWindow struct {
	UsedPercent   *float64 `json:"used_percent"`
	WindowMinutes *int     `json:"window_minutes"`
	ResetsAt      *int64   `json:"resets_at"`
}

// CodexAccountName renders the display name for a Codex plan ("Codex" for an empty plan).
func CodexAccountName(plan string) string {
	if plan == "" {
		return "Codex"
	}
	return "Codex " + strings.ToUpper(plan[:1]) + plan[1:]
}

// AppendCodexWindow appends one parsed Codex window when it carries a percentage and a positive
// length; an epoch-second reset is converted to UTC.
func AppendCodexWindow(windows []proto.UsageWindow, usedPercent *float64, minutes *int, resetsAt *int64) []proto.UsageWindow {
	if usedPercent == nil || minutes == nil || *minutes <= 0 {
		return windows
	}
	win := proto.UsageWindow{Label: proto.WindowLabel(*minutes), WindowMinutes: *minutes, UsedPercent: ClampPercent(*usedPercent)}
	if resetsAt != nil && *resetsAt > 0 {
		t := time.Unix(*resetsAt, 0).UTC()
		win.ResetsAt = &t
	}
	return append(windows, win)
}

// ParseCodexRateLimits reads one rollout line; ok only for a token_count event of Codex's own limit
// that carries at least one window with a length.
func ParseCodexRateLimits(line []byte) (codexLimitSample, bool) {
	if !bytes.Contains(line, []byte(`"rate_limits"`)) {
		return codexLimitSample{}, false
	}
	var l struct {
		Timestamp string `json:"timestamp"`
		Payload   struct {
			Type       string `json:"type"`
			RateLimits *struct {
				LimitID   *string           `json:"limit_id"`
				PlanType  *string           `json:"plan_type"`
				Primary   *codexLimitWindow `json:"primary"`
				Secondary *codexLimitWindow `json:"secondary"`
			} `json:"rate_limits"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &l) != nil || l.Payload.Type != "token_count" || l.Payload.RateLimits == nil {
		return codexLimitSample{}, false
	}
	rl := l.Payload.RateLimits
	if rl.LimitID != nil && *rl.LimitID != "" && *rl.LimitID != "codex" { // a model's own limit ("premium")
		return codexLimitSample{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, l.Timestamp)
	if err != nil {
		return codexLimitSample{}, false
	}
	s := codexLimitSample{At: at}
	if rl.PlanType != nil {
		s.Plan = strings.ToLower(strings.TrimSpace(*rl.PlanType))
	}
	for _, w := range []*codexLimitWindow{rl.Primary, rl.Secondary} {
		if w != nil {
			s.Windows = AppendCodexWindow(s.Windows, w.UsedPercent, w.WindowMinutes, w.ResetsAt)
		}
	}
	return s, len(s.Windows) > 0
}
