package supervisepure

import "encoding/json"

// SilentFinishClosingHint is appended to a successful visibility="silent"
// supervision_finish receipt as a compact rolling-upgrade fallback for runtimes
// that do not short-circuit the trailing generation after a silent finish.
// The closing sentence is folded with the silent round and never pushed.
const SilentFinishClosingHint = "Output one short closing sentence restating the summary in the same language, then stop (never empty; folded, not pushed)."

// PromotedSilentFinishMessage explains that a visibility="silent" request on an
// already-promoted supervision turn was downgraded to a non-error visible no-op so
// the turn stays visible without interrupting clean wrap-up.
const PromotedSilentFinishMessage = "This supervision turn is already visible to the owner (promoted by an earlier owner-facing action) and cannot be hidden. Kept visible (visibility=\"user\"); no error — end normally."

// FinishReceipt builds the persisted supervision_finish tool result. A silent
// disposition carries the closing-sentence hint; a user-visible disposition already
// expects a visible reply, so it stays the historical three-field receipt. Every value
// is a string so clients decoding the receipt into map[string]string keep working.
func FinishReceipt(visibility, summary, level string) (string, error) {
	receipt := map[string]string{
		"visibility": visibility,
		"summary":    summary,
		"level":      level,
	}
	if visibility == "silent" {
		receipt["hint"] = SilentFinishClosingHint
	}
	body, err := json.Marshal(receipt)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// PromotedSilentFinishReceipt returns a structured downgraded-to-visible receipt
// when visibility="silent" is called on a supervision turn already promoted to
// user-visible. It never emits visibility="silent" (preserving visibility
// monotonicity across transcript folding and every client) while avoiding a hard
// tool error that interrupts turn wrap-up.
func PromotedSilentFinishReceipt(summary string) (string, error) {
	body, err := json.Marshal(map[string]any{
		"ok":                   true,
		"noop":                 true,
		"downgraded":           true,
		"requested_visibility": "silent",
		"visibility":           "user",
		"level":                "user",
		"summary":              summary,
		"reason":               "already_visible",
		"message":              PromotedSilentFinishMessage,
	})
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// IsBackgroundProgressTool limits round tracking to tools that can make supervision progress.
func IsBackgroundProgressTool(name string) bool {
	switch name {
	case "task_review", "supervision_finish", "agent_send", "task_scope", "task_decided",
		"task_plan", "interaction_answer", "ask_escalate", "notify_user":
		return true
	}
	return false
}

// BackgroundToolProgress classifies an error-free tool result. FinishReceipt
// omits ok, and a successful tool call can still report a no-op.
func BackgroundToolProgress(name, result string) bool {
	if name != "supervision_finish" {
		return IsBackgroundProgressTool(name)
	}
	var receipt map[string]any
	if json.Unmarshal([]byte(result), &receipt) != nil {
		return false
	}
	if visibility := receipt["visibility"]; visibility != "silent" && visibility != "user" {
		return false
	}
	if ok, present := receipt["ok"]; present && ok != true {
		return false
	}
	for _, flag := range []string{"noop", "downgraded", "already_visible"} {
		if value, present := receipt[flag]; present && value != false {
			return false
		}
	}
	if value, present := receipt["reason"]; present {
		if reason, ok := value.(string); !ok || reason == "already_visible" {
			return false
		}
	}
	failure, present := receipt["error"]
	return !present || failure == ""
}
