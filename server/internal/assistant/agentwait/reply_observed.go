package agentwait

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// NeedsYou reports whether sess is blocked on user input or pending interactions.
func NeedsYou(sess *proto.Session) bool {
	return sess.Status == proto.StatusBlocked || sess.State == proto.StateNeedsYou || sess.PendingInteractions > 0
}

func sendTimeAfterBaseline(sentAt, baselineUpdatedAt, at time.Time) bool {
	if at.IsZero() {
		return false
	}
	if !baselineUpdatedAt.IsZero() {
		return at.After(baselineUpdatedAt)
	}
	return !at.Before(sentAt)
}

func readHasInputBefore(items []proto.Item, endIdx int, inputID string) bool {
	if inputID == "" {
		return false
	}
	seen := false
	for i := 0; i < endIdx && i < len(items); i++ {
		it := items[i]
		if it.Role != "user" {
			continue
		}
		if it.ClientMsgID == inputID {
			seen = true
		} else if seen && it.Kind == proto.KindText {
			return false
		}
	}
	return seen
}

func readInputStillUnanswered(items []proto.Item, inputID string) bool {
	if inputID == "" {
		return false
	}
	idx := -1
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Role == "user" && items[i].ClientMsgID == inputID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	for _, it := range items[idx+1:] {
		switch {
		case it.Kind == "turn_duration",
			it.Kind == proto.KindNotice && it.Text == transcript.InterruptedNotice,
			it.Role == "assistant" && it.Kind == proto.KindText && !it.Narration && strings.TrimSpace(it.Text) != "",
			it.Role == "user" && it.Kind == proto.KindText && it.ClientMsgID != inputID:
			return false
		}
	}
	return true
}

func readTranscriptCompleted(sentAt, baselineUpdatedAt time.Time, inputID string, sess proto.Session, items []proto.Item) bool {
	if len(items) == 0 {
		return false
	}
	if endKey, endAt := transcript.LastTurnEnd(items); endKey != "" {
		if inputID != "" && readHasInputBefore(items, len(items), inputID) {
			return true
		}
		return sendTimeAfterBaseline(sentAt, baselineUpdatedAt, endAt)
	}
	if sess.Status == proto.StatusWorking {
		return false
	}
	if sess.Status != proto.StatusDone && sess.Status != proto.StatusIdle {
		return false
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == proto.KindNotice && it.Text != transcript.InterruptedNotice && !it.Wake && it.Task == nil && it.Injected == nil:
			continue
		case it.Kind == proto.KindText && it.Role == "assistant" && !it.Narration && strings.TrimSpace(it.Text) != "":
			if inputID != "" && readHasInputBefore(items, i, inputID) {
				return true
			}
			return sendTimeAfterBaseline(sentAt, baselineUpdatedAt, it.TS)
		default:
			return false
		}
	}
	return false
}

// ObservedReply reports whether reading (sess, items) at readAt observed a settled or completed
// outcome for a tracked agent_send target rather than peeking mid-turn before the reply exists.
// Updates sawWorking in place when sess is observed working.
func ObservedReply(settled bool, sentAt, baselineUpdatedAt time.Time, baselineRev int64, inputID string, sawWorking *bool, sess proto.Session, items []proto.Item, readAt time.Time, offlineGrace time.Duration) bool {
	if settled {
		return true
	}
	if readAt.Before(sentAt) {
		return false
	}
	if inputID != "" && readInputStillUnanswered(items, inputID) &&
		!NeedsYou(&sess) && sess.Status != proto.StatusInterrupted {
		return false
	}
	if readTranscriptCompleted(sentAt, baselineUpdatedAt, inputID, sess, items) {
		return true
	}
	if sess.Status == proto.StatusWorking {
		if sawWorking != nil {
			*sawWorking = true
		}
		return false
	}
	if NeedsYou(&sess) {
		return true
	}
	if sess.Status == proto.StatusOffline {
		return readAt.Sub(sentAt) >= offlineGrace
	}
	if (sawWorking == nil || !*sawWorking) && sess.Rev <= baselineRev && !sess.UpdatedAt.After(baselineUpdatedAt) {
		return false
	}
	switch sess.Status {
	case proto.StatusDone, proto.StatusIdle, proto.StatusInterrupted:
		return true
	}
	return false
}

// ReconcileTarget inspects sess against a tracked agent_send target's baseline and reports whether the target
// settled, updating sawWorking in place and returning the settled outcome string.
func ReconcileTarget(sentAt, baselineUpdatedAt time.Time, baselineRev int64, sawWorking *bool, sess *proto.Session, now time.Time, offlineGrace time.Duration, turnOutcome func(proto.Session) string) (string, bool) {
	if sess != nil && sess.Status == proto.StatusWorking {
		if sawWorking != nil {
			*sawWorking = true
		}
		return "", false
	}
	if sess != nil && NeedsYou(sess) {
		return "needs_you", true
	}
	if sess == nil || sess.Status == proto.StatusOffline {
		if now.Sub(sentAt) < offlineGrace {
			return "", false
		}
		return "offline", true
	}
	if (sawWorking == nil || !*sawWorking) && sess.Rev <= baselineRev && !sess.UpdatedAt.After(baselineUpdatedAt) {
		return "", false
	}
	switch sess.Status {
	case proto.StatusDone, proto.StatusIdle:
		return turnOutcome(*sess), true
	case proto.StatusInterrupted:
		return "interrupted", true
	}
	return "", false
}

// ParseDetailRefs extracts (machine, session) pairs from a formatted agent_send_replies detail string.
func ParseDetailRefs(detail string) [][2]string {
	if strings.TrimSpace(detail) == "" {
		return nil
	}
	var refs [][2]string
	for _, part := range strings.Split(detail, "; ") {
		idx := strings.LastIndex(part, " (")
		if idx < 0 {
			continue
		}
		rest := part[idx+2:]
		end := strings.Index(rest, "):")
		if end <= 0 {
			continue
		}
		mid, sid, ok := strings.Cut(rest[:end], "/")
		if ok && mid != "" && sid != "" {
			refs = append(refs, [2]string{mid, sid})
		}
	}
	return refs
}

// NarrowDetail removes entries matching (machine, session) from a formatted agent_send_replies detail string.
func NarrowDetail(detail, machine, session string, onlyNeedsYou bool) (next string, incomplete, changed, drop bool) {
	needle := "(" + machine + "/" + session + "):"
	parts := strings.Split(detail, "; ")
	remaining := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.Contains(part, needle) && (!onlyNeedsYou || strings.HasSuffix(strings.TrimSpace(part), ": needs_you")) {
			changed = true
			continue
		}
		if strings.TrimSpace(part) != "" {
			remaining = append(remaining, part)
		}
	}
	if !changed {
		return "", false, false, false
	}
	if len(remaining) == 0 {
		return "", false, true, true
	}
	for _, part := range remaining {
		if !strings.HasSuffix(strings.TrimSpace(part), ": replied") {
			incomplete = true
			break
		}
	}
	return strings.Join(remaining, "; "), incomplete, true, false
}
