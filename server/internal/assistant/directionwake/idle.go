package directionwake

import (
	"encoding/json"
	"strings"
	"time"
)

// Direction idle notice (#33595 B) and the end-of-round receipt hint (#33595 A). Every rule here is
// pure: the assistant root gathers the facts from its stores, persists the dedup book and renders
// the signal; the same rules are table-tested with fabricated facts. The package performs no I/O.

// IdleHoursDefault is assistant.direction_idle_hours when the setting is unset.
const IdleHoursDefault = 3

// IdleHoursMax bounds the setting (a year), matching the other hour-based settings.
const IdleHoursMax = 24 * 365

// ReceiptHint is the one English sentence appended to a closing tool receipt when the direction has
// nothing that will wake it. It is model-facing tool result text, not a product locale string.
const ReceiptHint = "Nothing will wake this direction now: no running task, follow-up or watch. If work remains, dispatch it or leave a follow-up (schedule_followup) or watch that says what you wait for; if the direction is done, say so."

// IdleHoursOf resolves the configured threshold: nil uses the default of 3; a non-positive value
// turns the notice off (0). An out-of-range positive value is clamped to IdleHoursMax.
func IdleHoursOf(h *int) int {
	if h == nil {
		return IdleHoursDefault
	}
	switch {
	case *h <= 0:
		return 0
	case *h > IdleHoursMax:
		return IdleHoursMax
	default:
		return *h
	}
}

// IdleDue reports whether the idle stretch that began at lastTurnEnd has reached hours at now. The
// boundary is inclusive: exactly hours elapsed is due. A zero/unknown lastTurnEnd, a non-positive
// hours or a clock going backwards never fires (fail closed: the caller skips the notice).
func IdleDue(lastTurnEnd, now time.Time, hours int) bool {
	if hours <= 0 || lastTurnEnd.IsZero() || now.Before(lastTurnEnd) {
		return false
	}
	return !now.Before(lastTurnEnd.Add(time.Duration(hours) * time.Hour))
}

// IdleKey is the dedup key for one idle stretch: idle@<lead>@<lastTurnEnd> in UTC RFC3339Nano. A
// new turn moves lastTurnEnd, so the next stretch gets a new key and may notify once more.
func IdleKey(lead string, lastTurnEnd time.Time) string {
	return "idle@" + strings.TrimSpace(lead) + "@" + lastTurnEnd.UTC().Format(time.RFC3339Nano)
}

// FullyEmpty reports the state has no scheduled wake and no open or held owner decision. The
// narrower NothingScheduled deliberately excludes decisions (they are blockers rather than wakes);
// #33595's idle notice and receipt hint treat any pending decision as "not idle".
func (w State) FullyEmpty() bool {
	return w.NothingScheduled() && w.ownerAsks == 0 && len(w.heldAsks) == 0
}

// FollowupFromLeader reports whether a schedule task is sourced from leader. sessionID is the
// stored source conversation; originSessionIDs are the source conversations recorded on the
// task's runs. FreshEachRun starts a fresh conversation on every run while each run keeps the
// originating conversation as its origin, so matching only the current SessionID misses those
// follow-ups (#33595).
func FollowupFromLeader(sessionID string, originSessionIDs []string, leader string) bool {
	leader = strings.TrimSpace(leader)
	if leader == "" {
		return false
	}
	if strings.TrimSpace(sessionID) == leader {
		return true
	}
	for _, origin := range originSessionIDs {
		if strings.TrimSpace(origin) == leader {
			return true
		}
	}
	return false
}

// ReceiptApplies reports whether the closing tool named by name with the parsed arguments is one
// of the five receipt-hint triggers. task_review only for accepted/cancelled; agent_archive only
// for the close action. The root passes already-unmarshalled verdict/close facts to keep this
// package free of tool-argument parsing.
func ReceiptApplies(name, verdict string, close bool) bool {
	switch name {
	case "todo_complete", "cancel_followup", "supervision_finish":
		return true
	case "task_review":
		return verdict == "accepted" || verdict == "cancelled"
	case "agent_archive":
		return close
	default:
		return false
	}
}

// ReceiptAppliesArgs parses a tool call's JSON arguments and applies ReceiptApplies. It is the
// pure, table-tested argument boundary so the root defer needs no encoding/json import.
func ReceiptAppliesArgs(name string, args []byte) bool {
	var a struct {
		Verdict string `json:"verdict"`
		Close   bool   `json:"close"`
	}
	_ = json.Unmarshal(args, &a)
	return ReceiptApplies(name, a.Verdict, a.Close)
}

// AppendReceiptHint adds the hint once to a tool receipt. Plain-text receipts get a blank line
// plus the sentence; a JSON object receipt keeps valid JSON by carrying the sentence in a
// direction_idle_hint field (so supervision_finish's folded receipt still parses). Any other shape
// is treated as text.
func AppendReceiptHint(receipt, hint string) string {
	receipt = strings.TrimRight(receipt, " \t\r\n")
	if receipt == "" {
		return hint
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(receipt), &obj); err == nil && obj != nil {
		obj["direction_idle_hint"] = hint
		if b, err := json.Marshal(obj); err == nil {
			return string(b)
		}
	}
	return receipt + "\n\n" + hint
}
