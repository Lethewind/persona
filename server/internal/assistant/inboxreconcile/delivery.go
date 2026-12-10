package inboxreconcile

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	deliveryBackoffBase  = 5 * time.Second
	deliveryBackoffMax   = 5 * time.Minute
	maxSessionRecoveries = 3
	maxLostSessions      = 8
)

// SweepAction is the outcome of evaluating a Looking inbox processing session during sweep.
type SweepAction struct{ kind uint8 }

const (
	sweepWait uint8 = iota + 1
	sweepSessionGone
	sweepNoDraft
)

// SweepWait keeps the item in Looking without settling or detaching its session.
func SweepWait() SweepAction { return SweepAction{kind: sweepWait} }

// SweepSessionGone detaches the permanently dead, deleted, or unsendable session and requeues work.
func SweepSessionGone() SweepAction { return SweepAction{kind: sweepSessionGone} }

// SweepNoDraft settles the turn as completed without a suggestion (or returns to waiting).
func SweepNoDraft() SweepAction { return SweepAction{kind: sweepNoDraft} }

func (a SweepAction) String() string {
	switch a.kind {
	case sweepWait:
		return "wait"
	case sweepSessionGone:
		return "session_gone"
	case sweepNoDraft:
		return "no_draft"
	default:
		return "invalid"
	}
}

type wireError interface {
	WireError() (string, json.RawMessage)
}

type errorData struct {
	Code             string `json:"code"`
	Reason           string `json:"reason"`
	ConfirmedMissing *bool  `json:"confirmed_missing"`
	Retryable        *bool  `json:"retryable"`
}

func extractWireError(err error) (code string, raw json.RawMessage, msg string, ok bool) {
	var re *rpc.Error
	if errors.As(err, &re) {
		return strings.ToLower(strings.TrimSpace(re.Code)), re.Data, re.Message, true
	}
	var we wireError
	if errors.As(err, &we) {
		c, d := we.WireError()
		return strings.ToLower(strings.TrimSpace(c)), d, err.Error(), true
	}
	return "", nil, "", false
}

func parseErrorData(raw json.RawMessage) (errorData, bool) {
	if len(raw) == 0 {
		return errorData{}, false
	}
	var d errorData
	if json.Unmarshal(raw, &d) != nil {
		return errorData{}, false
	}
	d.Code = strings.ToLower(strings.TrimSpace(d.Code))
	d.Reason = strings.ToLower(strings.TrimSpace(d.Reason))
	return d, true
}

func isTransportOrOfflineError(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, apierr.ErrOffline) ||
		errors.Is(err, apierr.ErrReconnecting) ||
		errors.Is(err, rpc.ErrClosed) ||
		errors.Is(err, rpc.ErrDropped) ||
		errors.Is(err, rpc.ErrSuspended) ||
		errors.Is(err, assistantwire.ErrNoDevice) ||
		errors.Is(err, assistantwire.ErrStaleSnapshot)
}

func isExplicitNonGoneCode(code string) bool {
	switch code {
	case proto.CodeLauncherIncompatible,
		"runtime_away",
		assistantwire.CodeMachineOffline,
		assistantwire.CodeNodeClosed,
		"node_reconnecting",
		"node_restarting",
		assistantwire.CodeNoDevice,
		assistantwire.CodeStaleSnapshot,
		"handover",
		"busy",
		"conversation_busy",
		"adapter_busy",
		"compacting",
		"conversation_compacting",
		"timeout",
		"deadline_exceeded",
		"unavailable",
		"canceled":
		return true
	}
	return false
}

// SessionSendGone reports whether a DeviceSessionSend error proves the target session is permanently gone,
// deleted, or unreadable and cannot accept future sends. Transient failures, retryable refusals, missing
// transcripts without confirmed deletion, and unrelated refusals (such as launcher_incompatible, runtime_away,
// machine_offline, timeout, unavailable, canceled, or structured non-gone wire errors) return false.
func SessionSendGone(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, db.ErrConversationDeleted) {
		return true
	}
	if isTransportOrOfflineError(err) {
		return false
	}
	if code, raw, msg, ok := extractWireError(err); ok {
		if isExplicitNonGoneCode(code) {
			return false
		}
		data, hasData := parseErrorData(raw)
		if hasData {
			if (data.Retryable != nil && *data.Retryable) ||
				data.Reason == proto.NotFoundNoTranscript ||
				isExplicitNonGoneCode(data.Code) ||
				(data.ConfirmedMissing != nil && !*data.ConfirmedMissing) {
				return false
			}
			if (data.ConfirmedMissing != nil && *data.ConfirmedMissing) ||
				isSessionGoneCode(data.Code) ||
				isSessionGoneReason(data.Reason) {
				return true
			}
		}
		if isSessionGoneCode(code) {
			if code == proto.CodeNotFound && hasData && data.Reason != "" {
				return false
			}
			return true
		}
		if code == "" {
			return hasSessionGoneToken(msg)
		}
		return false
	}
	return hasSessionGoneToken(err.Error())
}

// SessionInfoConfirmedMissing reports whether a direct session.info probe authoritatively proves the target
// session is missing, deleted, or permanently unreadable. Absent data, retryable refusals, no_transcript,
// runtime_away, local-hold not_found without confirmation, and transport errors return false (fail closed).
func SessionInfoConfirmedMissing(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, db.ErrConversationDeleted) {
		return true
	}
	if isTransportOrOfflineError(err) {
		return false
	}
	code, raw, _, ok := extractWireError(err)
	if !ok || isExplicitNonGoneCode(code) {
		return false
	}
	data, hasData := parseErrorData(raw)
	if hasData && ((data.Retryable != nil && *data.Retryable) ||
		data.Reason == proto.NotFoundNoTranscript ||
		(data.ConfirmedMissing != nil && !*data.ConfirmedMissing)) {
		return false
	}
	if code == "conversation_deleted" || code == proto.NotFoundSessionUnreadable {
		return true
	}
	if code != proto.CodeNotFound || !hasData {
		return false
	}
	return (data.ConfirmedMissing != nil && *data.ConfirmedMissing) ||
		data.Reason == proto.NotFoundUnknownSession ||
		data.Reason == proto.NotFoundSessionUnreadable
}

// ShouldProbeSessionAfterSendError reports whether deliverNotes may follow up an ambiguous
// DeviceSessionSend failure with inboxAgentSession to discover a missing or read-only session.
// Explicit transient/offline/busy/away/incompatible refusals and already-classified gone errors
// return false so a local cache miss never overrides an explicit non-gone send rejection.
func ShouldProbeSessionAfterSendError(err error) bool {
	if err == nil || SessionSendGone(err) || isTransportOrOfflineError(err) {
		return false
	}
	if code, raw, _, ok := extractWireError(err); ok {
		if data, hasData := parseErrorData(raw); hasData {
			if (data.Retryable != nil && *data.Retryable) ||
				data.Reason == proto.NotFoundNoTranscript ||
				isExplicitNonGoneCode(data.Code) {
				return false
			}
		}
		if code == proto.CodeNotFound || isExplicitNonGoneCode(code) {
			return false
		}
	}
	return true
}

// SessionRecoveryDecision bounds repeated dead-session detaches for one inbox item.
// Recovery #1 requeues immediately so genuine dead sessions recover without delay;
// recoveries #2..maxSessionRecoveries requeue with bounded exponential backoff;
// exceeding maxSessionRecoveries refuses further automatic requeues so the caller fails handling.
func SessionRecoveryDecision(attempts int, now time.Time) (nextAttempts int, retryAt *time.Time, allowed bool) {
	next := max(attempts, 0) + 1
	if next > maxSessionRecoveries {
		return next, nil, false
	}
	if next == 1 {
		return next, nil, true
	}
	at := now.Add(DeliveryBackoff(next - 1))
	return next, &at, true
}

// AppendLostSession records sid in lost without duplicates and retains at most the newest maxLostSessions entries.
func AppendLostSession(lost []string, sid string) []string {
	if sid == "" {
		return TrimLostSessions(lost)
	}
	out := make([]string, 0, len(lost)+1)
	for _, id := range lost {
		if id != "" && id != sid {
			out = append(out, id)
		}
	}
	out = append(out, sid)
	return TrimLostSessions(out)
}

// TrimLostSessions bounds a persisted lost-session slice to the newest maxLostSessions entries.
func TrimLostSessions(lost []string) []string {
	if len(lost) <= maxLostSessions {
		return lost
	}
	return append([]string(nil), lost[len(lost)-maxLostSessions:]...)
}

func isSessionGoneCode(code string) bool {
	switch code {
	case proto.CodeNotFound, "conversation_deleted", "session_gone", "session_not_found", proto.NotFoundSessionUnreadable:
		return true
	}
	return false
}

func isSessionGoneReason(reason string) bool {
	switch reason {
	case proto.NotFoundSessionUnreadable, proto.NotFoundUnknownSession, "session_gone", "session_not_found", "conversation_deleted":
		return true
	}
	return false
}

func hasSessionGoneToken(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "conversation_deleted") ||
		strings.Contains(lower, "session_gone") ||
		strings.Contains(lower, "session_not_found") ||
		strings.Contains(lower, proto.NotFoundSessionUnreadable)
}

// SessionUnsendable reports whether a session returned by the node is permanently unable to accept sends:
// either marked deleted, or explicitly read-only with a non-empty reason (Read && !Send && ReadOnlyReason != "").
// Partial capability structs (such as SupervisionPolicy-only stubs with Read == false) return false.
func SessionUnsendable(sess proto.Session) bool {
	if sess.IsDeleted() {
		return true
	}
	return sess.Capabilities != nil && sess.Capabilities.Read && !sess.Capabilities.Send && strings.TrimSpace(sess.ReadOnlyReason) != ""
}

// DeliveryBackoff returns the bounded exponential backoff after consecutive non-gone note delivery failures.
func DeliveryBackoff(failures int) time.Duration {
	if failures <= 0 {
		return 0
	}
	d := deliveryBackoffBase
	for i := 1; i < failures && d < deliveryBackoffMax; i++ {
		d *= 2
	}
	if d > deliveryBackoffMax {
		return deliveryBackoffMax
	}
	return d
}

// DeliveryReady reports whether a note delivery attempt is due at now (zero nextAttemptAt is always due).
func DeliveryReady(now, nextAttemptAt time.Time) bool {
	return nextAttemptAt.IsZero() || !now.Before(nextAttemptAt)
}

// EvaluateLookingSweep decides how sweepInboxAgents should handle a Looking processing session.
// Dead, missing, or unsendable sessions on a reachable node always detach and requeue even when
// wake or pending notes remain, because those notes can never be delivered to a dead session.
// When the session is reachable and sendable, undelivered wakes/notes or any unsettled session
// activity keeps the item in Looking instead of falsely failing with no_draft.
func EvaluateLookingSweep(wake, hasReadyPending bool, sess proto.Session, found, reachable bool) SweepAction {
	if !reachable {
		return SweepWait()
	}
	if !found || SessionUnsendable(sess) {
		return SweepSessionGone()
	}
	if wake || hasReadyPending {
		return SweepWait()
	}
	if sess.Status == proto.StatusWorking || sess.Status == proto.StatusBlocked || sess.Status == proto.StatusUnknown ||
		sess.Starting || sess.State == proto.StateWorking || sess.State == proto.StateNeedsYou ||
		sess.State == proto.StateUnknown || sess.PendingInteractions > 0 || sess.BackgroundWorking || len(sess.Queued) > 0 {
		return SweepWait()
	}
	return SweepNoDraft()
}

// AgentTimeout returns the configured Inbox agent turn timeout, defaulting to 15 minutes.
func AgentTimeout(timeoutMinutes int) time.Duration {
	if timeoutMinutes <= 0 {
		return 15 * time.Minute
	}
	return time.Duration(timeoutMinutes) * time.Minute
}

// AgentMaxAge returns the configured Inbox agent escalation max age, defaulting to 24 hours.
func AgentMaxAge(maxAgeHours int) time.Duration {
	if maxAgeHours <= 0 {
		return 24 * time.Hour
	}
	return time.Duration(maxAgeHours) * time.Hour
}

// DefiniteStartError reports whether a start refusal proves nothing began on the node and retrying cannot help.
func DefiniteStartError(err error, sentinels ...error) bool {
	if err == nil {
		return false
	}
	for _, s := range sentinels {
		if s != nil && errors.Is(err, s) {
			return true
		}
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case proto.CodeNoMachine, proto.CodeMachinePending, proto.CodeClaudeMissing,
			proto.CodeLauncherMissing, proto.CodeLauncherIncompatible, proto.CodeNodeOutdated:
			return true
		}
	}
	return false
}

// IsLauncherIncompatibleError reports whether err is a launcher-incompatibility refusal.
func IsLauncherIncompatibleError(err, sentinel error) bool {
	if err == nil {
		return false
	}
	if sentinel != nil && errors.Is(err, sentinel) {
		return true
	}
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == proto.CodeLauncherIncompatible
}

// AgentStopDisplayTime keeps stop chain display timestamps nondecreasing across node clock skew.
func AgentStopDisplayTime(sessUpdatedAt, lastChainAt, now time.Time) time.Time {
	at := now.UTC()
	if sessUpdatedAt.After(at) {
		at = sessUpdatedAt.UTC()
	}
	if !lastChainAt.IsZero() && lastChainAt.After(at) {
		at = lastChainAt.UTC()
	}
	return at
}

// AgentStopState evaluates whether a linked child Agent session has settled and returns its failure flag and detail.
func AgentStopState(sess proto.Session, turnError string, queuedRelay int, bgRunning bool) (settled, failed bool, detail string) {
	if sess.Status == proto.StatusWorking || sess.Status == proto.StatusBlocked || sess.Starting ||
		sess.State == proto.StateNeedsYou || sess.PendingInteractions > 0 {
		return false, false, ""
	}
	failed = strings.TrimSpace(turnError) != ""
	if !failed && (queuedRelay > 0 || len(sess.Queued) > 0 || bgRunning) {
		return false, false, ""
	}
	detail = sess.LastText
	if failed {
		detail = turnError
	}
	return true, failed, textfmt.Clip(textfmt.OneLine(detail), 300)
}

// StartFailureDecision chooses between requeuing with backoff (returning a non-nil retryAt) and failing with an i18n key.
func StartFailureDecision(err error, attempts, maxAttempts int, backoffs []time.Duration, now time.Time, canRetry bool, launcherIncompat error, definiteSentinels ...error) (retryAt *time.Time, errKey string) {
	definite := DefiniteStartError(err, append(definiteSentinels, launcherIncompat)...)
	if !definite && canRetry && attempts < maxAttempts && len(backoffs) > 0 {
		i := min(max(attempts-1, 0), len(backoffs)-1)
		at := now.Add(backoffs[i])
		return &at, ""
	}
	if IsLauncherIncompatibleError(err, launcherIncompat) {
		return nil, "assistant-inbox_agent.launcher_incompatible"
	}
	if !definite && canRetry {
		return nil, "assistant-inbox_agent.start_gave_up"
	}
	return nil, "assistant-inbox_agent.start_failed"
}

// FormatChainLine renders one chain entry for an inbox processing conversation's prompt in loc.
func FormatChainLine(at time.Time, text, detail string, loc *time.Location) string {
	line := at.In(loc).Format("01-02 15:04") + " " + text
	if detail != "" && !strings.Contains(text, detail) {
		line += "（" + textfmt.Clip(textfmt.OneLine(detail), 200) + "）" // i18n-ignore: prompt line (prompts/inbox/agent.md)
	}
	return line
}

// QueueNote appends note to pending, keeping 20 places for ordinary notes plus one for a recent retry instruction.
func QueueNote[T any](pending []T, note T, isRetry func(T) bool) []T {
	pending = append(pending, note)
	if len(pending) > 20 {
		start := len(pending) - 20
		if slices.ContainsFunc(pending[start-1:], isRetry) {
			start--
		}
		pending = pending[start:]
	}
	return pending
}

// FilterReadyNotes returns a fresh slice containing only notes that are not deferred.
func FilterReadyNotes[T any](pending []T, isDeferred func(T) bool) []T {
	out := make([]T, 0, len(pending))
	for _, n := range pending {
		if !isDeferred(n) {
			out = append(out, n)
		}
	}
	return out
}

// DropNotes filters pending in place, invoking onDrop for each dropped element.
func DropNotes[T any](pending []T, keep func(T) bool, onDrop func(T)) []T {
	kept := pending[:0]
	for _, n := range pending {
		if keep(n) {
			kept = append(kept, n)
		} else if onDrop != nil {
			onDrop(n)
		}
	}
	return kept
}

// AgentStopDuplicate inspects chain entries for a linked child session to determine whether it is linked
// and whether a stop for updatedAt was already recorded after the latest agent assignment (or predates a
// continued assignment's TurnAt floor).
func AgentStopDuplicate[T any](chain []T, match func(T) bool, agentTurnAt func(T) (*time.Time, bool), stopTurnAt func(T) (*time.Time, bool), updatedAt time.Time) (linked, duplicate bool) {
	agentAt, stoppedAt := -1, -1
	var agentFloor, stopTurn *time.Time
	for i, e := range chain {
		if !match(e) {
			continue
		}
		if floor, ok := agentTurnAt(e); ok {
			agentAt, agentFloor = i, floor
		} else if t, ok := stopTurnAt(e); ok {
			stoppedAt, stopTurn = i, t
		}
	}
	if agentAt < 0 {
		return false, false
	}
	if stoppedAt > agentAt && stopTurn != nil && !updatedAt.After(*stopTurn) {
		return true, true
	}
	if agentAt > stoppedAt && agentFloor != nil && !updatedAt.After(*agentFloor) {
		return true, true
	}
	return true, false
}

// LatestMatching returns the last element of items matching pred, if any.
func LatestMatching[T any](items []T, pred func(T) bool) (T, bool) {
	for i := len(items) - 1; i >= 0; i-- {
		if pred(items[i]) {
			return items[i], true
		}
	}
	var zero T
	return zero, false
}

// MapKeySet collects unique keys produced by keyOf across a map's values.
func MapKeySet[K comparable, V any](m map[K]V, keyOf func(V) string) map[string]bool {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]bool, len(m))
	for _, v := range m {
		if k := keyOf(v); k != "" {
			out[k] = true
		}
	}
	return out
}
