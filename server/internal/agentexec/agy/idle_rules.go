package agy

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Automatic idle compaction timing and error classification for Antigravity
// sessions. After a transient failed automatic compaction a session waits
// RetryCooldown before the next try, doubling with each failure in a row up to
// RetryCooldownMax (#17260). Permanent unreadable/missing session errors are
// latched as uncompactable and persisted by the node root.
const (
	RetryCooldown    = 5 * time.Minute
	RetryCooldownMax = 4 * time.Hour

	// WarmCompactMaxAge bounds how long after a turn's end its warm compaction may still start. The end of the turn
	// starts it at once; the reaper, which sweeps once a minute, retries one that could not start then (no free slot,
	// an input holding the write lock, a paused account) while the turn is still recent.
	WarmCompactMaxAge = 3 * time.Minute
)

// PreInputDue reports whether an Antigravity conversation's context is close enough to its model's hard limit that
// the next input must wait for a compaction first: tokens fill proto.ContextNearlyFullShare of window, the model's
// window (the one agy reports with its usage, else the launcher's or the model catalog's). It is the share at which
// compact_if_full and agent_send already compact an Agent ahead of a message, because the next turn would make the
// runtime compact mid-turn or run out as it reads. An unknown window (0) is never close (#35565).
func PreInputDue(tokens, window int) bool {
	return proto.ContextNearlyFull(tokens, window)
}

// WarmDue reports whether an Assistant conversation whose context reached its soft window (soft > 0, the
// assistant.main_compact_window) is due its silent compaction. At a turn's end (atTurnEnd) it is, once the turn has
// settled and while the conversation's last activity (endedAt) is at most WarmCompactMaxAge old, so a restart or a
// lowered window does not wake old conversations. Before an input it is only when the context is close to the hard
// limit (PreInputDue): below that the input is written right away and the end of its turn compacts (#35565).
func WarmDue(soft, tokens, window int, endedAt, now time.Time, atTurnEnd bool) bool {
	if soft <= 0 || tokens < soft {
		return false
	}
	if !atTurnEnd {
		return PreInputDue(tokens, window)
	}
	age := now.Sub(endedAt)
	return !endedAt.IsZero() && age >= 0 && age <= WarmCompactMaxAge
}

// RetryDelay is the wait after failures failed attempts in a row.
func RetryDelay(failures int) time.Duration {
	d := RetryCooldown
	for i := 1; i < failures && d < RetryCooldownMax; i++ {
		d *= 2
	}
	return min(d, RetryCooldownMax)
}

// UnreadableError reports whether err indicates a permanently unreadable or
// missing Antigravity session that will not succeed on blind retries (both plain
// error text and structured not_found errors).
func UnreadableError(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case "not_found", "conversation_deleted":
			return true
		}
		if len(re.Data) > 0 {
			var data struct {
				Reason string `json:"reason"`
			}
			if json.Unmarshal(re.Data, &data) == nil {
				switch data.Reason {
				case "session_unreadable", proto.NotFoundNoTranscript, proto.NotFoundUnknownSession:
					return true
				}
			}
		}
		if UnreadableMessage(re.Message) {
			return true
		}
	}
	return UnreadableMessage(err.Error())
}

// UnreadableMessage recognizes the stable substrings of unreadable-session
// failures.
func UnreadableMessage(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "failed to read session") ||
		strings.Contains(lower, "session_unreadable") ||
		strings.Contains(lower, "invalidsession") ||
		strings.Contains(lower, "invalid session") ||
		strings.Contains(lower, "antigravity conversation not found") ||
		strings.Contains(lower, "antigravity session is closed") ||
		strings.Contains(lower, "conversation not found") ||
		strings.Contains(lower, "session not found")
}

// QuotaFailure reports whether an automatic compaction failed for lack of account quota, which pauses automatic
// compaction for the launcher or profile rather than the session alone (#19409).
func QuotaFailure(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch strings.ToLower(re.Code) {
		case proto.TurnErrorUsageLimit, "resource_exhausted", "resourceexhausted", "quota_exhausted", "insufficient_quota", "429":
			return true
		}
	}
	message := err.Error()
	if message == "" || assistantwire.GatewayCapacityText(message) {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(message))
	return agytranscript.ClassifyTurnErrorKind(message) == proto.TurnErrorUsageLimit || modelretry.RateLimited(message) ||
		strings.Contains(lower, "resource_exhausted") || strings.Contains(lower, "resourceexhausted") ||
		strings.HasPrefix(lower, "quota exceeded") || strings.HasPrefix(lower, "quota exhausted") ||
		strings.HasPrefix(lower, "usage_limit")
}

// RowSafeIdle reports whether a session row itself is quiescent enough to
// compact (no working/needs-you state, pending interactions, background work,
// running subagents or workflows).
func RowSafeIdle(row proto.Session) bool {
	if row.SessionID == "" || row.Archived || row.IsSubagent || row.Starting || row.StartError != "" {
		return false
	}
	if row.Status != proto.StatusIdle && row.Status != proto.StatusDone {
		return false
	}
	if row.State == proto.StateWorking || row.State == proto.StateNeedsYou {
		return false
	}
	if row.PendingInteractions > 0 || len(row.Queued) > 0 {
		return false
	}
	if row.BackgroundWorking || row.BackgroundWaiting || len(row.Background) > 0 || row.WokeByTask || row.Loop != nil {
		return false
	}
	for _, sub := range row.Subagents {
		if sub.Running {
			return false
		}
	}
	for _, wf := range row.Workflows {
		if wf.Running {
			return false
		}
	}
	return true
}

// SkipPreInputCommand reports whether the pre-input text is a bare control
// command (/compact, /clear, …) or carries images, which must not trigger the
// idle compaction gate.
func SkipPreInputCommand(text string, images int) bool {
	if images > 0 {
		return false
	}
	fields := strings.Fields(strings.TrimSpace(text))
	if len(fields) == 0 {
		return true
	}
	switch strings.ToLower(fields[0]) {
	case "/compact", "/clear", "/new", "/exit", "/quit", "/reset":
		return true
	default:
		return false
	}
}
