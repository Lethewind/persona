package inboxreconcile

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/turnerr"
)

const (
	deliveryBackoffBase  = 5 * time.Second
	deliveryBackoffMax   = 5 * time.Minute
	maxSessionRecoveries = 3
	maxTurnRetries       = 3
	maxLostSessions      = 8
)

// SweepAction is the outcome of evaluating a Looking inbox processing session during sweep.
type SweepAction struct{ kind uint8 }

const (
	sweepWait uint8 = iota + 1
	sweepSessionGone
	sweepNoDraft
	sweepRetryTurn
	sweepTurnFailed
)

// SweepWait keeps the item in Looking without settling or detaching its session.
func SweepWait() SweepAction { return SweepAction{kind: sweepWait} }

// SweepSessionGone detaches the permanently dead, deleted, or unsendable session and requeues work.
func SweepSessionGone() SweepAction { return SweepAction{kind: sweepSessionGone} }

// SweepNoDraft settles the turn as completed without a suggestion (or returns to waiting).
func SweepNoDraft() SweepAction { return SweepAction{kind: sweepNoDraft} }

// SweepRetryTurn retries a recoverable interrupted turn on the same processing session.
func SweepRetryTurn() SweepAction { return SweepAction{kind: sweepRetryTurn} }

// SweepTurnFailed settles a non-retryable model or runtime turn failure without retrying.
func SweepTurnFailed() SweepAction { return SweepAction{kind: sweepTurnFailed} }

// SweepReasonKey returns the i18n failure key for a non-wait, non-gone Looking sweep outcome.
func SweepReasonKey(action SweepAction) string {
	switch action.kind {
	case sweepRetryTurn:
		return "assistant-inbox_agent.turn_interrupted"
	case sweepTurnFailed:
		return "assistant-inbox_agent.turn_failed"
	case sweepNoDraft:
		return "assistant-inbox_agent.no_draft"
	default:
		return ""
	}
}

// UpstreamFailureReasonKey returns the localized inbox agent error key for a classified
// upstream failure class ("no_account", "overloaded", "rate_limit"), or "".
func UpstreamFailureReasonKey(upstreamClass string) string {
	switch upstreamClass {
	case turnerr.UpstreamNoAccount:
		return "assistant-inbox_agent.upstream_no_account"
	case turnerr.UpstreamOverloaded:
		return "assistant-inbox_agent.upstream_overloaded"
	case turnerr.UpstreamRateLimit:
		return "assistant-inbox_agent.upstream_rate_limit"
	default:
		return ""
	}
}

// SweepFailureReasonKey returns the localized failure key for a Looking sweep outcome,
// preferring specific upstream root-cause keys over generic turn_interrupted / turn_failed.
func SweepFailureReasonKey(action SweepAction, sess proto.Session) string {
	if action.kind == sweepRetryTurn || action.kind == sweepTurnFailed {
		if key := UpstreamFailureReasonKey(turnerr.ClassifySessionUpstreamError(sess)); key != "" {
			return key
		}
	}
	return SweepReasonKey(action)
}

// SessionUpstreamFailureReasonKey returns the localized inbox agent error key when sess's
// latest turn error is a classified upstream failure (503 no_account, 529 overloaded, 429 rate limit).
func SessionUpstreamFailureReasonKey(sess proto.Session) string {
	return UpstreamFailureReasonKey(turnerr.ClassifySessionUpstreamError(sess))
}

// SessionSendErrorGone resolves whether a DeviceSessionSend failure proves the target session
// is permanently gone, checking direct wire/deletion evidence before probing the session.
func SessionSendErrorGone(err error, deleted func() bool, probe func() (proto.Session, bool, bool)) bool {
	if err == nil {
		return false
	}
	if SessionSendGone(err) || (deleted != nil && deleted()) {
		return true
	}
	if !ShouldProbeSessionAfterSendError(err) || probe == nil {
		return false
	}
	sess, found, reachable := probe()
	return reachable && (!found || SessionUnsendable(sess))
}

func (a SweepAction) String() string {
	switch a.kind {
	case sweepWait:
		return "wait"
	case sweepSessionGone:
		return "session_gone"
	case sweepNoDraft:
		return "no_draft"
	case sweepRetryTurn:
		return "retry_turn"
	case sweepTurnFailed:
		return "turn_failed"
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

func isLocalModelPickKey(key string) bool {
	return key == "assistant-model_pick.err_unreadable" || key == "assistant-start.launcher_other_kind"
}

func isLocalModelPickError(err error) bool {
	var msg *i18n.Message
	if errors.As(err, &msg) && isLocalModelPickKey(msg.Key) {
		return true
	}
	var carrier interface{ Message() error }
	if errors.As(err, &carrier) && errors.As(carrier.Message(), &msg) && isLocalModelPickKey(msg.Key) {
		return true
	}
	return false
}

func isExplicitNonGoneCode(code string) bool {
	switch code {
	case proto.CodeLauncherIncompatible,
		assistantwire.CodeLauncherOtherKind,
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
	if isTransportOrOfflineError(err) || isLocalModelPickError(err) {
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
	if isTransportOrOfflineError(err) || isLocalModelPickError(err) {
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
	if err == nil || SessionSendGone(err) || isTransportOrOfflineError(err) || isLocalModelPickError(err) {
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

// TurnRetryDecision bounds automatic same-session retries of interrupted Looking turns.
// Retry #1 is immediate so transient interruptions recover in the same pass; retries #2..maxTurnRetries
// apply bounded exponential backoff via DeliveryBackoff; exceeding maxTurnRetries settles the item.
func TurnRetryDecision(attempts int, now time.Time) (nextAttempts int, retryAt *time.Time, allowed bool) {
	next := max(attempts, 0) + 1
	if next > maxTurnRetries {
		return next, nil, false
	}
	if next == 1 {
		return next, nil, true
	}
	at := now.Add(DeliveryBackoff(next - 1))
	return next, &at, true
}

// ClassifyLookingTurnError classifies a settled Looking processing session's turn error.
// Genuine idle turns with no error stay SweepNoDraft; recoverable runtime/transient interruptions
// return SweepRetryTurn; explicit user stops, permanent/quota/local-network errors, and unknown
// non-empty errors fail closed as SweepTurnFailed.
func ClassifyLookingTurnError(sess proto.Session) SweepAction {
	text := strings.TrimSpace(sess.TurnError)
	kind := strings.TrimSpace(sess.TurnErrorKind)
	code := strings.TrimSpace(sess.TurnErrorCode)
	if text == "" {
		if last := strings.TrimSpace(sess.LastText); assistantwire.CutOff(last) {
			text = last
		}
	}
	if text == "" && kind == "" && code == "" {
		return SweepNoDraft()
	}
	if proto.UnrecoverableTurnErrorCode(text) != "" || kind == proto.TurnErrorUnrecoverable ||
		kind == proto.TurnErrorUser || kind == proto.TurnErrorUsageLimit || assistantwire.UsageLimitText(text) ||
		sess.TurnErrorResumes || (sess.TurnErrorResetsAt != nil && !sess.TurnErrorResetsAt.IsZero()) ||
		code == proto.TurnErrorUpstreamInvalidArgument || isPermanentTurnErrorCode(code, text) ||
		safetyrefusal.Text(text) ||
		assistantwire.InlineMediaBudgetErrorText(text) || assistantwire.ImageLimitErrorText(text) || assistantwire.ContextTooLongErrorText(text) || assistantwire.ToolSearchRefused(text) {
		return SweepTurnFailed()
	}
	if code == proto.TurnErrorRuntimeStepDesync {
		if kind == proto.TurnErrorTransient && turnrecovery.DesyncWords(text) {
			return SweepRetryTurn()
		}
		return SweepTurnFailed()
	}
	if kind == "" || kind == proto.TurnErrorStopped {
		if isRecoverableWorkerInterrupt(text) {
			return SweepRetryTurn()
		}
		if kind == proto.TurnErrorStopped {
			return SweepTurnFailed()
		}
	}
	if kind == proto.TurnErrorNoOutput {
		return SweepRetryTurn()
	}
	if modelretry.Permanent(text) || modelretry.LocalNetworkFailure(text) {
		return SweepTurnFailed()
	}
	if kind == proto.TurnErrorTransient || isTransientTurnErrorCode(code) || modelretry.Temporary(text) {
		return SweepRetryTurn()
	}
	return SweepTurnFailed()
}

func isPermanentTurnErrorCode(code, text string) bool {
	switch code {
	case proto.TurnErrorNotLoggedIn,
		proto.TurnErrorAuthFailed,
		proto.TurnErrorModelFallbackUnavailable,
		proto.TurnErrorImagesTooLarge,
		proto.TurnErrorMediaBudgetExceeded,
		proto.TurnErrorContextTooLong,
		proto.TurnErrorToolSearchUnsupported,
		proto.TurnErrorCompactionSealed:
		return true
	case proto.TurnErrorModelRoute:
		return !modelretry.GatewayOrUpstreamFailure(text)
	default:
		return false
	}
}

func isTransientTurnErrorCode(code string) bool {
	switch code {
	case proto.TurnErrorRateLimited, proto.TurnErrorCapacityUnavailable, proto.TurnErrorUpstreamUnavailable:
		return true
	default:
		return false
	}
}

func isRecoverableWorkerInterrupt(text string) bool {
	if strings.EqualFold(text, "the Antigravity CLI signed in again") {
		return true
	}
	switch text {
	case "agy acp exited (0)", "agy acp exited (SIGTERM)", "agy acp exited (SIGKILL)":
		return true
	default:
		return false
	}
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
	return ClassifyLookingTurnError(sess)
}

// ReopenLookingEligible reports whether a grouped item's non-policy state allows escalateWithPolicy
// to wake its existing processing session (non-empty session and context, not externally routed or
// visibility-excluded, not a larkcli bot_handoff, and Last advanced past agentOf).
func ReopenLookingEligible(source, kind, sessionID, itemContext string, externallyRouted, visibilityExcluded bool, agentOf, itemLast string) bool {
	if sessionID == "" || itemContext == "" || externallyRouted || visibilityExcluded {
		return false
	}
	if source == "larkcli" && kind == "bot_handoff" {
		return false
	}
	return agentOf != itemLast
}

// ShouldReopenIntoLooking reports whether a reopened grouped inbox item with an existing processing
// session should transition immediately into HandlingLooking so escalateWithPolicy routes the new
// messages back to that session regardless of tier. Because setHandling(HandlingLooking) clears
// InterruptedByDisable, Last must strictly differ from agentOf so the item cannot stall clockless.
func ShouldReopenIntoLooking(twinDisabled, twinNever bool, source, kind, sessionID, itemContext string, externallyRouted, visibilityExcluded bool, agentOf, itemLast string) bool {
	return !twinDisabled && !twinNever && ReopenLookingEligible(source, kind, sessionID, itemContext, externallyRouted, visibilityExcluded, agentOf, itemLast)
}

// IsUnstartedLooking reports whether an open HandlingLooking item holds an existing processing
// session whose new round has not started yet (Last advanced past agentOf, no StartedAt clock, no
// queued wake, and no ready pending notes — e.g., a reopened item awaiting escalation). Requiring
// agentOf != itemLast ensures already-escalated or legacy running sessions without StartedAt keep
// their HandlingLooking state and concurrency slot. When policy or drift blocks escalation in
// handPass, startInboxAgents releases unstarted reopened items cleanly instead of wedging Looking.
func IsUnstartedLooking(open, looking bool, sessionID, agentOf, itemLast string, hasStartedAt, wake, hasReadyPending, savingRetry bool) bool {
	return open && looking && sessionID != "" && agentOf != itemLast && !hasStartedAt && !wake && !hasReadyPending && !savingRetry
}

// CompiledReplyPolicyPending reports whether a compiled reply_policy still needs gateReplyPolicyQueue
// to classify the item's current content version and policy revision (or complete required
// independent review) before startInboxAgents may release an unstarted reopened Looking item.
func CompiledReplyPolicyPending(applies, hasSnap bool, snapCV, currentCV, snapRev, policyRev, snapErr string, requireReview, snapReviewed bool) bool {
	if !applies {
		return false
	}
	if !hasSnap || snapCV != currentCV || snapRev != policyRev {
		return true
	}
	return requireReview && snapErr == "" && !snapReviewed
}

// QueuePolicyReleaseKey returns the i18n reason key when TwinNever, reply_policy, or non-policy
// reopen drift blocks a queued start or unstarted reopened Looking item, or "" when it may wait
// or proceed.
func QueuePolicyReleaseKey(twinNever, legacyBlocked, legacyPending, compiledPending, compiledAllowed, unstartedIneligible bool) string {
	if twinNever || legacyBlocked || unstartedIneligible {
		return "assistant-inbox_agent.never"
	}
	if !legacyPending && !compiledPending && !compiledAllowed {
		return "assistant-inbox_agent.reply_policy_blocked"
	}
	return ""
}

// FallbackEventTitle removes a redundant conversation-name prefix only when a real title remains.
func FallbackEventTitle(title, where string) string {
	title = strings.TrimSpace(title)
	if where == "" {
		return title
	}
	rest, ok := strings.CutPrefix(title, where+"：") // i18n-ignore: the connector's fallback title separator, matched as written
	if !ok {
		return title
	}
	if rest = strings.TrimSpace(rest); rest != "" {
		return rest
	}
	return title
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
	if !definite && err != nil {
		if key := UpstreamFailureReasonKey(turnerr.ClassifyUpstreamError("", "", err.Error())); key != "" {
			return nil, key
		}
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

// KeepToldSince drops the notes already carried at count carried, keeping only those queued since.
func KeepToldSince[T any](pending []T, curTold, carried int) []T {
	return pending[len(pending)-min(max(curTold-carried, 0), len(pending)):]
}

// ClearSupersededContinue strips superseded continuation notes from pending without mutating pending's
// backing array and clears in-memory turn-retry backoff. When forceBackoff is true, transport-failure
// backoff is cleared too; otherwise only deliveryFails == 0 backoff is cleared.
func ClearSupersededContinue[T any](pending []T, isContinue func(T) bool, deliveryFails int, deliveryAfter time.Time, forceBackoff bool) ([]T, int, time.Time) {
	if slices.ContainsFunc(pending, isContinue) {
		kept := make([]T, 0, len(pending))
		for _, n := range pending {
			if !isContinue(n) {
				kept = append(kept, n)
			}
		}
		pending = kept
	}
	if forceBackoff || deliveryFails == 0 {
		return pending, 0, time.Time{}
	}
	return pending, deliveryFails, deliveryAfter
}

// FindInMap returns the first value in m satisfying pred, or the zero value when none matches.
func FindInMap[K comparable, V any](m map[K]V, pred func(V) bool) (V, bool) {
	for _, v := range m {
		if pred(v) {
			return v, true
		}
	}
	var zero V
	return zero, false
}

// AnyInMap reports whether any value in m satisfies pred.
func AnyInMap[K comparable, V any](m map[K]V, pred func(V) bool) bool {
	_, ok := FindInMap(m, pred)
	return ok
}

// IndexSlicePtrs indexes pointers to copies of items by keyOf.
func IndexSlicePtrs[T any, K comparable](items []T, keyOf func(T) K) map[K]*T {
	out := make(map[K]*T, len(items))
	for _, item := range items {
		c := item
		out[keyOf(c)] = &c
	}
	return out
}

// CollectMapped applies fn to each element of items and appends results where ok is true.
func CollectMapped[T, U any](items []T, fn func(T) (U, bool)) []U {
	var out []U
	for _, item := range items {
		if u, ok := fn(item); ok {
			out = append(out, u)
		}
	}
	return out
}

// CollectFiltered maps only elements of items satisfying keep.
func CollectFiltered[T, U any](items []T, keep func(T) bool, fn func(T) U) []U {
	var out []U
	for _, item := range items {
		if keep(item) {
			out = append(out, fn(item))
		}
	}
	return out
}

// CollectMapEntries applies fn to each key/value pair in m and appends results where ok is true.
func CollectMapEntries[K comparable, V, U any](m map[K]V, fn func(K, V) (U, bool)) []U {
	out := make([]U, 0, len(m))
	for k, v := range m {
		if u, ok := fn(k, v); ok {
			out = append(out, u)
		}
	}
	return out
}

// SuggestedInboxTask builds a prompts.InboxTask snapshot for a non-cancelled task.
func SuggestedInboxTask(id, title string, done bool) prompts.InboxTask {
	state := "open"
	if done {
		state = "done"
	}
	return prompts.InboxTask{ID: id, Title: title, State: state}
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

// FormatProcessingPrompt adds the processing_turn write precondition and provenance wrapper to a
// hub-generated Inbox handling prompt.
func FormatProcessingPrompt(turn, text string, src *proto.MessageSource) string {
	if turn != "" {
		text += "\n\n[Persona Inbox processing turn: include processing_turn: \"" + turn +
			"\" in inbox_suggest or inbox_draft calls for this prompt. If superseded, end this turn.]"
	}
	return prompts.MessageSourceText(text, src)
}

// ShouldRejectSuggestForPendingNewMessages reports whether an inbox_suggest call from the item's
// own processing conversation must be rejected as stale because unseen NoteNewMessages is pending.
// Under active reply policy, reply and agent suggestions cannot publish against superseded context;
// conclusion(outcome="done") can never archive an item while newer messages are waiting unseen.
func ShouldRejectSuggestForPendingNewMessages(kind, outcome string, replyPolicyActive, hasPendingNewMessages bool) bool {
	if !hasPendingNewMessages {
		return false
	}
	if kind == "conclusion" && outcome == "done" {
		return true
	}
	return replyPolicyActive && (kind == "reply" || kind == "agent")
}

// FilterClosedPendingNotes retains only terminal closed notices on a committed closed item,
// dropping all work-bearing notes (ready or deferred). It returns the retained notes and whether
// any non-closed notes were dropped.
func FilterClosedPendingNotes[T any](pending []T, isClosed func(T) bool) (kept []T, dropped bool) {
	for _, n := range pending {
		if isClosed(n) {
			kept = append(kept, n)
		} else {
			dropped = true
		}
	}
	return kept, dropped
}

// ClosedAgentNeedsCleanup reports whether a committed closed item's agent holds stale pending notes
// or orphaned wake/debounce bookkeeping that deliverNotes should drain and persist without sending
// work. When pendingCount == 0 and handled is true (e.g., concurrent newer handling preserved across
// a superseded filing), cleanup leaves the newer handling's wake flag untouched.
func ClosedAgentNeedsCleanup(pendingCount int, hasNonClosed, handled, wake, wakeSlot, hasDeferredAt, hasDebounce bool) bool {
	if hasNonClosed {
		return true
	}
	dirtyBookkeeping := wake || wakeSlot || hasDeferredAt || hasDebounce
	if pendingCount > 0 {
		return dirtyBookkeeping
	}
	return !handled && dirtyBookkeeping
}

// DeliverPendingEligible reports whether an item with an established processing session should be
// passed to deliverNotes during deliverPending. Closed items enter when they need stale-state
// cleanup (ignoring backoff) or hold a ready closed notice; open items require ready pending notes,
// satisfied delivery backoff, and either an expired/disabled debounce or a non-new-messages note.
func DeliverPendingEligible(open bool, pendingCount int, hasReadyPending, hasNonClosed, hasReadyNonNewMsg, handled, wake, wakeSlot, hasDeferredAt, hasDebounce, deliveryReady, debounceReady bool) bool {
	if !open {
		if ClosedAgentNeedsCleanup(pendingCount, hasNonClosed, handled, wake, wakeSlot, hasDeferredAt, hasDebounce) {
			return true
		}
		return hasReadyPending && deliveryReady
	}
	return hasReadyPending && deliveryReady && (debounceReady || hasReadyNonNewMsg)
}
