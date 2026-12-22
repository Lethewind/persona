package fleetstate

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/models"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// TurnEnded includes an unknown row only when the runtime reported a failure.
// An unknown row without a failure can still be a transient polling gap.
func TurnEnded(sess *proto.Session) bool {
	return sess.Status == proto.StatusDone || sess.Status == proto.StatusIdle ||
		sess.Status == proto.StatusUnknown && strings.TrimSpace(sess.TurnError) != ""
}

// TurnError is the model API error that cut s's latest turn off, while it has
// stopped (unread or idle): not finished (#1516), and its kind when the agent's
// record gives one. For StateUnknown, an explicit non-empty runtime TurnError is
// preserved so crashes reported on unknown sessions are never silently erased.
// The node's word comes first: the agent's own record said the turn failed
// (Codex, #2185). Otherwise its last words when they are the error, as Claude
// Code writes it; only an answer that starts with the error counts: a reply
// that talks about one ("fixed the crash on API Error: …") is a reply.
func TurnError(sess proto.Session) (text, kind string) {
	switch sess.State {
	case proto.StateUnread, proto.StateIdle:
		return models.LatestTurnError(sess)
	case proto.StateUnknown:
		if strings.TrimSpace(sess.TurnError) == "" {
			return "", ""
		}
		return models.LatestTurnError(sess)
	default:
		return "", ""
	}
}

// ClassifyTurnError refines TurnErrorKind after turn error codes and upstream marks are set.
func ClassifyTurnError(row *proto.Session, isUserError func(string) bool, isTransient func(string) bool) {
	if row.TurnError == "" {
		return
	}
	if proto.UnrecoverableTurnErrorCode(row.TurnError) != "" {
		row.TurnErrorKind = proto.TurnErrorUnrecoverable
	}
	if row.TurnErrorCode == proto.TurnErrorModelFallbackUnavailable {
		row.TurnErrorKind = proto.TurnErrorUser
	}
	if row.TurnErrorKind == "" && isUserError(row.TurnErrorCode) && !isTransient(row.TurnError) {
		row.TurnErrorKind = proto.TurnErrorUser
	}
}

// PendingUnseenResult reports whether a done turn nobody has seen is a result the
// owner has not seen yet. A pending card can outlive its turn: the node's reply is
// inspected before the primary needs-you state masks the turn error, and a blocked
// tool may still carry earlier text. quietHolds is the quiet-mark verdict for the
// session; quietRunHolds is the scheduled-run quiet verdict.
func PendingUnseenResult(sess *proto.Session, quietHolds, quietRunHolds bool) bool {
	if sess.Archived || sess.PendingInteractions == 0 || sess.Status != proto.StatusDone || sess.UpdatedAt.IsZero() ||
		SeenFinishedTurn(sess.UpdatedAt, sess.SeenAt) || sess.Starting || sess.StartError != "" ||
		sess.StartErrorCode != "" || sess.TurnErrorCode != "" || strings.TrimSpace(assistantwire.FinishedText(*sess)) == "" {
		return false
	}
	if quietHolds {
		return false
	}
	return assistantwire.NormalFinish(*sess) && BackgroundState(proto.StateUnread, *sess) == proto.StateUnread &&
		!(sess.Assistant && quietRunHolds)
}

// AwaitsReply reports whether a stopped (Unread or Seen) session sits on a
// question to the user the triage or its closing words ask, with nothing else to
// answer it: no card (that is Needs You), no model error, no background work or
// /loop. A done turn the triage found asks nothing; a blocked card the user put
// off (Deferred) is not an await.
func AwaitsReply(sess proto.Session) bool {
	if sess.Assistant || sess.State != proto.StateUnread && sess.State != proto.StateIdle || sess.PendingInteractions > 0 ||
		sess.TurnError != "" || sess.Loop != nil || todoruntime.BackgroundRunning(sess) {
		return false
	}
	if w := sess.Work; w != nil {
		switch w.Phase {
		case proto.WorkDone:
			return false
		case proto.WorkBlocked:
			return w.On == proto.WaitUser && !w.Deferred
		}
	}
	return sess.Asks != ""
}

// AskTextProvider reads the whole-list ask text for one session.
type AskTextProvider interface {
	Of(sessionID, lastText string) string
}

// AskTextFunc adapts a function to AskTextProvider.
type AskTextFunc func(sessionID, lastText string) string

// Of implements AskTextProvider.
func (f AskTextFunc) Of(sessionID, lastText string) string { return f(sessionID, lastText) }

// DecorateAwaits fills Session.Asks from the node's last words when the node sent
// no asks (older node) and sets AwaitsReply. A node that read the reply and found
// no question (or found it answered) is taken at its word.
func DecorateAwaits(sess *proto.Session, asks AskTextProvider) {
	if !sess.AsksRead && sess.Asks == "" && sess.LastText != "" && !strings.HasSuffix(sess.LastText, "…") {
		sess.Asks = asks.Of(sess.SessionID, sess.LastText)
	}
	sess.AwaitsReply = AwaitsReply(*sess)
}
