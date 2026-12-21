package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const quietMessageBodyMax = 32 << 10 // 32 KiB JSON body limit

func (s *Service) quietMessageRoutes() {
	s.handle(assistantwire.RouteConversationQuietMessages, s.serveQuietMessage)
	s.handle(assistantwire.RouteConversationRelaysDeliver, keptwatch.DeliverHandler(s.deliverKeptRelays))
}

func (s *Service) serveQuietMessage(w http.ResponseWriter, r *http.Request) {
	caller, authErr := keptwatch.AuthorizeQuietMessageHTTP(r)
	if authErr != nil {
		keptwatch.WriteQuietMessageError(w, authErr)
		return
	}
	var in assistantwire.QuietMessageRequest
	if err := decodeBody(w, r, &in, quietMessageBodyMax); err != nil {
		keptwatch.WriteQuietMessageError(w, keptwatch.NewQuietMessageError(http.StatusBadRequest, "invalid_params", err.Error(), 0))
		return
	}
	res, qerr := s.postQuietMessage(r.Context(), r.PathValue("id"), in, caller)
	if qerr != nil {
		keptwatch.WriteQuietMessageError(w, qerr)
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

func (s *Service) postQuietMessage(ctx context.Context, rawTargetID string, in assistantwire.QuietMessageRequest, caller keptwatch.QuietCaller) (assistantwire.QuietMessageReceipt, *keptwatch.QuietMessageError) {
	targetID, text, fromTitle, idempotencyKey, fromMachine, fromSession, qerr := keptwatch.ValidateQuietMessageInput(rawTargetID, in, validSessionID, s.canonical)
	if qerr != nil {
		return assistantwire.QuietMessageReceipt{}, qerr
	}
	cfg := s.settings(ctx)
	if targetID == "main" {
		if cfg.Main == "" {
			return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusNotFound, "conversation_not_found", "main conversation not found", 0)
		}
		targetID = cfg.Main
	}
	if d, known, ok := s.directionSnapshot(ctx, targetID); ok && known && d.Outside != nil {
		return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusConflict, "direction_no_conversation", "outside direction has no Persona conversation to receive quiet messages", 0)
	}

	machine, c, ok := s.findQuietTargetSession(ctx, targetID, cfg.mainRouteMachine())
	if !ok || machine == "" || !c.Assistant || c.PaneID != "" || c.IsDeleted() || c.Archived || s.isArchived(targetID) {
		return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusNotFound, "conversation_not_found", "conversation not found", 0)
	}
	if _, guest, gerr := s.guestOf(ctx, machine, targetID); gerr != nil || guest {
		return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusNotFound, "conversation_not_found", "conversation not found", 0)
	}
	if caller.Scoped() {
		space, spaceKnown := s.logicalHistory().ConversationRowSpace(ctx, c)
		if !spaceKnown || space != "" {
			return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusNotFound, "conversation_not_found", "conversation not found", 0)
		}
	}
	if caller.IsExtension() && s.extensionHidesConversation(ctx, c) {
		return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusNotFound, "conversation_not_found", "conversation not found", 0)
	}
	if s.isAside(ctx, targetID) {
		return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusConflict, "side_chat_readonly", "read-only side chats only take messages from the owner", 0)
	}
	if s.isRoom(targetID) || s.isBackgroundSession(ctx, targetID) {
		return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusConflict, "conversation_unavailable", "conversation cannot receive quiet messages", 0)
	}
	if c.LogicalPlaceholder && !s.logicalHistory().IsZeroTurnPlaceholderConversation(ctx, machine, targetID) {
		return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusConflict, "conversation_unavailable", "conversation has no active segment to receive quiet messages", 0)
	}

	fromID := caller.DefaultFrom()
	if fromMachine != "" && fromSession != "" {
		fromID = fromMachine + "/" + fromSession
	}
	if fromTitle == "" {
		if fromMachine != "" && fromSession != "" {
			if row, found := s.session(ctx, fromMachine, fromSession); found && !row.IsDeleted() {
				canReadTitle := true
				if caller.Scoped() {
					sp, known := s.logicalHistory().ConversationRowSpace(ctx, row)
					canReadTitle = known && sp == ""
				}
				if canReadTitle && caller.IsExtension() {
					canReadTitle = !s.extensionHidesConversation(ctx, row)
				}
				if canReadTitle {
					if t := keptwatch.Title(row.Title); t != "" {
						fromTitle = cutRunes(t, keptwatch.QuietMessageTitleMost)
					}
				}
			}
		}
		if fromTitle == "" && caller.DefaultTitle() != "" {
			fromTitle = cutRunes(keptwatch.Title(caller.DefaultTitle()), keptwatch.QuietMessageTitleMost)
		}
		if fromTitle == "" {
			fromTitle = "External"
		}
	}

	now := s.quietMessages.Clock()
	if idempotencyKey != "" {
		qCount, expAt, dup, stateOK := s.isExternalQuietDuplicate(targetID, idempotencyKey, now)
		if !stateOK {
			return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusServiceUnavailable, "relay_unavailable", "quiet-message state could not be read; try again shortly", 0)
		}
		if dup {
			return keptwatch.QuietReceipt(targetID, qCount, expAt, true), nil
		}
	}

	rateTok, RetryAfter, limited := s.quietMessages.Reserve(caller.RateKey(), targetID, now)
	if limited {
		return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusTooManyRequests, "rate_limited", "too many quiet messages posted recently; try again later", RetryAfter)
	}

	state := ""
	if caller.IsExtension() {
		state = "extension"
	}
	msg := relayMsg{
		OnceID:    idempotencyKey,
		From:      fromID,
		FromTitle: fromTitle,
		Tool:      externalQuietTool,
		State:     state,
		Text:      text,
		At:        now,
	}
	qCount, expAt, dup, err := s.keepRelayLaterWithStatus(targetID, msg, now)
	if err != nil {
		s.quietMessages.Refund(rateTok)
		if errors.Is(err, errRelayLaterQueueFull) {
			return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusTooManyRequests, "rate_limited", "conversation's quiet-message queue is full with internal relays; try again after its next turn", 60)
		}
		return assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusServiceUnavailable, "relay_unavailable", "quiet-message state could not be saved; try again shortly", 0)
	}
	if dup {
		s.quietMessages.Refund(rateTok)
		return keptwatch.QuietReceipt(targetID, qCount, expAt, true), nil
	}
	if s.hub != nil {
		s.publish(ctx)
	}
	return keptwatch.QuietReceipt(targetID, qCount, expAt, false), nil
}

func (s *Service) findQuietTargetSession(ctx context.Context, targetID, preferred string) (string, proto.Session, bool) {
	var machines []string
	seen := map[string]bool{}
	add := func(m string) {
		if m == "" {
			return
		}
		canon := s.canonical(m)
		if seen[canon] {
			return
		}
		seen[canon] = true
		machines = append(machines, m)
	}
	add(preferred)
	for _, d := range s.devices(ctx) {
		add(d.ID)
	}
	for _, m := range machines {
		if list, err := s.sessions(ctx, m); err == nil {
			for _, c := range list {
				if c.SessionID == targetID {
					return cmp.Or(c.MachineID, m), c, true
				}
			}
		}
	}
	return s.findSession(ctx, targetID, preferred)
}

// quietMessageNode handles the local node.sock RPC conversation.quiet_send.
func (s *Service) quietMessageNode(ctx context.Context, machine string, in assistantwire.QuietSendRequest) assistantwire.QuietSendReply {
	caller := keptwatch.NodeQuietCaller("cli:"+cmp.Or(s.canonical(machine), "local"), "external:cli")
	res, qerr := s.postQuietMessage(ctx, in.ConversationID.String(), keptwatch.QuietSendToMessageRequest(in), caller)
	return keptwatch.QuietSendNodeReply(res, qerr)
}

func quietSendNodeInvalidReply(message string) assistantwire.QuietSendReply {
	return keptwatch.QuietSendNodeReply(assistantwire.QuietMessageReceipt{}, keptwatch.NewQuietMessageError(http.StatusBadRequest, "invalid_params", message, 0))
}

// deliverKeptRelays moves a snapshot as one owner-requested notice, preserving the kept provenance block.
func (s *Service) deliverKeptRelays(ctx context.Context, id string) (int, error) {
	machine, c, ok := s.findQuietTargetSession(ctx, id, s.settings(ctx).mainRouteMachine())
	if !ok || machine == "" || !c.Assistant || c.PaneID != "" || c.IsDeleted() || c.Archived || s.isArchived(id) {
		return 0, &rpc.Error{Code: "not_found", Message: "conversation not found"}
	}
	if _, guest, err := s.guestOf(ctx, machine, id); err != nil || guest {
		return 0, &rpc.Error{Code: "permission_denied", Message: "conversation is not owned here"}
	}
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return 0, errors.New("cannot read kept relays")
	}
	now := time.Now().UTC()
	var waits schedule.DelayedWaitDoc
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, schedule.DelayedWaitsKey, &waits); err != nil {
			b.mu.Unlock()
			return 0, err
		}
	}
	if b.draining[id] || b.laterTrack.HasOwnerInFlight(id, now) {
		b.mu.Unlock()
		return 0, &rpc.Error{Code: "conflict", Message: "relay delivery is already in flight; retry after it completes"}
	}
	if ls := s.relayLaterStore(); ls != nil {
		expired, noted := s.pruneRelayLaterConvLocked(id, now)
		if len(expired) > 0 {
			s.deleteRelayLaterBestEffortLocked(ls, expired, nil, noted)
		}
	} else {
		s.pruneRelayLaterLocked(now)
	}
	items := slices.Clone(b.st.Later[id])
	if len(items) == 0 {
		b.mu.Unlock()
		go s.drainConversations(machine, []string{id})
		return 0, nil
	}
	for _, carry := range b.st.LaterSends {
		if slices.ContainsFunc(carry.Items, func(m relayMsg) bool {
			return slices.ContainsFunc(items, func(item relayMsg) bool { return sameKept(m, item) })
		}) {
			b.mu.Unlock()
			return 0, &rpc.Error{Code: "conflict", Message: "kept relays are reserved by another delivery"}
		}
	}
	carry := buildRelayLaterSend(items, s.location(ctx), answerLanguage(s.hello(ctx).Locale))
	msg := relayMsg{Tool: keptwatch.Tool, FromTitle: "Persona", Text: carry.Text, At: now, QueuedAt: now, Owner: true, Depth: len(b.st.Queue[id]) + 1}
	next := cloneRelayState(b.st)
	next.Later, next.LaterSends = maps.Clone(b.st.Later), maps.Clone(b.st.LaterSends)
	if consumed := scheduledrun.CollectConclusionOnceIDs(items, relayMsgTool, relayMsgOnceID); len(consumed) > 0 {
		next.ConsumedConclusions = scheduledrun.RecordConsumedConclusions(next.ConsumedConclusions, consumed, now, now.Add(-relayLaterKeep))
	}
	next.Queue[id] = append(next.Queue[id], msg)
	delete(next.Later, id)
	var err error
	if s.relayLaterStore() == nil {
		_, err = s.commitRelayLocked(ctx, next)
	} else if store, ok := s.store().(keptwatch.PromotionStore); ok {
		ids := make([]int64, 0, len(items))
		for _, m := range items {
			ids = append(ids, m.laterID)
		}
		persisted := next
		persisted.Later, persisted.LaterSends = nil, nil
		var raw []byte
		raw, err = json.Marshal(persisted)
		if err == nil {
			var saved bool
			var rev int64
			rev, saved, err = store.PromoteRelayLater(ctx, id, ids, b.rev, raw)
			if err == nil && !saved {
				err = &rpc.Error{Code: "conflict", Message: "relay queue changed; retry delivery"}
			}
			if err == nil {
				b.st, b.persisted, b.rev = next, cloneRelayState(persisted), rev
			}
		}
	} else {
		err = errors.New("atomic relay promotion unavailable")
	}
	if err != nil {
		b.loaded = false
		b.mu.Unlock()
		return 0, err
	}
	var senders []string
	for _, m := range items {
		if m.DeferredWake && !slices.Contains(senders, m.From) {
			senders = append(senders, m.From)
		}
		if (m.Tool == externalQuietTool || m.Tool == scheduledrun.CardRoutineDone || m.Tool == cardScheduleFailed) && m.OnceID != "" {
			b.laterTrack.MarkConsumed(id, m.OnceID, now)
		}
	}
	b.mu.Unlock()
	s.markConsumedConclusions(ctx, items)
	s.cancelFanoutWakes(context.WithoutCancel(ctx), id, senders)
	for _, wait := range waits.Waits {
		if wait.Fanout != nil && wait.Fanout.Target == id && slices.Contains(senders, wait.Fanout.Sender) {
			s.sendFanout.stopTimer(wait.ID)
		}
	}
	s.publish(context.WithoutCancel(ctx))
	go s.drainConversations(machine, []string{id})
	return len(items), nil
}
