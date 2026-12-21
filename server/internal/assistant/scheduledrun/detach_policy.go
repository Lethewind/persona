// Detached background policy decides scheduled-conclusion relay exceptions and monotonic cross-device seen watermarks
// when assistant.main_background_to_notifications is enabled.
package scheduledrun

import (
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// MainBackgroundToNotificationsKey is the opt-in manager setting key (default false) that routes eligible routine
// background rounds and verified routine scheduled-task conclusions out of Main Chat.
const MainBackgroundToNotificationsKey = "assistant.main_background_to_notifications"

// SettingCatalogEntry returns the manager settings catalog entry for MainBackgroundToNotificationsKey.
func SettingCatalogEntry() assistantwire.Setting {
	return assistantwire.Setting{
		Title: "Keep routine updates in Scheduled tasks",
		About: "off (the default): routine background rounds stay on the main chat timeline (folded when enabled) and " +
			"scheduled-task conclusions follow the existing relay setting. on: eligible non-owner background rounds " +
			"(patrols, scheduled tasks, titled scheduled follow-ups, routine conversation relays, quiet supervision, " +
			"informational extension events, and completed task notices) move out of the main chat timeline into " +
			"Background activity and Scheduled tasks with a cross-device seen watermark, and verified routine " +
			"asked-only scheduled conclusions stay in Scheduled tasks instead of being copied into the main chat. " +
			"Questions, approvals, explicit owner notifications, failures, errors, and owner continuations always " +
			"stay in the main chat. Turning it off restores every round to the timeline without data loss",
		Value: "true or false",
	}
}

var (
	errInvalidSurface    = errors.New("surface must be main or routines")
	errMissingObservedAt = errors.New("observed_at is required")
	errFutureObservedAt  = errors.New("observed_at must not be in the future")
	errMissingSessionID  = errors.New("session_id is required for main background seen")
)

// QuietBackgroundReplyEligible reports whether sess is free of session-level owner-attention
// vetoes before inspecting its transcript for quiet background-reply suppression.
func QuietBackgroundReplyEligible(sess proto.Session) bool {
	return sess.Assistant &&
		!sess.AwaitsReply &&
		sess.State != proto.StateNeedsYou &&
		sess.PendingInteractions == 0 &&
		strings.TrimSpace(sess.FailureReason) == "" &&
		sess.TurnErrorKind == "" &&
		sess.Status != proto.StatusBlocked &&
		sess.Status != proto.StatusInterrupted &&
		assistantwire.NormalFinish(sess)
}

// ShouldOmitRoutineConclusion reports whether a settled scheduled run's conclusion copy may be omitted from Main Chat
// when assistant.main_background_to_notifications is enabled. Failures, every-run reminders, briefings, manual runs,
// main-targeted runs, sessions waiting on the owner, and runs whose summary could not be durably persisted always fail
// open and return false so the existing relay path runs.
func ShouldOmitRoutineConclusion(detached, isFailure, isAskedOnly, isBriefing, isManual, targetsMain, ownerWaiting, summaryPersisted bool) bool {
	if !detached || isFailure || !isAskedOnly || isBriefing || isManual || targetsMain || ownerWaiting || !summaryPersisted {
		return false
	}
	return true
}

// AdvanceSeen monotonically advances the read watermark for surface using observedAt. Any timestamp ahead of server
// now is rejected so replaying a future timestamp can never advance the watermark or hide subsequent real activity.
// When surface is main and sessionID is non-empty, the watermark is stored per conversation in MainSeenBySession.
// Stale or duplicate receipts leave the watermark unchanged.
func AdvanceSeen(cur assistantwire.BackgroundSeen, surface assistantwire.BackgroundSeenSurface, sessionID wireids.SessionID, observedAt, now time.Time) (assistantwire.BackgroundSeen, bool, error) {
	if !surface.Valid() {
		return cur, false, errInvalidSurface
	}
	if observedAt.IsZero() {
		return cur, false, errMissingObservedAt
	}
	candidate := observedAt.UTC()
	if !now.IsZero() && candidate.After(now.UTC()) {
		return cur, false, errFutureObservedAt
	}
	next := cur.Clone()
	switch surface {
	case assistantwire.BackgroundSeenSurfaceMain:
		sid := wireids.SessionID(strings.TrimSpace(string(sessionID)))
		if sid == "" {
			return cur, false, errMissingSessionID
		}
		if prev, ok := next.MainSeenBySession[sid]; ok && !candidate.After(prev) {
			return cur, false, nil
		}
		if next.MainSeenBySession == nil {
			next.MainSeenBySession = make(map[wireids.SessionID]time.Time, 1)
		}
		next.MainSeenBySession[sid] = candidate
		return next, true, nil
	case assistantwire.BackgroundSeenSurfaceRoutines:
		if !candidate.After(next.RoutinesSeenAt) {
			return cur, false, nil
		}
		next.RoutinesSeenAt = candidate
		return next, true, nil
	default:
		return cur, false, errInvalidSurface
	}
}
