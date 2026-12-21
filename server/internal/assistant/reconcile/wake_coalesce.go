package reconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
)

// WakeMeta describes one relay entry for persistent (target, reason) wake coalescing and safety checks.
type WakeMeta struct {
	tool, from, noticeOutcome, wakeReason                      string
	hasSignals, hasTrackedSignal                               bool
	tried, doubted, deliveryQueued, withdrawn                  bool
	owner, private, hasQuote, hasHandover, hasAnswers, hasCard bool
	continuation, hasTodoDelivery, hasChat, hasDue             bool
	ownClock                                                   bool
}

func NewWakeMeta(
	tool, from, noticeOutcome, wakeReason string,
	hasSignals, hasTrackedSignal, tried, doubted, deliveryQueued, withdrawn bool,
	owner, private, hasQuote, hasHandover, hasAnswers, hasCard, continuation, hasTodoDelivery, hasChat, hasDue bool,
) WakeMeta {
	return WakeMeta{
		tool: strings.TrimSpace(tool), from: strings.TrimSpace(from),
		noticeOutcome: strings.TrimSpace(noticeOutcome), wakeReason: strings.TrimSpace(wakeReason),
		hasSignals: hasSignals, hasTrackedSignal: hasTrackedSignal,
		tried: tried, doubted: doubted, deliveryQueued: deliveryQueued, withdrawn: withdrawn,
		owner: owner, private: private, hasQuote: hasQuote, hasHandover: hasHandover, hasAnswers: hasAnswers, hasCard: hasCard,
		continuation: continuation, hasTodoDelivery: hasTodoDelivery, hasChat: hasChat, hasDue: hasDue,
	}
}

// OnOwnClock with own set keeps m out of coalescing in both directions without making it unsafe to recover:
// something times m from its own QueuedAt (a supervision decision's supervisor-unreachable escalation), and merging
// it into an earlier entry, which keeps that entry's QueuedAt, would start its wait before it was queued.
func (m WakeMeta) OnOwnClock(own bool) WakeMeta { m.ownClock = own; return m }

func (m WakeMeta) protected() bool {
	return m.owner || m.private || m.hasQuote || m.hasHandover || m.hasAnswers || m.hasCard ||
		m.continuation || m.hasTodoDelivery || m.hasChat || m.hasTrackedSignal
}

// InDoubt reports whether the entry has already been tried, marked doubtful, or accepted for delivery.
func (m WakeMeta) InDoubt() bool { return m.tried || m.doubted || m.deliveryQueued }

func isWakeNotificationTool(tool string) bool {
	switch tool {
	case relaypriority.RelayAlertTool, "relay_alert", "task_end", "task_ended", "spawn_notice",
		"push_delivery_failed", "compact_audit", "promise_check", "deployment_failure", keptwatch.Tool:
		return true
	}
	return false
}

// WakeKey returns the canonical coalescing key, or ("", false) when m must never be coalesced.
// Unstructured supervise entries without Signals and without explicit WakeReason are never coalesced
// so distinct owner-present reminders cannot overwrite each other.
func WakeKey(m WakeMeta) (string, bool) {
	if m.ownClock || m.tried || m.doubted || m.deliveryQueued || m.withdrawn || m.hasDue || m.protected() {
		return "", false
	}
	if m.wakeReason != "" {
		return "wake:" + m.wakeReason, true
	}
	switch {
	case m.tool == "supervise" && m.hasSignals:
		return "supervise:signals", true
	case isWakeNotificationTool(m.tool):
		return m.tool + ":" + m.from, true
	case m.tool == "task_notice" && !m.hasSignals && m.noticeOutcome != "":
		return "notice:" + m.from + ":" + m.noticeOutcome, true
	}
	return "", false
}

// IsSafeAutoRecoverWake reports whether a queued manager item is a pure supervision/wake notice.
func IsSafeAutoRecoverWake(m WakeMeta) bool {
	if m.protected() {
		return false
	}
	return m.wakeReason != "" || m.tool == "supervise" ||
		(m.tool == "task_notice" && !m.hasSignals && m.noticeOutcome != "" && m.noticeOutcome != "needs") ||
		isWakeNotificationTool(m.tool)
}

// CoalesceWakeIndex scans queue for an existing untried entry matching incoming's canonical wake key,
// skipping index 0 when draining is true so an in-flight head is never mutated.
func CoalesceWakeIndex[M any](queue []M, incoming M, draining bool, metaOf func(M) WakeMeta) (int, string, bool) {
	wantKey, ok := WakeKey(metaOf(incoming))
	if !ok {
		return -1, "", false
	}
	start := 0
	if draining {
		start = 1
	}
	for i := start; i < len(queue); i++ {
		if gotKey, eligible := WakeKey(metaOf(queue[i])); eligible && gotKey == wantKey {
			return i, wantKey, true
		}
	}
	return -1, wantKey, false
}

// AdmitWakeIntoQueue coalesces incoming into an existing eligible untried entry (skipping index 0
// while draining) or appends incoming via appendItem so uncoalesced entries never collide on OnceID.
func AdmitWakeIntoQueue[M any](queue []M, incoming M, draining bool, metaOf func(M) WakeMeta, mergeInto func(cur, inc M) M, appendItem func(q []M, inc M) M) []M {
	if idx, _, ok := CoalesceWakeIndex(queue, incoming, draining, metaOf); ok {
		next := slices.Clone(queue)
		next[idx] = mergeInto(next[idx], incoming)
		return next
	}
	return append(slices.Clone(queue), appendItem(queue, incoming))
}

// CoalescedTiming preserves earliest QueuedAt/Depth/DecisionAt, Urgent = old || new, and latest At.
func CoalescedTiming(oldQueuedAt, newQueuedAt, oldAt, newAt, oldDecisionAt, newDecisionAt, now time.Time, oldDepth, newDepth int, oldUrgent, newUrgent bool) (time.Time, int, bool, time.Time, time.Time) {
	queuedAt, depth := oldQueuedAt, oldDepth
	if queuedAt.IsZero() || (!newQueuedAt.IsZero() && newQueuedAt.Before(queuedAt)) {
		queuedAt = newQueuedAt
		if depth == 0 {
			depth = newDepth
		}
	}
	urgent, decisionAt := oldUrgent || newUrgent, oldDecisionAt
	if urgent && !newDecisionAt.IsZero() && (decisionAt.IsZero() || newDecisionAt.Before(decisionAt)) {
		decisionAt = newDecisionAt
	}
	if urgent && decisionAt.IsZero() && newUrgent && !oldUrgent {
		decisionAt = now.UTC()
	}
	at := oldAt
	if !newAt.IsZero() && (at.IsZero() || newAt.After(at)) {
		at = newAt
	}
	return queuedAt, depth, urgent, decisionAt, at
}

// MergeRelayQueueSlice replays per-message additions, updates, and removals from (base -> target) onto fresh.
func MergeRelayQueueSlice[M any](base, target, fresh []M, cloneSlice func([]M) []M, keyOf func(M) string, equalSlice func([]M, []M) bool, equalItem func(M, M) bool, sameHeadContent func(M, M) bool) []M {
	if equalSlice(base, fresh) {
		return cloneSlice(target)
	}
	baseIdx, targetIdx := make(map[string]M, len(base)), make(map[string]M, len(target))
	for _, m := range base {
		baseIdx[keyOf(m)] = m
	}
	for _, m := range target {
		targetIdx[keyOf(m)] = m
	}
	out, seen := make([]M, 0, len(fresh)+len(target)), make(map[string]bool, len(fresh)+len(target))
	for _, fm := range fresh {
		k := keyOf(fm)
		bm, hadBase := baseIdx[k]
		tm, hasTarget := targetIdx[k]
		if hadBase && !hasTarget && sameHeadContent(bm, fm) {
			continue
		}
		seen[k] = true
		if hadBase && hasTarget && !equalItem(bm, tm) {
			out = append(out, tm)
		} else {
			out = append(out, fm)
		}
	}
	for _, tm := range target {
		if k := keyOf(tm); !seen[k] {
			if _, hadBase := baseIdx[k]; !hadBase {
				out, seen[k] = append(out, tm), true
			}
		}
	}
	return out
}

func MergeRelayQueueMapDelta[M any](base, target, fresh map[string][]M, cloneSlice func([]M) []M, equalSlice func([]M, []M) bool, mergeSlice func(string, []M, []M, []M) []M) map[string][]M {
	out := make(map[string][]M, len(fresh))
	for k, v := range fresh {
		out[k] = cloneSlice(v)
	}
	apply := func(k string, bq, tq []M) {
		if merged := mergeSlice(k, bq, tq, out[k]); len(merged) == 0 {
			delete(out, k)
		} else {
			out[k] = merged
		}
	}
	for k, bq := range base {
		if tq, ok := target[k]; !ok {
			if _, exists := out[k]; exists {
				apply(k, bq, nil)
			}
		} else if !equalSlice(bq, tq) {
			apply(k, bq, tq)
		}
	}
	for k, tq := range target {
		if _, existed := base[k]; !existed {
			apply(k, nil, tq)
		}
	}
	return out
}

func MergeMapDelta[V any](base, target, fresh map[string]V, cloneVal func(V) V, equalVal func(V, V) bool) map[string]V {
	if len(base) == 0 && len(target) == 0 && len(fresh) == 0 {
		return nil
	}
	out := maps.Clone(fresh)
	if out == nil {
		out = map[string]V{}
	}
	for k := range base {
		if _, ok := target[k]; !ok {
			delete(out, k)
		}
	}
	for k, tv := range target {
		if bv, existed := base[k]; !existed || !equalVal(bv, tv) {
			out[k] = cloneVal(tv)
		}
	}
	return out
}

func MarshalCanonicalJSON(v any) []byte { b, _ := json.Marshal(v); return b }
func SettingJSONEqual(a, b any) bool {
	return bytes.Equal(MarshalCanonicalJSON(a), MarshalCanonicalJSON(b))
}
func CloneViaJSON[T any](v T) T {
	var out T
	if raw, err := json.Marshal(v); err == nil && json.Unmarshal(raw, &out) == nil {
		return out
	}
	return v
}

// SettingCASStore is the minimal row-revision CAS persistence seam for JSONB setting documents.
type SettingCASStore interface {
	SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error)
	CompareSettingRevision(ctx context.Context, key string, expectedRev int64, value any) (int64, bool, error)
}

// RunSettingCAS runs up to maxAttempts compare-and-swap writes on key, calling onConflict(fresh) on each revision mismatch.
func RunSettingCAS[S any](
	ctx context.Context, cas SettingCASStore, key string, maxAttempts int, rev int64, initial S,
	onWriteErr func(error), onConflict func(S) (S, error), errConflict error,
) (S, int64, error) {
	cur := initial
	for range maxAttempts {
		newRev, saved, err := cas.CompareSettingRevision(ctx, key, rev, cur)
		if err != nil {
			if onWriteErr != nil {
				onWriteErr(err)
			}
			var zero S
			return zero, 0, err
		}
		if saved {
			return cur, newRev, nil
		}
		var fresh S
		freshRev, _, err := cas.SettingWithRevision(ctx, key, &fresh)
		if err != nil {
			var zero S
			return zero, 0, err
		}
		if cur, err = onConflict(fresh); err != nil {
			var zero S
			return zero, 0, err
		}
		rev = freshRev
	}
	var zero S
	return zero, 0, errConflict
}

func MergeFanoutDelta(base, target, fresh map[string]map[string]time.Time, equalTime func(time.Time, time.Time) bool) map[string]map[string]time.Time {
	if len(base) == 0 && len(target) == 0 && len(fresh) == 0 {
		return nil
	}
	out, keys := make(map[string]map[string]time.Time, len(fresh)), map[string]bool{}
	for k, v := range fresh {
		out[k] = maps.Clone(v)
	}
	for k := range base {
		keys[k] = true
	}
	for k := range target {
		keys[k] = true
	}
	for k := range keys {
		if merged := MergeMapDelta(base[k], target[k], out[k], func(v time.Time) time.Time { return v }, equalTime); len(merged) == 0 {
			delete(out, k)
		} else {
			out[k] = merged
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
