package taskapp

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// RetirementPaneMissing reports whether a guarded stop RPC failed because the pane was already gone.
func RetirementPaneMissing(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return false
	}
	if re.Code != "" {
		return re.Code == "pane_not_found"
	}
	// Older nodes sent herdr.Error as an uncoded RPC error, starting with the engine's exact code.
	return strings.HasPrefix(re.Message, "pane_not_found: ")
}

// IsRPCRefusal reports whether err is a structured RPC refusal (including older peers without guarded stop).
func IsRPCRefusal(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re)
}

// RetireOutcomeLog formats the audit line after StopIfIdle succeeds, or "" when neither stopped nor closed.
func RetireOutcomeLog(who, machine, sessionID string, stopped, closed bool) string {
	switch {
	case closed:
		return who + ": closed agent " + machine + "/" + sessionID + " and its terminal (close_ended_terminals)"
	case stopped:
		return who + ": stopped agent " + machine + "/" + sessionID + " (its terminal stays)"
	default:
		return ""
	}
}

// BriefCriteriaPreview bounds a receipt's brief criteria list and returns the omitted count.
func BriefCriteriaPreview[T any](list []T, limit int) (shown []T, more int) {
	if len(list) > limit {
		return list[:limit], len(list) - limit
	}
	return list, 0
}

// ReceiptReviewState returns the receipt review status ("checking" or "awaiting") for a supervised open task.
func ReceiptReviewState(pending bool) string {
	if pending {
		return "awaiting"
	}
	return "checking"
}

// IndexSessionsByID indexes sessions by SessionID for O(1) lookup during a retirement pass.
func IndexSessionsByID(sessions []proto.Session) map[string]proto.Session {
	out := make(map[string]proto.Session, len(sessions))
	for _, c := range sessions {
		out[c.SessionID] = c
	}
	return out
}

// TaskCloseErrorLog formats the retirement failure log line (or "" if a repeated refusal is suppressed) and reports whether err is a refusal.
func TaskCloseErrorLog(who, machine, sessionID string, err error, prevWhy string, hadPrev bool) (string, bool) {
	if IsRPCRefusal(err) {
		if hadPrev && prevWhy == err.Error() {
			return "", true
		}
		return who + ": agent " + machine + "/" + sessionID + " left open: " + err.Error(), true
	}
	return who + ": close agent " + machine + "/" + sessionID + ": " + err.Error(), false
}

// TaskRetiredArchiveSource constructs the archive provenance metadata for a retired task agent.
func TaskRetiredArchiveSource(todoID string) *proto.ArchiveSource {
	return &proto.ArchiveSource{
		Kind:   proto.ArchiveSourceTaskRetired,
		Action: proto.ArchiveActionTaskRetired,
		TodoID: proto.ArchiveTodoID(todoID),
	}
}

// SameSessionItems returns items only when both (machine, session) pairs identify the same session.
func SameSessionItems(mA, sA, mB, sB string, items []proto.Item) []proto.Item {
	if sA != "" && sA == sB && mA == mB {
		return items
	}
	return nil
}

type agentUnavailableError struct{ error }

func (e *agentUnavailableError) Unwrap() error           { return e.error }
func (e *agentUnavailableError) Text(l i18n.Lang) string { return i18n.Localize(e.error, l) }

// AgentUnavailable wraps a localized i18n error key to mark a routing refusal that no Agent can receive.
func AgentUnavailable(key string) error { return &agentUnavailableError{error: i18n.Err(key)} }

// IsAgentUnavailable reports whether err was produced by AgentUnavailable.
func IsAgentUnavailable(err error) bool {
	var unavailable *agentUnavailableError
	return errors.As(err, &unavailable)
}

type taskDecisionSendKey struct{}

// WithTaskDecisionSend stamps ctx with the decision askedAt timestamp for client_msg_id reconciliation.
func WithTaskDecisionSend(ctx context.Context, askedAt time.Time) context.Context {
	return context.WithValue(ctx, taskDecisionSendKey{}, askedAt)
}

// TaskDecisionSend extracts the decision askedAt timestamp attached by WithTaskDecisionSend.
func TaskDecisionSend(ctx context.Context) (time.Time, bool) {
	askedAt, ok := ctx.Value(taskDecisionSendKey{}).(time.Time)
	return askedAt, ok
}

// DecisionSendClientMsgID builds a deterministic client_msg_id for one decision answer delivery.
func DecisionSendClientMsgID(todoID string, askedAt time.Time, sessionID, text string) string {
	return fmt.Sprintf("task-decision:%s:%s:%s:%x", todoID, askedAt.UTC().Format(time.RFC3339Nano), sessionID, sha256.Sum256([]byte(text)))
}
