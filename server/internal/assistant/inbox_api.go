package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxrun"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// errInboxItemDone is "Send" on a message card whose inbox item was filed since (sendFromCard): nothing is sent.
var errInboxItemDone = i18n.ErrEnglish("inbox-errors.item_done")

// errInboxNotPersisted says the item moved in memory but its row could not be written; the in-memory move was
// rolled back, so the request can be retried.
var errInboxNotPersisted = i18n.ErrEnglish("inbox-errors.save_failed")

var errCannotReply = i18n.ErrEnglish("inbox-errors.cannot_reply")

func (s *Service) inboxRoutes() {
	s.inboxMuteRoutes()
	s.inboxPolicyRoutes()
	s.inboxFolderRoutes()
	s.inboxParentRoutes()
	s.inboxBulkRoutes()
	s.inboxMergeRoutes()
	s.inboxTodoRoutes()
	s.inboxSuggestionRoutes()
	s.inboxSendersRoutes()
	s.inboxRetryRoutes()
	s.inboxHandoffRoutes()
	s.inboxHistoryRoutes()
	s.inboxTaskLinkRoutes()
	s.inboxScopeRoutes()
	s.inboxSourceRoutes()
	inboxrun.NewHTTP(s.Store(), inboxrun.NewCardStore(s.CreateAutomationCard, s.AutomationCardOutcome)).Register(s)
	// Items of connectors (GitHub…) only go to apps that draw them (?sources=all): an older app would show a PR as
	// a mail and send a reply as one. triage says how many new items wait for the model, and why (inbox_admit.go).
	s.handle("GET /api/v1/inbox", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxUp(w, r) {
			return
		}
		q := r.URL.Query()
		filter, err := inboxSourceFilter(q)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		filtered := filter != (db.InboxSourceFilter{})
		all := filtered || q.Get("sources") == "all"
		if id := q.Get("scope"); id != "" { // always a whole scope (inbox_scope.go)
			s.writeInboxScoped(w, r, all, id, filter, inboxcontext.IsExtensionRequest(r) || q.Get("ai_visible") == "1")
			return
		}
		omitFolded := q.Get("folded") == "omit"
		aiVisible := inboxcontext.IsExtensionRequest(r) || q.Get("ai_visible") == "1"
		if filtered || aiVisible {
			writeInboxFiltered(s, w, r, all, omitFolded, filtered, aiVisible, q.Get("chain") == "last", filter)
			return
		}
		if q.Has("since") { // only what changed since a list it had (inbox_delta.go)
			s.writeInboxSince(w, r, inboxShape{all: all, lean: q.Get("chain") == "last", omitFolded: omitFolded}, q.Get("since"))
			return
		}
		s.writeInboxList(w, r, all, omitFolded)
	})
	s.handle("GET /api/v1/inbox/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxUp(w, r) {
			return
		}
		extVis := inboxcontext.IsExtensionRequest(r)
		visCfg, providerAllowed, visOK := inboxVisGate(s).FilterConfig(w, r.Context(), extVis)
		if !visOK {
			return
		}
		b := &s.inbox
		b.Hold()
		c, ok := b.SnapshotShownLocked(r.PathValue("id"))
		if ok && extVis && !inboxVisibilityAllowedLocked(b, &c, visCfg, providerAllowed) {
			b.Release()
			apierr.Write(w, http.StatusNotFound, ledger.ErrNoItem)
			return
		}
		if ok && c.Source == "larkx" {
			cutoff := time.Now().Add(-ledger.KeepDone)
			linkLarkDuplicate(b.larkDuplicates(cutoff, b.ListedDoneCut(cutoff, true), true), &c)
		}
		b.Release()
		if !ok { // a done item of the history memory no longer holds (inbox_history.go)
			var err error
			if c, ok, err = s.storedInboxItem(r.Context(), r.PathValue("id")); err != nil {
				s.logf("inbox: read a done item: %v", err)
				apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, errInboxUnavailable)
				return
			}
			if ok && extVis {
				b.Hold()
				ok = inboxVisibilityAllowedLocked(b, &c, visCfg, providerAllowed)
				b.Release()
			}
		}
		if !ok {
			apierr.Write(w, http.StatusNotFound, ledger.ErrNoItem)
			return
		}
		// Its knowledge base chat (inbox_kb_chat.go) and how it can be handed off (inbox_offers.go), for the user's own
		// apps: an extension reading the item learns nothing of the user's Agents.
		var chat *inboxKBChat
		var handoff *assistantwire.InboxHandoffOffers
		var unavailable inboxreconcile.UnavailableChats
		if !s.projectInboxItems(w, r, nil, &c) {
			return
		}
		if fullRole(r) {
			chat = s.itemKBChat(r.Context(), &c)
			handoff, unavailable = s.inboxHandoffOffers(r.Context(), &c, inboxResponseLang(w, r), r.URL.Query())
		}
		apierr.WriteJSON(w, struct {
			InboxItem
			ReplyTarget *inboxMailTarget                  `json:"reply_target,omitempty"`
			KBChat      *inboxKBChat                      `json:"kb_chat,omitempty"`
			Handoff     *assistantwire.InboxHandoffOffers `json:"handoff,omitempty"`
			Unavailable inboxreconcile.UnavailableChats   `json:"handoff_unavailable,omitempty"`
		}{c, mailTarget(c), chat, handoff, unavailable})
	})
	s.handle("POST /api/v1/inbox/{id}/done", func(w http.ResponseWriter, r *http.Request) {
		if !inboxItemUp(s, w, r) {
			return
		}
		done, dismiss, err := inboxcontext.DecodeDoneRequest(r.Body)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		it, err := s.setInboxDone(r.Context(), r.PathValue("id"), done, dismiss)
		if err != nil {
			inboxcontext.WriteSetInboxDoneError(w, err, errors.Is(err, ledger.ErrNoItem))
			return
		}
		apierr.WriteJSON(w, it)
	})
	s.handle("POST /api/v1/inbox/{id}/draft", func(w http.ResponseWriter, r *http.Request) {
		if !inboxItemUp(s, w, r) {
			return
		}
		dctx, instruction := inboxcontext.DraftRequestContext(r.Context(), r)
		ver := 0
		text, err := s.draftReplyVersionMode(dctx, r.PathValue("id"), instruction, 0, false, &ver)
		if err == nil {
			inboxcontext.WriteDraftSuccess(w, text, ver)
			return
		}
		inboxcontext.WriteDraftQuickError(w, err, errors.Is(err, ledger.ErrNoItem), errors.Is(err, errReplyPolicyDenied),
			errors.Is(err, errSuggestionStale) || errors.Is(err, errInboxItemDone), modelUnconfigured(err),
			errors.Is(err, errDraftWithheld) || errors.Is(err, errDraftUngrounded), errors.Is(err, errReplyPolicyBlocked), i18n.Err("assistant-inbox.draft_no_model"))
	})
	s.handle("POST /api/v1/inbox/{id}/reply", func(w http.ResponseWriter, r *http.Request) {
		if !inboxItemUp(s, w, r) {
			return
		}
		var in struct {
			Text            string          `json:"text"`
			Changes         []DocChange     `json:"changes"` // documents: status moves to make with the reply
			ClientID        string          `json:"client_id"`
			ExpectedUID     *uint32         `json:"expected_uid"`
			ExpectedVersion *string         `json:"expected_version"`
			ExpectedSender  string          `json:"expected_sender_identity"`
			SelectedSender  proto.SenderKey `json:"selected_sender,omitempty"`
			Card            string          `json:"card"` // the message card it is sent from (sendFromCard)
			Suggestion      int             `json:"expected_suggestion_version"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || strings.TrimSpace(in.Text) == "" && len(in.Changes) == 0 {
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.text_required"))
			return
		}
		if !fullRole(r) {
			// Posted as the user, a configured trigger prefix comes back as their request and starts an agent (docs/extensions/lark-agent.md).
			if len(in.Changes) > 0 || in.SelectedSender != "" {
				apierr.Write(w, http.StatusForbidden, i18n.ErrEnglish("inbox-errors.reply_text_only"))
				return
			}
			cfg, err := s.inboxConfigFresh(r.Context())
			if err != nil || cfg.AgentPrefixesUnreadable || assistantwire.AsksAgentWith(in.Text, cfg.AgentPrefixes) {
				apierr.Write(w, http.StatusForbidden, i18n.ErrEnglish("inbox-errors.reply_text_only"))
				return
			}
		}
		if in.SelectedSender != "" {
			if !ownFullDevice(r) {
				apierr.Write(w, http.StatusForbidden, i18n.ErrEnglish("inbox-errors.reply_text_only"))
				return
			}
			if len(in.Changes) > 0 || !validSelectedSenderKey(in.SelectedSender) || !utf8.ValidString(in.Text) || len(strings.TrimSpace(in.Text)) > outboundtext.MaxMessageBytes {
				inboxcontext.WriteReplyCodedError(w, true, false, false, false, false)
				return
			}
		}
		ctx, ok := inboxcontext.BindReplyGuard(r.Context(), w, r, in.Suggestion, inboxcontext.NewReplyRefusals(ledger.ErrNoItem,
			errInboxItemDone, errSuggestionStale, errReplyTargetChanged, errMailReplyTargetChanged, errCannotReply))
		if !ok {
			return
		}
		if in.ExpectedSender != "" {
			if !validMessageIdentity(in.ExpectedSender) {
				apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-outbound.scope_changed"))
				return
			}
			ctx = context.WithValue(ctx, inboxExpectedSenderKey{}, in.ExpectedSender)
		}
		if in.SelectedSender != "" {
			surface := inboxSurfaceReply
			if in.Card != "" {
				surface = inboxSurfaceTaskDraft
			}
			ctx = withInboxSelectedSender(ctx, in.SelectedSender, surface)
		}
		ctx = context.WithValue(ctx, sentDraftKey{}, s.sentDraft(ctx, r.PathValue("id"), in.Card, strings.TrimSpace(in.Text))) // to the ledger (#28305)
		send := func() (InboxItem, error) {
			return s.replyInboxCheckedRole(ctx, r.PathValue("id"), strings.TrimSpace(in.Text), in.ClientID, in.Card != "", fullRole(r), in.ExpectedUID, in.ExpectedVersion, in.Changes...)
		}
		var it InboxItem
		var err error
		if in.Card != "" {
			it, _, err = s.sendFromCard(r.Context(), in.Card, r.PathValue("id"), send)
		} else {
			it, err = send()
		}
		if inboxcontext.WriteReplyCodedError(w, errors.Is(err, errInboxInvalidSender),
			errors.Is(err, errInboxSenderChanged), errors.Is(err, errMailReplyTargetChanged),
			errors.Is(err, errDraftDismissed), errors.Is(err, errInboxItemDone)) || inboxcontext.ReplyGuardFrom(ctx).WriteStale(w, err) {
			return
		}
		switch {
		case errors.Is(err, errReplyTargetChanged):
			s.writeInboxSendError(w, r, "reply", r.PathValue("id"), err, it)
		case err != nil && !errors.Is(err, ledger.ErrNoItem) && !errors.Is(err, errAnswerOnly) && s.writeInboxSendError(w, r, "reply", r.PathValue("id"), err):
			// in doubt (delivered unknown), or why nothing was sent (#9125)
		case err != nil:
			inboxcontext.WriteReplyFallbackError(w, err, errors.Is(err, ledger.ErrNoItem), errors.Is(err, errAnswerOnly))
		default:
			apierr.WriteJSON(w, it)
		}
	})
	s.handle("POST /api/v1/inbox/{id}/doc/status", func(w http.ResponseWriter, r *http.Request) {
		if !inboxItemUp(s, w, r) {
			return
		}
		var in DocChange
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Ref == "" || in.Field == "" || in.Value == "" {
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.doc_change_required"))
			return
		}
		it, err := s.setDocStatus(r.Context(), r.PathValue("id"), in)
		if err != nil {
			inboxcontext.WriteDocStatusError(w, err, errors.Is(err, ledger.ErrNoItem), errors.Is(err, errNoDocRow))
			return
		}
		apierr.WriteJSON(w, it)
	})
	s.handle("POST /api/v1/inbox/refresh", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxUp(w, r) {
			return
		}
		in, err := inboxcontext.DecodeRefreshRequest(http.MaxBytesReader(w, r.Body, 8192))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := s.appCall(r.Context(), AppInbox, assistantwire.InboxCollect, in, nil); err != nil {
			s.logf("inbox: refresh: %v", err)
			inboxcontext.WriteInboxRefreshError(w, err)
			return
		}
		if all := r.URL.Query().Get("sources") == "all"; inboxcontext.IsExtensionRequest(r) {
			writeInboxFiltered(s, w, r, all, false, false, true, false, db.InboxSourceFilter{})
		} else {
			s.writeInboxList(w, r, all, false)
		}
	})
}

func writeInboxFiltered(
	s *Service, w http.ResponseWriter, r *http.Request,
	all, omitFolded, filtered, aiVisible, lean bool, filter db.InboxSourceFilter,
) {
	visCfg, providerAllowed, ok := inboxVisGate(s).FilterConfig(w, r.Context(), aiVisible)
	if !ok {
		return
	}
	r, collected := inboxview.StartList(r)
	items, asOf := s.inboxListWhere(all, func(it *InboxItem) bool {
		if (omitFolded && !it.KeepWithoutFoldedNoise()) || (filtered && !filter.Matches(it.Source, it.SourceLabel)) {
			return false
		}
		return !aiVisible || inboxVisibilityAllowedLocked(&s.inbox, it, visCfg, providerAllowed)
	})
	collected(len(items))
	if lean {
		inboxview.ReplaceItems(items, leanListed)
	}
	if s.projectInboxItems(w, r, items) {
		apierr.WriteJSON(w, inboxListResponse{AsOf: asOf, Items: items, Triage: s.inboxTriage(), AIVisible: aiVisible})
	}
}

func inboxResponseLang(w http.ResponseWriter, r *http.Request) i18n.Lang {
	return i18n.OfWriter(w).Or(i18n.FromRequest(r))
}

func inboxViewItem(it *InboxItem) inboxview.Item {
	var forward, agent string
	if it.TodoForward != nil {
		forward = it.TodoForward.TodoID
	}
	if it.Agent != nil {
		agent = it.Agent.TodoID
	}
	return inboxview.NewItem(it.ExternalPath, forward, agent).WithEntityContext(it.EntityContext())
}

func (s *Service) readInboxProjection(w http.ResponseWriter, r *http.Request, ids []string, hints inboxview.Hints) (map[string]assistantwire.InboxItemProjection, bool) {
	projected, err := inboxview.Project(r.Context(), inboxResponseLang(w, r), ids, hints, s.inboxTodoLinkReader(), inboxview.BindingsReader(s.store()), s.inboxTodoSummaries)
	if err != nil {
		s.logf("inbox: read item associations: %v", err)
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, errInboxUnavailable)
	}
	return projected, err == nil
}

func (s *Service) projectInboxItems(w http.ResponseWriter, r *http.Request, items []InboxItem, others ...*InboxItem) bool {
	if !fullRole(r) || len(items)+len(others) == 0 {
		return true
	}
	ids := make([]string, 0, len(items)+len(others))
	var hints inboxview.Hints
	capture := func(item *InboxItem) {
		ids = append(ids, item.ID)
		hints.Capture(item.ID, inboxViewItem(item))
	}
	for i := range items {
		capture(&items[i])
	}
	for _, item := range others {
		capture(item)
	}
	projected, ok := s.readInboxProjection(w, r, ids, hints)
	if !ok {
		return false
	}
	for i := range items {
		items[i].InboxItemProjection = projected[items[i].ID]
	}
	for _, item := range others {
		item.InboxItemProjection = projected[item.ID]
	}
	return true
}

var errMailReplyTargetChanged = i18n.ErrEnglish("inbox-errors.mail_target_changed")

func mailTarget(it InboxItem) *inboxMailTarget { return record.MailTargetOf(it.Mail) }

// replyInboxChecked is the direct /reply route with the mail the app saw (expected_uid / expected_version), if it gave
// one. Except for an old-App card send, a reply with a processing conversation waits for the other side.
func (s *Service) replyInboxChecked(ctx context.Context, id, text, clientID string, fromCard bool, uid *uint32, version *string, changes ...DocChange) (InboxItem, error) {
	return s.replyInboxCheckedRole(ctx, id, text, clientID, fromCard, true, uid, version, changes...)
}

func (s *Service) replyInboxCheckedRole(ctx context.Context, id, text, clientID string, fromCard, full bool, uid *uint32, version *string, changes ...DocChange) (InboxItem, error) {
	return s.replyInboxCheckedDoModeRole(ctx, id, text, clientID, fromCard, true, true, full, uid, version, changes...)
}

// replyInboxCheckedDo also serves a confirmed suggestion (file false): the target was bound when the suggestion was
// created, so a read sync that changed the item's mail cannot redirect the user's confirmation to another message.
func (s *Service) replyInboxCheckedDo(ctx context.Context, id, text, clientID string, fromCard, file bool, uid *uint32, version *string, changes ...DocChange) (InboxItem, error) {
	return s.replyInboxCheckedDoMode(ctx, id, text, clientID, fromCard, file, false, uid, version, changes...)
}

func (s *Service) replyInboxCheckedDoMode(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, uid *uint32, version *string, changes ...DocChange) (InboxItem, error) {
	return s.replyInboxCheckedDoModeRole(ctx, id, text, clientID, fromCard, file, followDirect, true, uid, version, changes...)
}

func (s *Service) replyInboxCheckedDoModeRole(ctx context.Context, id, text, clientID string, fromCard, file, followDirect, full bool, uid *uint32, version *string, changes ...DocChange) (InboxItem, error) {
	// Reroute an AI mirror before taking the collection mutex: its durable-attempt send reacquires the same mutex for the
	// frozen MailTarget. Genuine direct checked sends remain serialized with collection below.
	if out, rerouted, err := s.routeLegacyReplyConfirmation(ctx, id, text, clientID, fromCard, followDirect, full, uid, version, 0, changes); rerouted {
		return out, err
	}
	if uid == nil && version == nil {
		return s.replyInboxDoModeDirect(ctx, id, text, clientID, fromCard, file, followDirect, 0, changes...)
	}
	// Collection and checked sends must not change the target between validation and sending.
	b := &s.inbox
	b.HoldRounds()
	defer b.ReleaseRounds()
	b.Hold()
	it := b.Held().Items()[id]
	var target *inboxMailTarget
	if it != nil {
		target = record.MailTargetOf(it.Mail)
	}
	b.Release()
	if it == nil {
		return InboxItem{}, ledger.ErrNoItem
	}
	if target == nil || uid != nil && *uid != target.UID || version != nil && *version != target.Version {
		return InboxItem{}, errMailReplyTargetChanged
	}
	return s.replyInboxDoModeDirect(ctx, id, text, clientID, fromCard, file, followDirect, 0, changes...)
}

// inboxList is every open item and the newest of the recently done ones (inbox_list_done.go), newest first;
// connectors' only when all (rows stored before Source was set have none, so it is the connector block that tells).
func (s *Service) inboxList(all bool) []InboxItem {
	out, _ := s.inboxListAt(all)
	return out
}

// inboxListAt is inboxList and the moment it was read (as_of): everything listed arrived by then.
func (s *Service) inboxListAt(all bool) ([]InboxItem, time.Time) {
	if inboxMemoVerify { // tests: every list checks the bytes GET /api/v1/inbox keeps too (inbox_list_memo.go)
		s.inboxListRaw(all)
	}
	return s.inboxListWhere(all, nil)
}

// inboxListWhere is inboxListAt with only the items keep holds for (nil: all of them), an Inbox scope's
// (inbox_scope.go).
func (s *Service) inboxListWhere(all bool, keep func(*InboxItem) bool) ([]InboxItem, time.Time) {
	b := &s.inbox
	b.Hold()
	defer b.Release()
	now := time.Now()
	cutoff := now.Add(-ledger.KeepDone)
	cut := b.ListedDoneCut(cutoff, all)
	duplicates := b.larkDuplicates(cutoff, cut, all)
	out := make([]InboxItem, 0, len(b.Held().Items()))
	for _, it := range b.Held().Items() {
		if duplicates.Hidden(it.ID) || !inboxShows(it, cutoff, cut, all) || keep != nil && !keep(it) {
			continue
		}
		it.Arrived(now)
		item := it.Listed()
		linkLarkDuplicate(duplicates, &item)
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		return inboxview.CompareListRows(out[i].UpdatedAt, out[i].ID, out[j].UpdatedAt, out[j].ID) < 0
	})
	return out, now
}

func (s *Service) setInboxDone(ctx context.Context, id string, done, dismiss bool) (InboxItem, error) {
	if !done {
		s.restoreInbox(ctx, []string{id}) // done past ledger.ForgetAfter: its row comes back to be reopened (inbox_history.go)
	}
	b := &s.inbox
	w, err := b.StageDone(id, done, dismiss, time.Now())
	if err != nil {
		return InboxItem{}, err
	}
	if failed := b.SaveFilings(ctx, []*ledger.Filing{w}); failed[id] {
		return InboxItem{}, errInboxNotPersisted
	}
	if done {
		settleInboxSpawnedTodos(ctx, s, id, inboxcontext.TriggerArchived)
	}
	return b.SnapshotListedOf(w.Item()), nil
}

// ---- what the hub asks of the inbox ----

// InboxItemJSON is inbox.item: the item record for an extension's inbox_item slot.
func (s *Service) InboxItemJSON(ctx context.Context, id string) (json.RawMessage, bool) {
	if s.inboxReady(ctx) != nil {
		return nil, false
	}
	s.syncInboxMainHandoff(ctx)
	b := &s.inbox
	b.Hold()
	defer b.Release()
	it := b.Held().Items()[id]
	if it == nil {
		return nil, false
	}
	c := *it
	c.LastAlias = ""
	c.ExternalReview, c.ExternalReviewGen = nil, 0
	c.Handoffs = inboxreconcile.DetailHandoffs(it.Handoffs)
	raw, _ := json.Marshal(&c)
	return raw, true
}

// InboxForget is inbox.forget: the user deleted a source's data; its items go too, those kept only as history (done
// past ledger.ForgetAfter) included. It says how many went.
func (s *Service) InboxForget(ctx context.Context, source string) (int, error) {
	if s.inbox.ReadyForPurge(ctx) != nil {
		return 0, errInboxUnavailable
	}
	gone, err := s.inbox.ForgetSource(ctx, source)
	if err != nil || gone == 0 {
		return 0, err
	}
	s.inboxChanged(ctx, nil)
	return gone, nil
}

// inboxReport is what the hub shows of the inbox (the snapshot's inbox): the AI twin's conversations; nil while the
// inbox could not be read.
func (s *Service) inboxReport(ctx context.Context) *assistantwire.InboxReport {
	if s.inboxReady(ctx) != nil {
		return nil
	}
	b := &s.inbox
	b.Hold()
	defer b.Release()
	out := &assistantwire.InboxReport{Agents: []SessionRef{}}
	for _, it := range b.Held().Items() {
		if a := it.Agent; a != nil && a.SessionID != "" {
			out.Agents = append(out.Agents, SessionRef{MachineID: a.MachineID, SessionID: a.SessionID})
		}
	}
	sort.Slice(out.Agents, func(i, j int) bool { return out.Agents[i].SessionID < out.Agents[j].SessionID })
	return out
}

// GET /api/v1/inbox?since=<cursor> (#4740, docs/protocol/protocol.md "Inbox delta"): the items added or changed since
// the list the cursor names, and the ids gone from it, instead of the whole list.

type inboxShape struct {
	all, lean, owner, omitFolded bool
	lang                         i18n.Lang
	read                         *inboxview.Read
}

func (s inboxShape) view() inboxview.Shape {
	return inboxview.NewShape(s.all, s.lean, s.owner, s.omitFolded, s.lang)
}

// writeInboxSince answers GET /api/v1/inbox?since=: the delta from the list since names, or the whole list, either with
// the cursor of the list now. Without the memo's bytes it answers the whole list as before, with no cursor (and every
// chain whole).
func (s *Service) writeInboxSince(w http.ResponseWriter, r *http.Request, shape inboxShape, since string) {
	shape.owner, shape.lang = fullRole(r), inboxResponseLang(w, r).Or(i18n.Default)
	shape.read = inboxview.StartRead(since == "0" && shape.all && !shape.lean && !shape.omitFolded && r.URL.Query().Get("first") == "50")
	var hints inboxview.Hints
	r, collected := inboxview.StartList(r)
	raws, ids, asOf, ok := s.inboxListBytes(shape, true, &hints)
	collected(len(raws))
	if !inboxListMemoOn || !ok {
		s.writeInboxList(w, r, shape.all, shape.omitFolded)
		return
	}
	shape.read.Listed()
	if shape.owner && len(ids) != 0 && !shape.read.Projected(s.readInboxProjection(w, r, ids, hints)) {
		return
	}
	presence := s.inboxPresence(r)
	shape.read.Answer(w, s.inbox.Answered(), shape.view(), since, ids, raws, asOf, s.inboxTriageJSON(), presence)
}

// inboxSendFailures is the shared typed table (see inboxsend.Failures).
var inboxSendFailures = inboxsend.Failures

// inboxSendSentinels maps the root refusal errors to the shared classifier.
var inboxSendSentinels = inboxsend.NewSentinels(errCannotReply, errReplyTargetChanged, outboundvoice.ErrApprovedTextMismatch)

// writeInboxSendError writes err, the failure of a reply's send for item id (what: "reply", "suggestion"), when it
// is one this code words: in doubt (delivered unknown, never retryable), or a coded reason nothing went out. The
// log gets the item, the code and the request's id, never the error's words. False: err is none of them.
func (s *Service) writeInboxSendError(w http.ResponseWriter, r *http.Request, what, id string, err error, items ...InboxItem) bool {
	l := i18n.OfWriter(w)
	withItem := func(body map[string]any) map[string]any {
		if len(items) > 0 && items[0].ID != "" {
			body["item"] = items[0]
		}
		return body
	}
	if inboxsend.Doubt(err) {
		// It may have gone out: the apps say so (delivered unknown); the same reply again is not sent twice. The
		// sentence is ours: an older manager's in-doubt message carried the source's own error.
		s.logf("inbox: %s of %s may have gone out: %s (request %s)", what, id, assistantwire.CodeAssistantInDoubt, inboxRequestID(w, r))
		apierr.WriteBody(w, http.StatusBadGateway, withItem(map[string]any{"code": assistantwire.CodeAssistantInDoubt,
			"error": i18n.T(l, "rpc-errors.in_doubt"), "delivered": "unknown", "retryable": false}))
		return true
	}
	code := inboxsend.CodeOf(err, inboxSendSentinels)
	f, ok := inboxSendFailures[code]
	if !ok {
		if err != nil {
			s.logf("inbox: %s of %s failed: %T (request %s)", what, id, err, inboxRequestID(w, r))
		}
		return false
	}
	s.logf("inbox: %s of %s not sent: %s (request %s)", what, id, code, inboxRequestID(w, r))
	body := map[string]any{"code": code, "error": i18n.T(l, f.Key()), "retryable": f.Retryable(), "delivered": "none"}
	var re *rpc.Error
	if errors.As(err, &re) && len(re.Data) > 0 {
		var data struct {
			RetryAfter  int             `json:"retry_after"`
			SourceError json.RawMessage `json:"source_error"`
		}
		if json.Unmarshal(re.Data, &data) == nil {
			if data.RetryAfter > 0 {
				body["retry_after"] = data.RetryAfter
				w.Header().Set("Retry-After", strconv.Itoa(data.RetryAfter))
			}
			// Never trust a connector's reason or free-form message, even inside Data.
			envelope, _ := json.Marshal(map[string]json.RawMessage{"error": data.SourceError})
			if diagnostic := cliwire.ParseDiagnostic(envelope); diagnostic != nil {
				reason := i18n.T(l, f.Key())
				if code == assistantwire.CodeInboxSendFailed {
					reason = i18n.T(l, diagnostic.ReasonKey())
				}
				diagnostic.Reason = reason
				body["source_error"] = diagnostic
				body["error"] = reason
				if diagnostic.Code != "" {
					body["error"] = i18n.T(l, "inbox-errors.source_error_code", i18n.Args{"reason": reason, "code": diagnostic.Code})
				}
			}
		}
	}
	apierr.WriteBody(w, f.Status(), withItem(body))
	return true
}

// inboxRequestID is the request's id as the hub logs it (X-Request-Id, from the app's X-Client-Request-Id), for the
// log line that says why it failed; "-" when there is none. Only an id's characters are taken.
func inboxRequestID(w http.ResponseWriter, r *http.Request) string {
	id := w.Header().Get("X-Request-Id")
	if id == "" {
		id = r.Header.Get("X-Client-Request-Id")
	}
	if n := len(id); n < 4 || n > 64 || strings.Trim(id, "0123456789abcdefABCDEF-") != "" {
		return "-"
	}
	return id
}
