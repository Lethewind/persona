package daemonalert

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Host is the narrow assistant-root port: read target facts and persist/deliver one rendered alert. It never
// creates, restarts or unarchives a conversation. A non-nil rejection is a complete CLI-facing refusal.
type Host interface {
	Resolve(ctx context.Context, conversationID string) (assistantwire.DaemonAlertTarget, *assistantwire.DaemonAlertRejection)
	Deliver(ctx context.Context, target assistantwire.DaemonAlertTarget, msg assistantwire.DaemonAlertMessage) (assistantwire.DaemonAlertDelivery, *assistantwire.DaemonAlertRejection)
}

// Post applies validation, target authorization, cooldown and rate limits, renders the untrusted-data prompt, and
// hands the result to the relay adapter. It never falls back to an ordinary user message or a phone notification.
func Post(ctx context.Context, in assistantwire.DaemonAlertRequest, book *Book, host Host) assistantwire.DaemonAlertReply {
	alert, rejection := CheckRequest(in)
	if rejection != nil {
		return replyFor("", rejection)
	}
	if book == nil || host == nil {
		return replyFor(alert.ConversationID.String(), unavailable("unavailable", "daemon alert delivery is not initialized"))
	}
	target, rejection := host.Resolve(ctx, alert.ConversationID.String())
	if rejection != nil {
		return replyFor(alert.ConversationID.String(), rejection)
	}

	if rejection = Authorize(alert, target.MainID, target.Allowed, target); rejection != nil {
		return replyFor(alert.ConversationID.String(), rejection)
	}

	now := book.Clock()
	if book.Duplicate(target.ID.String(), alert.Source, alert.Key, alert.Severity, now) {
		return assistantwire.DaemonAlertReply{
			Status:         assistantwire.DaemonAlertDeduplicated,
			ConversationID: target.ID,
			Deduplicated:   true,
		}
	}
	token, retryAfter, limited := book.Reserve(alert.Source, target.ID.String(), now)
	if limited {
		return replyFor(alert.ConversationID.String(), &assistantwire.DaemonAlertRejection{
			Status: assistantwire.DaemonAlertRateLimited, Code: "rate_limited",
			Reason: "too many daemon alerts were posted recently; try again later", RetryAfter: retryAfter,
		})
	}

	text := prompts.RenderDaemonAlert(prompts.DaemonAlert{
		Source: alert.Source, Key: alert.Key, Title: alert.Title, Body: alert.Body,
		State: alert.State, Severity: alert.Severity,
	})
	msg := assistantwire.DaemonAlertMessage{
		Source: alert.Source, SourceTitle: alert.Source, Key: alert.Key, Title: alert.Title,
		Body: alert.Body, State: alert.State, Severity: alert.Severity, Text: text,
	}
	delivery, rejection := host.Deliver(ctx, target, msg)
	if rejection != nil {
		book.Refund(token)
		return replyFor(alert.ConversationID.String(), rejection)
	}
	switch delivery.Status {
	case assistantwire.DaemonAlertDelivered:
		book.MarkDelivered(target.ID.String(), alert.Source, alert.Key, alert.Severity, book.Clock())
	case assistantwire.DaemonAlertQueued, assistantwire.DaemonAlertReplaced:
	default:
		book.Refund(token)
		return replyFor(alert.ConversationID.String(), unavailable("delivery_failed", "the relay did not accept the alert"))
	}
	return assistantwire.DaemonAlertReply{
		Status:         delivery.Status,
		ConversationID: target.ID,
		QueuedCount:    delivery.QueuedCount,
	}
}

// DeliveryRejection maps relay errors to a CLI-facing refusal. Queue saturation is rate limiting; confirmed missing
// or read-only destinations are deterministic failures; transport, store and manager-unavailable errors exit 4.
func DeliveryRejection(err error) *assistantwire.DaemonAlertRejection {
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case assistantwire.CodeQueueFull:
			return &assistantwire.DaemonAlertRejection{
				Status: assistantwire.DaemonAlertRateLimited, Code: "queue_full", Reason: err.Error(), RetryAfter: 60,
			}
		case assistantwire.CodeConversationNotFound, assistantwire.CodeNoMainConversation,
			"permission_denied", "side_chat_readonly", "conversation_unavailable", "invalid_params":
			return failed(rpcErr.Code, err.Error())
		}
	}
	return unavailable("relay_unavailable", err.Error())
}

func replyFor(id string, r *assistantwire.DaemonAlertRejection) assistantwire.DaemonAlertReply {
	return assistantwire.DaemonAlertReply{
		Status:         r.Status,
		Code:           r.Code,
		Reason:         r.Reason,
		RetryAfter:     r.RetryAfter,
		ConversationID: wireids.ConversationID(id),
	}
}
