package agentwait

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// ShouldTrackReplyWake reports whether a delivered send still needs ordinary reply tracking.
func ShouldTrackReplyWake(exit bool, attachments int, obs *Result) bool {
	if attachments == 0 && exit {
		return false
	}
	return obs == nil || obs.State == "" || obs.State == "timeout" || obs.State == "unavailable"
}

// ReplySendIsOlder reports whether a late send must not replace a newer tracked send.
func ReplySendIsOlder(sentAt, trackedSentAt time.Time) bool { return sentAt.Before(trackedSentAt) }

// LegacyReplyWakeID removes the retired policy suffix from an agent_send_replies storage ID.
func LegacyReplyWakeID(id string) (string, bool) {
	if !strings.Contains(id, "|agent_send_replies@") {
		return id, false
	}
	for _, suffix := range []string{":deferred", ":none"} {
		if strings.HasSuffix(id, suffix) {
			return strings.TrimSuffix(id, suffix), true
		}
	}
	return id, false
}

// MigrateLegacyReplyWakeIDs rekeys retired suffix IDs in sorted order and merges each collision without losing its wake key.
func MigrateLegacyReplyWakeIDs[T any](pending map[string]T, access func(T) (id, key, policy string), merge func(legacy, canonical T) T) map[string]string {
	var legacyIDs []string
	for id, g := range pending {
		canonical, legacy := LegacyReplyWakeID(id)
		idOfG, _, policyOfG := access(g)
		if legacy && id != idOfG && canonical == idOfG && canonical+":"+policyOfG == id {
			legacyIDs = append(legacyIDs, id)
		}
	}
	slices.Sort(legacyIDs)
	legacyKeys := map[string]string{}
	for _, id := range legacyIDs {
		g := pending[id]
		canonical, _ := LegacyReplyWakeID(id)
		_, keyOfG, _ := access(g)
		legacyKeys[keyOfG] = keyOfG
		if current, exists := pending[canonical]; exists {
			pending[canonical] = merge(g, current)
		} else {
			pending[canonical] = g
		}
		delete(pending, id)
	}
	return legacyKeys
}

// ReplyWakeMode is the closed set of ordinary agent_send reply wake policies.
// Its zero value is immediate so existing callers and persisted signals keep their behavior.
type ReplyWakeMode struct{ name string }

var (
	ReplyWakeImmediate = ReplyWakeMode{}
	ReplyWakeDeferred  = ReplyWakeMode{name: "deferred"}
	ReplyWakeNone      = ReplyWakeMode{name: "none"}
)

// ParseReplyWakeMode decodes a supported mode without turning unknown values into a real policy.
func ParseReplyWakeMode(raw string) (ReplyWakeMode, bool) {
	switch raw {
	case "", "immediate":
		return ReplyWakeImmediate, true
	case "deferred":
		return ReplyWakeDeferred, true
	case "none":
		return ReplyWakeNone, true
	default:
		return ReplyWakeMode{name: "unknown"}, false
	}
}

func (m ReplyWakeMode) String() string {
	if m.name == "" {
		return "immediate"
	}
	return m.name
}

// IsZero lets encoding/json omit the immediate value on older wire shapes.
func (m ReplyWakeMode) IsZero() bool { return m.name == "" }

func (m ReplyWakeMode) MarshalJSON() ([]byte, error) { return json.Marshal(m.String()) }

func (m *ReplyWakeMode) UnmarshalJSON(raw []byte) error {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return err
	}
	parsed, _ := ParseReplyWakeMode(text)
	*m = parsed
	return nil
}

// ReplyWakePolicy is the validated per-send reply policy. Interval applies only to deferred mode.
type ReplyWakePolicy struct {
	mode     ReplyWakeMode
	interval time.Duration
}

// NewReplyWakePolicy constructs a policy and supplies the default deferred interval when needed.
func NewReplyWakePolicy(mode ReplyWakeMode, intervals ...time.Duration) ReplyWakePolicy {
	policy := ReplyWakePolicy{mode: mode}
	if len(intervals) > 0 {
		policy.interval = intervals[0]
	}
	if mode == ReplyWakeDeferred && policy.interval <= 0 {
		policy.interval = DefaultReplyWakeInterval
	}
	return policy
}

func (p ReplyWakePolicy) Mode() ReplyWakeMode     { return p.mode }
func (p ReplyWakePolicy) Interval() time.Duration { return p.interval }

const (
	DefaultReplyWakeInterval = 10 * time.Minute
	MaxReplyWakeInterval     = 6 * time.Hour
)

// ParseReplyWake validates the optional reply_wake object. Omitted and null both mean immediate.
func ParseReplyWake(raw json.RawMessage) (ReplyWakePolicy, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return NewReplyWakePolicy(ReplyWakeImmediate), nil
	}
	var in struct {
		Mode            string `json:"mode"`
		IntervalSeconds *int   `json:"interval_seconds"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return ReplyWakePolicy{}, fmt.Errorf("reply_wake: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return ReplyWakePolicy{}, fmt.Errorf("reply_wake must contain one object")
	}
	if in.Mode == "" {
		return ReplyWakePolicy{}, fmt.Errorf("reply_wake.mode must be immediate, deferred, or none")
	}
	mode, known := ParseReplyWakeMode(in.Mode)
	if !known {
		return ReplyWakePolicy{}, fmt.Errorf("reply_wake.mode must be immediate, deferred, or none")
	}
	if mode != ReplyWakeDeferred {
		if in.IntervalSeconds != nil {
			return ReplyWakePolicy{}, fmt.Errorf("reply_wake.interval_seconds requires deferred mode")
		}
		return NewReplyWakePolicy(mode), nil
	}
	if in.IntervalSeconds == nil {
		return NewReplyWakePolicy(mode), nil
	}
	seconds := *in.IntervalSeconds
	if seconds <= 0 || seconds > int(MaxReplyWakeInterval/time.Second) {
		return ReplyWakePolicy{}, fmt.Errorf("reply_wake.interval_seconds must be between 1 and %d", int(MaxReplyWakeInterval/time.Second))
	}
	return NewReplyWakePolicy(mode, time.Duration(seconds)*time.Second), nil
}

// ReplyWakeAction is the closed set of checkable outcomes for one completed reply batch.
type ReplyWakeAction struct{ name string }

var (
	ReplyWakeDelivered  = ReplyWakeAction{name: "delivered"}
	ReplyWakeHeld       = ReplyWakeAction{name: "held"}
	ReplyWakeSuppressed = ReplyWakeAction{name: "suppressed"}
)

func (a ReplyWakeAction) String() string { return a.name }

// ReplyWakeDecision explains when and why a completed reply batch may wake its supervisor.
type ReplyWakeDecision struct {
	action    ReplyWakeAction
	notBefore time.Time
	reason    string
}

func (d ReplyWakeDecision) Action() ReplyWakeAction { return d.action }
func (d ReplyWakeDecision) NotBefore() time.Time    { return d.notBefore }
func (d ReplyWakeDecision) Reason() string          { return d.reason }

// Trace formats a non-sensitive runtime diagnostic with its action and reason.
func (d ReplyWakeDecision) Trace(supervisor, todo string) string {
	if d.action.String() == "" {
		return ""
	}
	return fmt.Sprintf("supervisor=%s todo=%s %s: %s", supervisor, todo, d.action.String(), d.reason)
}

// LogReplyWakeDecision emits one non-sensitive decision trace when it exists.
func LogReplyWakeDecision(logf func(string, ...any), supervisor, todo string, decision ReplyWakeDecision) {
	if trace := decision.Trace(supervisor, todo); trace != "" {
		logf("agent_send reply wake: %s", trace)
	}
}

// LogReplyWakeTraces emits every collected decision without reply text or other sensitive content.
func LogReplyWakeTraces(logf func(string, ...any), traces []string) {
	for _, trace := range traces {
		logf("agent_send reply wake: %s", trace)
	}
}

// ReplyWakeWindow owns one supervisor/to-do/policy batch's fixed deferred deadline.
// Reset starts a new window after the old batch is delivered or retired.
type ReplyWakeWindow struct {
	policy ReplyWakePolicy
	due    time.Time
}

// NewReplyWakeWindow starts a policy with no anchored deadline.
func NewReplyWakeWindow(policy ReplyWakePolicy) ReplyWakeWindow {
	return ReplyWakeWindow{policy: policy}
}

// Policy returns the validated settings that started this window.
func (w *ReplyWakeWindow) Policy() ReplyWakePolicy { return w.policy }

// SetPolicy applies the next send's policy without moving an existing deadline.
func (w *ReplyWakeWindow) SetPolicy(policy ReplyWakePolicy) { w.policy = policy }

// RestoreReplyWakeWindow restores a live handover without changing its anchored deadline.
func RestoreReplyWakeWindow(policy ReplyWakePolicy, due time.Time) ReplyWakeWindow {
	w := NewReplyWakeWindow(policy)
	if policy.Mode() == ReplyWakeDeferred {
		w.due = due
	}
	return w
}

// Deadline is the anchored wake time, or zero before the first completed deferred batch.
func (w *ReplyWakeWindow) Deadline() time.Time { return w.due }

// Reset clears only the deadline; the per-send policy remains unchanged.
func (w *ReplyWakeWindow) Reset() { w.due = time.Time{} }

// ShouldRetireMergedReplyWake reports whether a merge may clean up the superseded batch.
// Same-policy merges and identical keys must never retract their own live batch.
func ShouldRetireMergedReplyWake(cur, next ReplyWakeMode, curKey, nextKey string) bool {
	return cur != next && curKey != "" && curKey != nextKey
}

// MergeReplyWakeTiming keeps the earliest delivery time and the interval that produced it.
// A zero deadline means immediate delivery and always wins over a deferred deadline.
func MergeReplyWakeTiming(curNotBefore time.Time, curInterval time.Duration, nextNotBefore time.Time, nextInterval time.Duration) (time.Time, time.Duration) {
	if curNotBefore.IsZero() || nextNotBefore.IsZero() {
		return time.Time{}, nextInterval
	}
	if curNotBefore.Before(nextNotBefore) {
		return curNotBefore, curInterval
	}
	return nextNotBefore, nextInterval
}

// Admit applies one policy to the settled and pending targets of a batch.
func (w *ReplyWakeWindow) Admit(pendingWakeKey string, total, settled int, newSettled, urgent bool) bool {
	if settled == 0 || !newSettled {
		return false
	}
	if urgent && w.policy.Mode() != ReplyWakeImmediate {
		return true
	}
	switch w.policy.Mode() {
	case ReplyWakeNone:
		return false
	case ReplyWakeDeferred:
		return pendingWakeKey != "" || !w.due.IsZero() || settled == total
	case ReplyWakeImmediate:
		return pendingWakeKey == "" && settled == total
	default:
		return false
	}
}

// Decide returns a diagnostic decision and anchors a deferred deadline only once.
func (w *ReplyWakeWindow) Decide(at time.Time, urgent ...bool) ReplyWakeDecision {
	if len(urgent) > 0 && urgent[0] {
		return ReplyWakeDecision{action: ReplyWakeDelivered, reason: "urgent outcome bypasses the ordinary reply wake policy"}
	}
	if at.IsZero() && w.policy.Mode() == ReplyWakeDeferred {
		return ReplyWakeDecision{action: ReplyWakeSuppressed, reason: "no settled reply can anchor a deferred deadline"}
	}
	switch w.policy.Mode() {
	case ReplyWakeNone:
		return ReplyWakeDecision{action: ReplyWakeSuppressed, reason: "none policy keeps the reply available to agent_read without a reply wake"}
	case ReplyWakeDeferred:
		if w.due.IsZero() {
			w.due = at.Add(w.policy.Interval())
		}
		decision := ReplyWakeDecision{notBefore: w.due, reason: "deferred policy uses the first completed batch's fixed deadline " + w.due.UTC().Format(time.RFC3339Nano)}
		if at.Before(w.due) {
			decision.action = ReplyWakeHeld
			decision.reason = "held: " + decision.reason
			return decision
		}
		decision.action = ReplyWakeDelivered
		decision.reason = "delivered at the fixed deadline: " + decision.reason
		return decision
	case ReplyWakeImmediate:
		return ReplyWakeDecision{action: ReplyWakeDelivered, reason: "immediate policy delivers the completed reply batch"}
	default:
		return ReplyWakeDecision{action: ReplyWakeSuppressed, reason: "unknown reply wake policy cannot schedule a wake"}
	}
}
