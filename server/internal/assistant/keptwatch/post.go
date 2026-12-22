package keptwatch

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const quietMessageBodyMax = 32 << 10 // 32 KiB JSON body limit

// QuietPostHost supplies the read-only destination checks and relay-later persistence that PostQuietMessage needs
// from the assistant root. Every check is called lazily so missing or forbidden targets short-circuit immediately.
type QuietPostHost interface {
	MainConfig(ctx context.Context) (mainID, routeMachine string)
	DirectionOutside(ctx context.Context, targetID string) (outside bool, loaded bool)
	FindTargetSession(ctx context.Context, targetID, preferred string) (string, proto.Session, bool)
	IsArchived(ctx context.Context, targetID string) (bool, error)
	IsGuest(ctx context.Context, machine, targetID string) (bool, error)
	RowSpace(ctx context.Context, c proto.Session) (string, bool)
	ExtensionHides(ctx context.Context, c proto.Session) bool
	IsAside(ctx context.Context, machine, targetID string) (aside bool, known bool)
	IsBackgroundOrRoom(targetID string) (background bool, room bool)
	IsZeroTurnPlaceholder(ctx context.Context, machine, targetID string) bool
	Session(ctx context.Context, machine, sessionID string) (proto.Session, bool)
	IsDuplicate(targetID, idempotencyKey string, now time.Time) (int, time.Time, bool, bool)
	KeepLater(targetID, onceID, from, fromTitle, state, text string, now time.Time) (qCount int, expAt time.Time, dup bool, queueFull bool, err error)
	Publish(ctx context.Context)
}

// QuietMessageHandler serves POST /api/v1/assistant/conversations/{id}/quiet-messages using the caller's body decoder
// and post handler.
func QuietMessageHandler(
	decode func(http.ResponseWriter, *http.Request, any, int64) error,
	post func(context.Context, string, assistantwire.QuietMessageRequest, QuietCaller) (assistantwire.QuietMessageReceipt, *QuietMessageError),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, authErr := AuthorizeQuietMessageHTTP(r)
		if authErr != nil {
			WriteQuietMessageError(w, authErr)
			return
		}
		var in assistantwire.QuietMessageRequest
		if err := decode(w, r, &in, quietMessageBodyMax); err != nil {
			WriteQuietMessageError(w, NewQuietMessageError(http.StatusBadRequest, "invalid_params", err.Error(), 0))
			return
		}
		res, qerr := post(r.Context(), r.PathValue("id"), in, caller)
		if qerr != nil {
			WriteQuietMessageError(w, qerr)
			return
		}
		status := http.StatusAccepted
		if res.Deduplicated {
			status = http.StatusOK
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(res)
	}
}

// PostQuietMessage validates and keeps one external quiet message in relayState.Later without waking the target
// conversation. Destination checks run in their strict short-circuit order so missing targets return 404 immediately.
func PostQuietMessage(
	ctx context.Context,
	rawTargetID string,
	in assistantwire.QuietMessageRequest,
	caller QuietCaller,
	book *RateBook,
	validSession func(string) bool,
	canonical func(string) string,
	host QuietPostHost,
) (assistantwire.QuietMessageReceipt, *QuietMessageError) {
	targetID, text, fromTitle, idempotencyKey, fromMachine, fromSession, qerr := ValidateQuietMessageInput(rawTargetID, in, validSession, canonical)
	if qerr != nil {
		return assistantwire.QuietMessageReceipt{}, qerr
	}
	mainID, mainRouteMachine := host.MainConfig(ctx)
	if targetID == "main" {
		if mainID == "" {
			return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusNotFound, "conversation_not_found", "main conversation not found", 0)
		}
		targetID = mainID
	}
	if outside, loaded := host.DirectionOutside(ctx, targetID); loaded && outside {
		return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusConflict, "direction_no_conversation", "outside direction has no Persona conversation to receive quiet messages", 0)
	}

	machine, c, ok := host.FindTargetSession(ctx, targetID, mainRouteMachine)
	if !ok || machine == "" || !c.Assistant || c.PaneID != "" || c.IsDeleted() || c.Archived {
		return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusNotFound, "conversation_not_found", "conversation not found", 0)
	}
	if archived, _ := host.IsArchived(context.Background(), targetID); archived {
		return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusNotFound, "conversation_not_found", "conversation not found", 0)
	}
	if guest, gerr := host.IsGuest(ctx, machine, targetID); gerr != nil || guest {
		return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusNotFound, "conversation_not_found", "conversation not found", 0)
	}
	if caller.Scoped() {
		space, spaceKnown := host.RowSpace(ctx, c)
		if !spaceKnown || space != "" {
			return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusNotFound, "conversation_not_found", "conversation not found", 0)
		}
	}
	if caller.IsExtension() && host.ExtensionHides(ctx, c) {
		return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusNotFound, "conversation_not_found", "conversation not found", 0)
	}
	if side, _ := host.IsAside(ctx, "", targetID); side {
		return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusConflict, "side_chat_readonly", "read-only side chats only take messages from the owner", 0)
	}
	if bg, room := host.IsBackgroundOrRoom(targetID); room || bg {
		return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusConflict, "conversation_unavailable", "conversation cannot receive quiet messages", 0)
	}
	if c.LogicalPlaceholder && !host.IsZeroTurnPlaceholder(ctx, machine, targetID) {
		return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusConflict, "conversation_unavailable", "conversation has no active segment to receive quiet messages", 0)
	}

	fromID := caller.DefaultFrom()
	if fromMachine != "" && fromSession != "" {
		fromID = fromMachine + "/" + fromSession
	}
	if fromTitle == "" {
		fromTitle = ResolveFromTitle(ctx, fromMachine, fromSession, caller.DefaultTitle(), caller.Scoped(), caller.IsExtension(),
			host.Session, host.RowSpace, host.ExtensionHides)
	}

	now := book.Clock()
	if idempotencyKey != "" {
		qCount, expAt, dup, stateOK := host.IsDuplicate(targetID, idempotencyKey, now)
		if !stateOK {
			return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusServiceUnavailable, "relay_unavailable", "quiet-message state could not be read; try again shortly", 0)
		}
		if dup {
			return QuietReceipt(targetID, qCount, expAt, true), nil
		}
	}

	rateTok, retryAfter, limited := book.Reserve(caller.RateKey(), targetID, now)
	if limited {
		return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusTooManyRequests, "rate_limited", "too many quiet messages posted recently; try again later", retryAfter)
	}

	state := ""
	if caller.IsExtension() {
		state = "extension"
	}
	qCount, expAt, dup, queueFull, err := host.KeepLater(targetID, idempotencyKey, fromID, fromTitle, state, text, now)
	if err != nil {
		book.Refund(rateTok)
		if queueFull {
			return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusTooManyRequests, "rate_limited", "conversation's quiet-message queue is full with internal relays; try again after its next turn", 60)
		}
		return assistantwire.QuietMessageReceipt{}, NewQuietMessageError(http.StatusServiceUnavailable, "relay_unavailable", "quiet-message state could not be saved; try again shortly", 0)
	}
	if dup {
		book.Refund(rateTok)
		return QuietReceipt(targetID, qCount, expAt, true), nil
	}
	host.Publish(ctx)
	return QuietReceipt(targetID, qCount, expAt, false), nil
}
