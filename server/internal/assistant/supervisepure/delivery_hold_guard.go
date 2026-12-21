package supervisepure

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/textfmt"
)

var staleHoldEscapePrefixes = []string{
	"stale marker:",
	"stale hold:",
	"false positive:",
	"hold resolved:",
	"marker resolved:",
	"标记已过期：", // i18n-ignore: explicit supervisor stale-marker escape prefixes
	"标记已过期:", // i18n-ignore: explicit supervisor stale-marker escape prefixes
	"误报：",    // i18n-ignore: explicit supervisor stale-marker escape prefixes
	"误报:",    // i18n-ignore: explicit supervisor stale-marker escape prefixes
	"挂起已解除：", // i18n-ignore: explicit supervisor stale-marker escape prefixes
	"挂起已解除:", // i18n-ignore: explicit supervisor stale-marker escape prefixes
	"待批已失效：", // i18n-ignore: explicit supervisor stale-marker escape prefixes
	"待批已失效:", // i18n-ignore: explicit supervisor stale-marker escape prefixes
	"古い印：",   // i18n-ignore: explicit supervisor stale-marker escape prefixes
	"誤検知：",   // i18n-ignore: explicit supervisor stale-marker escape prefixes
}

// HasStaleHoldEscape reports whether note or reason explicitly documents a confirmed stale marker or false-positive
// delivery hold with a non-empty explanation after the prefix. Casual prose never bypasses the hold guard.
func HasStaleHoldEscape(note, reason string) bool {
	for _, block := range []string{note, reason} {
		for _, raw := range strings.Split(block, "\n") {
			line := strings.TrimLeft(strings.TrimSpace(raw), "-*• ")
			lower := strings.ToLower(line)
			for _, prefix := range staleHoldEscapePrefixes {
				if strings.HasPrefix(lower, prefix) {
					if strings.TrimSpace(line[len(prefix):]) != "" {
						return true
					}
				}
			}
		}
	}
	return false
}

// DeliveryHoldAcceptError refuses accepting task todoID while a live supervisor-level delivery hold still stands
// (#32651), mirroring OwnerWaitError (#4144). Closing the task would bury the unreviewed owner hold without opening
// a needs_user decision, parking the wait, or sending the work on.
func DeliveryHoldAcceptError(todoID string, held bool, effectiveUnblock, gate string, supervisorTold bool, note, reason string) error {
	return DeliveryHoldAcceptErrorFor(todoID, held, effectiveUnblock, gate, supervisorTold, false, note, reason)
}

// LeaderDeliveryHoldAcceptError is DeliveryHoldAcceptError for a task leader reviewing its direct worker, whose
// supported recovery actions are needs_user, rework, or an explicit stale-marker escape.
func LeaderDeliveryHoldAcceptError(todoID string, held bool, effectiveUnblock, gate string, supervisorTold bool, note, reason string) error {
	return DeliveryHoldAcceptErrorFor(todoID, held, effectiveUnblock, gate, supervisorTold, true, note, reason)
}

// DeliveryHoldAcceptErrorFor evaluates the live supervisor delivery-hold acceptance guard for either a conversation
// supervisor (leader=false) or a task leader reviewing a direct worker (leader=true).
func DeliveryHoldAcceptErrorFor(todoID string, held bool, effectiveUnblock, gate string, supervisorTold, leader bool, note, reason string) error {
	if !held || effectiveUnblock != "supervisor" {
		return nil
	}
	if HasStaleHoldEscape(note, reason) {
		return nil
	}
	state := "an unreviewed supervisor delivery hold"
	if supervisorTold {
		state = "a live delivery hold already signaled to its supervisor (delivery_hold)"
	}
	why := ""
	if g := strings.TrimSpace(textfmt.OneLine(gate)); g != "" {
		why = fmt.Sprintf(" (%q)", textfmt.Clip(g, 200))
	}
	if leader {
		return fmt.Errorf("task %s still carries %s%s: accepting it would close the task and drop that pending decision. "+
			"Review it needs_user to escalate the decision and exact file path to your supervisor, or send the work back (rework). "+
			"Only if the hold or file marker is confirmed stale or a false positive, explain why in note with `stale marker: <reason>`",
			todoID, state, why)
	}
	return fmt.Errorf("task %s still carries %s%s: accepting it would close the task and drop that pending decision. "+
		"Review it needs_user with the decision and exact file path (why_owner, reason, recommend, options, cost_of_waiting), "+
		"park the wait (parked), send the work on (rework), or request owner verification (accepted with user_check=true). "+
		"Only if the hold or file marker is confirmed stale or a false positive, explain why in note with `stale marker: <reason>`",
		todoID, state, why)
}
