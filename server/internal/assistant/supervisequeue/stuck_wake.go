package supervisequeue

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	StuckFailed         = "failed"
	StuckNotStarted     = "not_started"
	StuckStopped        = "stopped"
	StuckNoProgress     = "no_progress"
	StuckOverdue        = "overdue"
	StuckWatchMaxWait   = "watch_max_wait"
	StuckWatchUnchanged = "watch_unchanged"
)

// StuckTaskDetail describes the task state that prompted the original reminder.
func StuckTaskDetail(cause string, minutes int, startError, retrySummary string) string {
	switch cause {
	case StuckFailed:
		detail := "its Agent did not start: " + startError
		if retrySummary != "" {
			detail += "; " + retrySummary
		} else {
			detail += "; not a passing failure, so the hub did not retry it"
		}
		return detail + "; retry it (task_retry), move it, re-plan or cancel it"
	case StuckNotStarted:
		return fmt.Sprintf("handed out %d minutes ago and no Agent has started on it", minutes)
	case StuckStopped:
		return fmt.Sprintf("its Agents stopped %d minutes ago with nothing scheduled to wake them", minutes)
	case StuckOverdue:
		return fmt.Sprintf("it is %d minutes past its due time and still open; close it, dispatch help, or "+
			"explain the delay and update its deadline with todo_update", minutes)
	case StuckWatchMaxWait:
		return fmt.Sprintf("its command watch has waited %d minutes past the independent maximum wait; the external "+
			"job may be stuck; check it, repark with a longer bound, change the command or stop the watch", minutes)
	case StuckWatchUnchanged:
		return fmt.Sprintf("its watch reading has stayed unchanged for %d minutes; the external job may be stalled even "+
			"though it still reports running; check the job or stop the watch", minutes)
	}
	return fmt.Sprintf("its Agent is open but showed no progress (no reply, tool call or report) for %d minutes", minutes)
}

// WakePhase is the delivery evidence available for a supervisor's reminder.
type WakePhase struct{ code string }

func WakeQueued() WakePhase     { return WakePhase{"queued"} }
func WakeConfirming() WakePhase { return WakePhase{"pending_confirmation"} }
func WakeDelivered() WakePhase  { return WakePhase{"delivered"} }

func (p WakePhase) MarshalText() ([]byte, error) { return []byte(p.code), nil }

func (p *WakePhase) UnmarshalText(data []byte) error {
	switch string(data) {
	case WakeQueued().code:
		*p = WakeQueued()
	case WakeDelivered().code:
		*p = WakeDelivered()
	default:
		*p = WakeConfirming()
	}
	return nil
}

func (p WakePhase) Detail(lang i18n.Lang, age time.Duration, recipient, blocker, taskDetail string) string {
	key := "assistant-conversations.stuck_wake_confirming"
	switch p {
	case WakeQueued():
		key = "assistant-conversations.stuck_wake_queued"
	case WakeDelivered():
		key = "assistant-conversations.stuck_wake_delivered"
	}
	return i18n.T(lang, key, i18n.Args{
		"waited":     relaypriority.FormatWait(age, lang),
		"supervisor": recipient, "reason": blocker, "detail": taskDetail,
	})
}
