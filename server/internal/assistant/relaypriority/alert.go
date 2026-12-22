package relaypriority

import (
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	// RelayAlertTool marks a one-shot queue-wait timeout notice sent back to a conversation_send sender.
	RelayAlertTool = "relay_queue_timeout"
	// MaxQueueAlertMinutes caps the configurable relay_queue_alert_minutes setting (24 hours).
	MaxQueueAlertMinutes = 1440
)

// RelayAlertDue reports whether a queued conversation_send has waited at least threshold
// and has not yet triggered its one-shot timeout reminder.
func RelayAlertDue(tool, from, to string, noWake, withdrawn, alerted bool, queuedAt, now time.Time, threshold time.Duration) bool {
	if threshold <= 0 || tool != "conversation_send" || from == "" || from == to {
		return false
	}
	if noWake || withdrawn || alerted || queuedAt.IsZero() {
		return false
	}
	return now.Round(0).Sub(queuedAt.Round(0)) >= threshold
}

// A2AAlertDue reports whether a queued or undelivered A2A request with wake enabled has
// waited at least threshold without triggering its one-shot sender reminder.
func A2AAlertDue(wake bool, sourceSession string, alerted bool, waitStart, now time.Time, threshold time.Duration) bool {
	if threshold <= 0 || !wake || sourceSession == "" || alerted || waitStart.IsZero() {
		return false
	}
	return now.Round(0).Sub(waitStart.Round(0)) >= threshold
}

// FormatWait renders a positive wait duration in lang using i18n locale resources.
func FormatWait(d time.Duration, lang i18n.Lang) string {
	if d < time.Minute {
		secs := max(1, int(d/time.Second))
		return i18n.T(lang, "assistant-conversations.queue_wait_sec", i18n.Args{"count": secs})
	}
	mins := int(d / time.Minute)
	if mins < 60 {
		return i18n.T(lang, "assistant-conversations.queue_wait_min", i18n.Args{"count": mins})
	}
	hours := mins / 60
	rem := mins % 60
	if rem == 0 {
		return i18n.T(lang, "assistant-conversations.queue_wait_hour", i18n.Args{"count": hours})
	}
	return i18n.T(lang, "assistant-conversations.queue_wait_hour_min", i18n.Args{"hours": hours, "minutes": rem})
}

// DescribeRelayWait produces a concise localized explanation of why a queued conversation_send
// has not yet been delivered to its target conversation.
func DescribeRelayWait(lang i18n.Lang, running, starting, ownerTurn, rateLimited, offline bool, queuePos, queueLen int) string {
	switch {
	case offline:
		return i18n.T(lang, "assistant-conversations.relay_wait_offline")
	case rateLimited:
		return i18n.T(lang, "assistant-conversations.relay_wait_rate_limit")
	case ownerTurn:
		return i18n.T(lang, "assistant-conversations.relay_wait_owner_turn")
	case running || starting:
		if queueLen > 1 && queuePos > 1 {
			return i18n.T(lang, "assistant-conversations.relay_wait_running_pos", i18n.Args{"pos": queuePos, "total": queueLen})
		}
		return i18n.T(lang, "assistant-conversations.relay_wait_running")
	case queueLen > 1 && queuePos > 1:
		return i18n.T(lang, "assistant-conversations.relay_wait_queued_pos", i18n.Args{"pos": queuePos, "total": queueLen})
	default:
		return i18n.T(lang, "assistant-conversations.relay_wait_default")
	}
}

// FormatA2AQueueAlert formats a one-shot localized reminder sent back to an A2A caller
// when a queued/undelivered request exceeds the configured queue_alert_minutes threshold.
func FormatA2AQueueAlert(lang i18n.Lang, taskID, targetLabel string, waited time.Duration, reason string, queuedBehindTask bool) string {
	if reason == "" {
		if queuedBehindTask {
			reason = i18n.T(lang, "assistant-conversations.a2a_wait_behind_task")
		} else {
			reason = i18n.T(lang, "assistant-conversations.a2a_wait_busy")
		}
	}
	return i18n.T(lang, "assistant-conversations.a2a_queue_timeout_alert", i18n.Args{
		"task":   taskID,
		"target": targetLabel,
		"waited": FormatWait(waited, lang),
		"reason": reason,
	})
}
