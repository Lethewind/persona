package agentwait

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ReplyTurnOutcome maps a settled turn's error markers to the reply-wake outcome.
func ReplyTurnOutcome(turnErr, kind string) string {
	if turnErr != "" || kind != "" {
		return "interrupted"
	}
	return "replied"
}

// ReplyTurnOutcomeFunc adapts the manager's latest-error reader to a reply outcome callback.
func ReplyTurnOutcomeFunc(latest func(proto.Session) (string, string)) func(proto.Session) string {
	return func(sess proto.Session) string { return ReplyTurnOutcome(latest(sess)) }
}

// ReplyWakeTarget is the structured target snapshot persisted on an agent_send reply wake.
type ReplyWakeTarget struct {
	machineID string
	sessionID string
	label     string
	outcome   string
	sentAt    time.Time
	settledAt time.Time
}

// NewReplyWakeTarget constructs one immutable target snapshot.
func NewReplyWakeTarget(machine, session, label, outcome string, sentAt, settledAt time.Time) ReplyWakeTarget {
	return ReplyWakeTarget{machineID: machine, sessionID: session, label: label, outcome: outcome, sentAt: sentAt, settledAt: settledAt}
}

func (t ReplyWakeTarget) MachineID() string    { return t.machineID }
func (t ReplyWakeTarget) SessionID() string    { return t.sessionID }
func (t ReplyWakeTarget) Label() string        { return t.label }
func (t ReplyWakeTarget) Outcome() string      { return t.outcome }
func (t ReplyWakeTarget) SentAt() time.Time    { return t.sentAt }
func (t ReplyWakeTarget) SettledAt() time.Time { return t.settledAt }

type replyWakeTargetWire struct {
	MachineID string    `json:"machine_id"`
	SessionID string    `json:"session_id"`
	Label     string    `json:"label,omitempty"`
	Outcome   string    `json:"outcome,omitempty"`
	SentAt    time.Time `json:"sent_at,omitzero"`
	SettledAt time.Time `json:"settled_at,omitzero"`
}

func (t ReplyWakeTarget) MarshalJSON() ([]byte, error) {
	return json.Marshal(replyWakeTargetWire{MachineID: t.machineID, SessionID: t.sessionID, Label: t.label, Outcome: t.outcome, SentAt: t.sentAt, SettledAt: t.settledAt})
}

func (t *ReplyWakeTarget) UnmarshalJSON(raw []byte) error {
	var wire replyWakeTargetWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	*t = NewReplyWakeTarget(wire.MachineID, wire.SessionID, wire.Label, wire.Outcome, wire.SentAt, wire.SettledAt)
	return nil
}

func formatReplyWakeTarget(t ReplyWakeTarget) string {
	return fmt.Sprintf("%s (%s/%s): %s", textfmt.Clip(textfmt.OneLine(t.label), 80), t.machineID, t.sessionID, t.outcome)
}

// UnreadTargets filters a persisted reply batch using the same handled timestamps as live reads.
func (b *HandledBook) UnreadTargets(supervisor string, signalAt time.Time, targets []ReplyWakeTarget) []ReplyWakeTarget {
	unread := make([]ReplyWakeTarget, 0, len(targets))
	for _, t := range targets {
		if !b.TargetHandled(supervisor, t.machineID, t.sessionID, signalAt, t.sentAt, t.settledAt) {
			unread = append(unread, t)
		}
	}
	return unread
}

// NarrowReplyWakeTargets removes a read or handled target and renders the remaining unread batch.
func NarrowReplyWakeTargets(targets []ReplyWakeTarget, machine, session string, at time.Time, onlyNeedsYou bool) (detail string, incomplete bool, latestAt time.Time, sorted []ReplyWakeTarget, removed, drop bool) {
	remaining := make([]ReplyWakeTarget, 0, len(targets))
	for _, t := range targets {
		if t.machineID == machine && t.sessionID == session && (!onlyNeedsYou || t.outcome == "needs_you") &&
			(t.settledAt.IsZero() || !t.settledAt.After(at)) {
			removed = true
			continue
		}
		remaining = append(remaining, t)
	}
	if !removed {
		return "", false, time.Time{}, nil, false, false
	}
	if len(remaining) == 0 {
		return "", false, time.Time{}, nil, true, true
	}
	detail, incomplete, latestAt, sorted = FormatReplyWakeTargets(remaining)
	return detail, incomplete, latestAt, sorted, true, false
}

// MergeReplyWakeTargets keeps every unread target and lets the newest send win per session.
func MergeReplyWakeTargets(first, second []ReplyWakeTarget) []ReplyWakeTarget {
	byRef := make(map[[2]string]ReplyWakeTarget, len(first)+len(second))
	for _, targets := range [][]ReplyWakeTarget{first, second} {
		for _, t := range targets {
			key := [2]string{t.machineID, t.sessionID}
			if current, ok := byRef[key]; !ok || t.sentAt.After(current.sentAt) {
				byRef[key] = t
			}
		}
	}
	merged := make([]ReplyWakeTarget, 0, len(byRef))
	for _, target := range byRef {
		merged = append(merged, target)
	}
	_, _, _, sorted := FormatReplyWakeTargets(merged)
	return sorted
}

// FormatReplyWakeTargets sorts and renders a stable reply batch for delivery and revalidation.
func FormatReplyWakeTargets(targets []ReplyWakeTarget) (detail string, incomplete bool, at time.Time, sorted []ReplyWakeTarget) {
	sorted = slices.Clone(targets)
	slices.SortFunc(sorted, func(a, b ReplyWakeTarget) int {
		if d := cmp.Compare(formatReplyWakeTarget(a), formatReplyWakeTarget(b)); d != 0 {
			return d
		}
		if d := cmp.Compare(a.machineID, b.machineID); d != 0 {
			return d
		}
		return cmp.Compare(a.sessionID, b.sessionID)
	})
	details := make([]string, 0, len(sorted))
	for _, t := range sorted {
		if t.settledAt.After(at) {
			at = t.settledAt
		}
		incomplete = incomplete || t.outcome != "replied"
		details = append(details, formatReplyWakeTarget(t))
	}
	return strings.Join(details, "; "), incomplete, at, sorted
}
