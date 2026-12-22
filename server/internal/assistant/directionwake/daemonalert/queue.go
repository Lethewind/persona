package daemonalert

import (
	"strconv"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// EvaluateQueue applies the replacement and capacity rules to alert-only queue entries. Replacement wins even when
// the target already has limit alerts; a genuinely new key is refused once count reaches limit.
func EvaluateQueue(entries []assistantwire.DaemonAlertQueueEntry, source, key string, limit int, replace bool) assistantwire.DaemonAlertQueueDecision {
	if limit <= 0 {
		limit = QueueMost
	}
	d := assistantwire.DaemonAlertQueueDecision{ReplaceIndex: -1, Count: len(entries)}
	if replace {
		for _, e := range entries {
			if e.Source != source || e.Key != key || e.Tried || (e.Head && e.Draining) {
				continue
			}
			d.ReplaceIndex = e.Index
			break
		}
	}
	if d.ReplaceIndex < 0 && d.Count >= limit {
		d.Full = true
	}
	return d
}

// QueueFullMessage formats the RPC error message when an observed-event or daemon-alert queue reaches its cap.
func QueueFullMessage(method, from, to, countFrom string, targeted bool, limit int) string {
	targetLabel := "the main conversation"
	if targeted {
		targetLabel = "conversation " + to
	}
	who := from + " already has " + strconv.Itoa(limit) + " events waiting"
	if countFrom == "" {
		who = "at most " + strconv.Itoa(limit) + " daemon alerts may wait"
	}
	return method + ": " + who + " for " + targetLabel
}
