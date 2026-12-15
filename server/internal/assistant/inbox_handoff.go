package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Hand to AI with write-back (docs/assistant/inbox.md "Item actions", #1194): the user hands an item to Persona's main
// conversation, which may then write back to it with inbox_suggest (item). The item keeps which conversations it was
// handed to (Handoffs); its processing conversation (Agent, Handling) is not touched, so the AI twin's sweep and
// timeouts never take the main conversation for one of its own. What the user does with a suggestion from there is
// told there (tellHandoff), not to the processing conversation. Later messages on the item are not forwarded to it.

// handoffsMax is how many hand-offs an item keeps, the latest.
const handoffsMax = 5

type handoffReq struct {
	Text         string      `json:"text"`
	ClientID     string      `json:"client_id"`
	Session      *SessionRef `json:"session"`
	Kind         string      `json:"kind"`
	Title        string      `json:"title"`
	ReusePending bool        `json:"reuse_pending,omitempty"`
	reused       *bool
	durable      bool
	markDone     bool
	targetSess   *proto.Session
	version      string
}

func (s *Service) inboxHandoffRoutes() {
	s.handle(assistantwire.RouteQueueInboxHandoff, s.queueInboxHandoff)
	s.handle("POST /api/v1/inbox/{id}/draft-agent", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) && r.Header.Get(RoleHeader) != roleExtension {
			apierr.Write(w, http.StatusForbidden, errAnswerOnly)
			return
		}
		if !s.inboxUp(w, r) {
			return
		}
		in, err := inboxcontext.DecodeDraftAgentRequest(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), inboxAgentStartWait)
		defer cancel()
		it, to, err := draftReplyWithAgent(s, ctx, r.PathValue("id"), in)
		var refused *models.PickError
		if errors.As(err, &refused) {
			apierr.Write(w, refused.Status, refused.Err)
			return
		}
		status, code, retryable, ok := inboxcontext.DraftAgentHTTPStatus(err, errors.Is(err, errNoInboxItem), errors.Is(err, errInboxItemDone), errors.Is(err, errReplyPolicyBlocked), errors.Is(err, errReplyPolicyDenied), errors.Is(err, errCannotReply))
		switch {
		case !ok:
			apierr.Call(w, err)
		case err == nil:
			apierr.WriteJSON(w, map[string]any{"item": it, "session": to})
		case code != "":
			msg := err.Error()
			if code == "inbox_item_done" {
				msg = i18n.T(i18n.OfWriter(w), "assistant-inbox.item_done")
			}
			apierr.WriteBody(w, status, map[string]any{"code": code, "error": msg, "retryable": retryable, "delivered": "none"})
		default:
			apierr.Write(w, status, err)
		}
	})
	s.handle("POST /api/v1/inbox/{id}/handoff", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxUp(w, r) {
			return
		}
		var in handoffReq
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		reused := false
		in.reused = &reused
		var mid, sid string
		if in.Session != nil {
			mid, sid = in.Session.MachineID, in.Session.SessionID
		}
		if err := taskapp.ValidateHandoffRouteInput(in.Session != nil, mid, sid, in.Kind, in.Text); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 110*time.Second) // a main conversation may have to start
		defer cancel()
		var (
			it  InboxItem
			to  SessionRef
			err error
		)
		if in.Session != nil {
			it, to, err = s.recordHandoff(ctx, r.PathValue("id"), in)
		} else {
			it, to, err = s.handOff(ctx, r.PathValue("id"), in)
		}
		switch {
		case errors.Is(err, errNoInboxItem):
			apierr.Write(w, http.StatusNotFound, err)
		case err != nil:
			apierr.Call(w, err)
		default:
			apierr.WriteJSON(w, map[string]any{"item": it, "session": to, "reused": reused})
		}
	})
}

// handOff sends the client's text, after a block naming the item, to the main conversation (or starts it with it)
// and records the hand-off. The same request again (its client id, or the item and text) sends nothing more: one
// already recorded is answered as it was. A repeat whose record was lost is dropped by session.send_once when the
// main conversation was there already; one that started it starts another.
func (s *Service) handOff(ctx context.Context, id string, in handoffReq) (InboxItem, SessionRef, error) {
	b := &s.inbox
	text := strings.TrimSpace(in.Text)
	op := inboxcontext.NormalizeClientOp(in.ClientID, "inbox handoff\n"+id+"\n"+text, validClientID, namedClientID)
	v, _ := b.handingOff.LoadOrStore(id, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	b.mu.Lock()
	it := b.items[id]
	if it == nil {
		b.handingOff.CompareAndDelete(id, mu)
		b.mu.Unlock()
		return InboxItem{}, SessionRef{}, errNoInboxItem
	}
	var promise *connectorwire.OwnerPromise
	message := it.Last
	if it.Connector != nil {
		promise = it.Connector.OwnerPromise
	}
	if promise != nil && !it.open() {
		b.mu.Unlock()
		return InboxItem{}, SessionRef{}, errSuggestionStale
	}
	b.mu.Unlock()
	if promise != nil {
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return InboxItem{}, SessionRef{}, errTodosUnavailable
		}
		if s.ownerPromiseCovered(promise, message, id) {
			return InboxItem{}, SessionRef{}, i18n.Err("assistant-owner_promise.covered")
		}
	}
	allowed, err := s.inboxVisibilityModelAllowed(ctx, it)
	if err != nil {
		return InboxItem{}, SessionRef{}, err
	}
	if !allowed {
		return InboxItem{}, SessionRef{}, errCannotReply
	}
	b.mu.Lock()
	if b.items[id] != it {
		b.mu.Unlock()
		return InboxItem{}, SessionRef{}, errNoInboxItem
	}
	if in.version != "" && in.version != inboxVersion(it) {
		b.mu.Unlock()
		return InboxItem{}, SessionRef{}, errSuggestionStale
	}
	if in.ReusePending {
		g := currentSuggestion(it)
		var gSrc string
		var gConv *SessionRef
		if g != nil {
			gSrc, gConv = g.SourceOf, g.Conversation
		}
		var aMachine, aSession string
		if it.Agent != nil {
			aMachine, aSession = it.Agent.MachineID, it.Agent.SessionID
		}
		if target, ok := inboxreconcile.ReusePendingTarget(g != nil, gSrc, suggestionReplyTarget(it), gConv, it.Agent != nil, aMachine, aSession, it.Handoffs); ok {
			out := it.listed()
			if in.reused != nil {
				*in.reused = true
			}
			b.mu.Unlock()
			return out, target, nil
		}
	}
	if h := handoffOp(it, op); h != nil {
		out, to := it.listed(), SessionRef{MachineID: h.MachineID, SessionID: h.SessionID}
		b.mu.Unlock()
		return out, to, nil
	}
	title := clip(oneLine(it.Title), 80)
	source := suggestionReplyTarget(it) // captured before I/O: a newer incoming message was not part of this request
	b.mu.Unlock()
	to, err := s.sendHandoff(ctx, prompts.RenderInboxHandoff(prompts.InboxHandoff{Language: answerLanguage(s.hello(ctx).Locale), ID: id, Title: title, Text: text}), op)
	if err != nil {
		return InboxItem{}, SessionRef{}, err
	}
	b.mu.Lock()
	b.noteHandoff(it, to, op, time.Now())
	if in.ReusePending {
		if h := handoffOp(it, op); h != nil {
			g := currentSuggestion(it)
			h.PendingSuggestion, h.SourceOf = g == nil || g.SourceOf != source, source
		}
	}
	out := it.listed()
	b.mu.Unlock()
	// No rollback: the message is in the conversation. The record stays in memory and the item's next save writes it.
	if failed := s.saveInbox(ctx, []*InboxItem{it}); failed[id] {
		s.logf("inbox: %s was handed to %s but could not be saved; the live state stays until the next save", id, short(to.SessionID))
	}
	return out, to, nil
}

// recordHandoff records a hand-off the client already sent to an Agent or conversation. It sends nothing and leaves
// the item's processing conversation and state alone. A replay answers with the originally recorded target.
func (s *Service) recordHandoff(ctx context.Context, id string, in handoffReq) (InboxItem, SessionRef, error) {
	b := &s.inbox
	to := SessionRef{MachineID: strings.TrimSpace(in.Session.MachineID), SessionID: strings.TrimSpace(in.Session.SessionID)}
	op := inboxcontext.NormalizeClientOp(in.ClientID, "inbox handoff record\n"+id+"\n"+to.MachineID+"\n"+to.SessionID+"\n"+in.Kind, validClientID, namedClientID)
	v, _ := b.handingOff.LoadOrStore(id, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	b.mu.Lock()
	it := b.items[id]
	if it == nil {
		b.handingOff.CompareAndDelete(id, mu)
		b.mu.Unlock()
		return InboxItem{}, SessionRef{}, errNoInboxItem
	}
	if h := handoffOp(it, op); h != nil {
		out, original := it.listed(), SessionRef{MachineID: h.MachineID, SessionID: h.SessionID}
		b.mu.Unlock()
		if in.durable && s.saveInbox(ctx, []*InboxItem{it})[id] {
			return InboxItem{}, SessionRef{}, errInboxNotPersisted
		}
		return out, original, nil
	}
	linkEligible := !it.VisibilityExcluded && !it.externallyRouted() && inboxTaskLinkEligible(it)
	src, itemTitle, rawURL, prov := inboxItemLinkMeta(it)
	b.mu.Unlock()

	now := time.Now().UTC()
	var linkedTodoID, linkedTitle string
	if linkEligible {
		if allowed, vErr := s.inboxVisibilityModelAllowed(ctx, it); vErr != nil || !allowed {
			linkEligible = false
		}
	}
	if linkEligible {
		linkedTodoID, linkedTitle = s.resolveAndPersistHandoffTask(ctx, id, "", in.Kind == "agent", to, in.targetSess, src, itemTitle, rawURL, prov, now)
	}

	b.mu.Lock()
	if b.items[id] != it {
		b.mu.Unlock()
		return InboxItem{}, SessionRef{}, errNoInboxItem
	}
	it.Handoffs = inboxreconcile.AppendHandoff(it.Handoffs, InboxHandoff{MachineID: to.MachineID, SessionID: to.SessionID, At: now, Op: op}, handoffsMax)
	isAgent, text := taskapp.HandoffRecordChainCopy(b.userLang(), in.Kind, in.Title)
	chainKind := ChainHandling
	if isAgent {
		chainKind = ChainAgent
	}
	if !slices.ContainsFunc(it.Chain, func(e InboxChainEntry) bool {
		return e.Kind == chainKind && e.Link != nil && e.Link.SessionID == to.SessionID
	}) {
		b.chainAdd(it, InboxChainEntry{Kind: chainKind, At: now, Text: text, Via: ViaUser,
			Link: &InboxChainLink{Type: LinkSession, MachineID: to.MachineID, SessionID: to.SessionID}})
	}
	if linkedTodoID != "" && !it.VisibilityExcluded && !it.externallyRouted() && inboxTaskLinkEligible(it) {
		b.applyHandoffTaskFollowLocked(it, linkedTodoID, linkedTitle, now, in.markDone)
	}
	out := it.listed()
	b.mu.Unlock()
	// The client already sent the hand-off. The record stays in memory and the item's next save writes it.
	if failed := s.saveInbox(ctx, []*InboxItem{it}); failed[id] {
		s.logf("inbox: %s was handed to %s but could not be saved; the live state stays until the next save", id, short(to.SessionID))
		if in.durable {
			return InboxItem{}, SessionRef{}, errInboxNotPersisted
		}
	}
	return out, to, nil
}

// sendHandoff sends text to the main conversation once per op (session.send_once, the client's message id), or
// starts the main conversation with it when there is none. The conversation it answers on an error means nothing.
func (s *Service) sendHandoff(ctx context.Context, text, op string) (SessionRef, error) {
	to, started, err := s.handoffMainConversation(ctx, text)
	if err == nil && !started {
		err = s.sendHandoffTo(ctx, to, text, op)
	}
	return to, err
}

func mainHandoffTarget(cfg Settings) SessionRef {
	return inboxreconcile.MainHandoffTarget(cfg.mainRouteMachine(), cfg.Main)
}

// handoffMainConversation opens Main if needed. firstText, when supplied, goes with the start and is not sent again.
func (s *Service) handoffMainConversation(ctx context.Context, firstText string) (SessionRef, bool, error) {
	if to := mainHandoffTarget(s.settings(ctx)); to != (SessionRef{}) {
		return to, false, nil
	}
	s.main.mu.Lock()
	defer s.main.mu.Unlock()
	if to := mainHandoffTarget(s.settings(ctx)); to != (SessionRef{}) {
		return to, false, nil
	}
	params := StartParams{Main: true}
	if firstText != "" {
		params.Text = s.withWorkspaces(ctx, firstText) // as SendParams does for follow-up messages
	}
	sess, err := s.startUserWith(ctx, params, s.startMainLocked)
	return SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID}, err == nil, err
}

// sendHandoffTo sends text to an existing assistant conversation once per op (session.send_once).
func (s *Service) sendHandoffTo(ctx context.Context, to SessionRef, text, op string) error {
	preparing := time.Now()
	s.UserSpoke(ctx, to) // unarchived, and its title the user's to keep
	params, err := s.SendParams(ctx, SendParams{MachineID: to.MachineID, SessionID: to.SessionID,
		Params: map[string]any{"session_id": to.SessionID, "text": text, "client_msg_id": op}})
	if err != nil {
		return err
	}
	launcher, _ := params["launcher"].(string)
	timed := ctx.Value(appStartTimingKey{}) != nil
	if timed {
		s.interactiveTurnTiming("send_params", launcher, preparing, nil)
	}
	started := time.Now()
	err = s.sendOnce(ctx, to.MachineID, params)
	if timed {
		s.interactiveTurnTiming("send_once", launcher, started, err)
	}
	return err
}

// noteHandoff records that the main conversation to got the item (op: the request's client id), keeping the latest
// handoffsMax, and puts it on the chain once per conversation. Under b.mu.
func (b *inboxBook) noteHandoff(it *InboxItem, to SessionRef, op string, now time.Time) {
	b.noteHandoffTarget(it, inboxHandoffTarget{MachineID: to.MachineID, SessionID: to.SessionID, Main: true}, op, now)
}

// noteHandoffTarget records that conversation target got the item (op: the request's client id), keeping the latest
// handoffsMax, and puts it on the chain once per conversation. Under b.mu.
func (b *inboxBook) noteHandoffTarget(it *InboxItem, target inboxHandoffTarget, op string, now time.Time) {
	it.Handoffs = inboxreconcile.AppendHandoff(it.Handoffs, InboxHandoff{MachineID: target.MachineID, SessionID: target.SessionID, At: now.UTC(), Op: op}, handoffsMax)
	for _, e := range it.Chain {
		if e.Kind == ChainHandling && e.Link != nil && e.Link.SessionID == target.SessionID {
			return
		}
	}
	b.chainAdd(it, InboxChainEntry{Kind: ChainHandling, At: now.UTC(),
		Text: taskapp.HandoffTargetChainText(b.userLang(), target.Main, target.Title),
		Link: &InboxChainLink{Type: LinkSession, MachineID: target.MachineID, SessionID: target.SessionID}})
}

func handoffOp(it *InboxItem, op string) *InboxHandoff {
	return inboxreconcile.HandoffByOp(it.Handoffs, op)
}

// The connector already checked the sender and exact bot identity. Keep the
// ordinary saved item and handoff ledger, but never make its receipt Needs You.
func (s *Service) handoffLarkMentions(ctx context.Context, only ...string) {
	b := &s.inbox
	go func() {
		// Wait in the worker: a scoped request must not be lost behind an older global snapshot.
		b.botHandoff.Lock()
		defer b.botHandoff.Unlock()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 110*time.Second)
		defer cancel()
		s.forwardLarkMentions(ctx, only...)
	}()
}

func (s *Service) forwardLarkMentions(ctx context.Context, only ...string) {
	b := &s.inbox
	type pending struct{ id, text, op string }
	var todo []pending
	b.mu.Lock()
	for _, it := range b.items {
		if len(only) > 0 && !slices.Contains(only, it.ID) {
			continue
		}
		if it.Source != "larkcli" || it.Kind != "bot_handoff" || !it.open() || it.Context == "" {
			continue
		}
		op := namedClientID("lark bot handoff\n" + it.ID + "\n" + it.Last)
		if handoffOp(it, op) == nil {
			todo = append(todo, pending{it.ID, prompts.RenderLarkBotHandoff(it.Context), op})
		}
	}
	b.mu.Unlock()
	slices.SortFunc(todo, func(a, b pending) int { return strings.Compare(a.id, b.id) })
	for _, p := range todo {
		if ctx.Err() != nil {
			return
		}
		if _, _, err := s.handOff(ctx, p.id, handoffReq{Text: p.text, ClientID: p.op}); err != nil {
			s.logf("inbox: bot mention %s handoff failed; retained for the next round: %v", p.id, err)
		}
	}
}

func handoffTo(it *InboxItem, sid string) *InboxHandoff {
	return inboxreconcile.HandoffTo(it.Handoffs, sid)
}

func listedHandoffs(hs []InboxHandoff) []InboxHandoff { return inboxreconcile.ListedHandoffs(hs) }

// handedItem is the item inbox_suggest's item names for conversation sid, under b.mu: the item of its own processing
// conversation, as without item (from nil), or one handed to sid (from: that conversation). A refusal is said so the
// model answers in the chat instead.
func (b *inboxBook) handedItem(id, sid string) (*InboxItem, *SessionRef, error) {
	it := b.items[id]
	var h *InboxHandoff
	if it != nil {
		h = handoffTo(it, sid)
	}
	ref, errMsg := inboxreconcile.ResolveHandedItem(id, it != nil, it != nil && it.open(), it != nil && sid != "" && it.Agent != nil && it.Agent.SessionID == sid, h)
	if errMsg != "" {
		return nil, nil, errSuggestion{errMsg}
	}
	return it, ref, nil
}

// clearDraft takes an earlier reply suggestion's mirror off the item's Agent (the old apps' draft): a hand-off
// conversation's suggestion replaced it. Under b.mu.
func clearDraft(it *InboxItem) {
	if a := it.Agent; a != nil && a.State == AgentDrafted {
		a.State, a.Draft, a.Note, a.Changes = AgentSkipped, "", "", nil
	}
}

// renderHandoffNote is a handling note for a conversation the item was handed to, wrapped to name the item.
func renderHandoffNote(n inboxNote, owner, id, title string) string {
	return renderHandoffNoteIn(n, owner, id, title, "")
}

func renderHandoffNoteIn(n inboxNote, owner, id, title, language string) string {
	return inboxcontext.RenderHandoffNote(n.Name, owner, id, title, language, n.Text, n.Context, n.Machine, n.Session, n.Edited, n.Continued)
}

// tellHandoff tells the conversation a suggestion came from what the user did with it, in the background (a request
// answers first). It is a Persona notice, not the user's words: a plain session.send without a message id, which the
// hub shows the apps as one line (prompts.ParseInjected). A failure is only logged.
func (s *Service) tellHandoff(ctx context.Context, id, title string, to SessionRef, n inboxNote) {
	ctx = context.WithoutCancel(ctx)
	go func() {
		cctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		hello := s.hello(cctx)
		b := &s.inbox
		b.mu.Lock()
		it := b.items[id]
		b.mu.Unlock()
		if it == nil {
			return
		}
		allowed, err := s.inboxVisibilityModelAllowed(cctx, it)
		if err != nil || !allowed {
			if err != nil {
				s.logf("inbox: tell %s about %s: fresh visibility: %v", short(to.SessionID), id, err)
			}
			return
		}
		text := renderHandoffNoteIn(n, inboxPromptOwner(hello), id, title, answerLanguage(hello.Locale))
		params, err := s.sendParams(cctx, SendParams{MachineID: to.MachineID, SessionID: to.SessionID,
			Params: map[string]any{"session_id": to.SessionID, "text": text}})
		if err == nil {
			err = s.call(cctx, to.MachineID, DeviceSessionSend, params, nil)
		}
		if err != nil {
			s.logf("inbox: tell %s about %s: %v", short(to.SessionID), id, err)
		}
	}()
}

// handoffStart names the item an agent_start runs for on behalf of a conversation it was handed to
// (confirmHandedAgent); inboxAgentStarted puts the started Agent on that item's chain and its session here.
type handoffStart struct {
	item, session string
}

type handoffStartKey struct{}

// handoffAgentStarted is inboxAgentStarted for an agent_start made for a hand-off conversation's suggestion: the
// chain links the sub-session; the item's processing conversation is not touched.
func (s *Service) handoffAgentStarted(hs *handoffStart, machine, session, prompt string) {
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[hs.item]
	if it == nil || !it.open() {
		return
	}
	hs.session = session
	b.chainAdd(it, InboxChainEntry{Kind: ChainAgent, At: time.Now().UTC(), Text: i18n.T(b.userLang(), "assistant-inbox_chain.agent",
		i18n.Args{"title": clip(oneLine(prompt), 40)}), Link: &InboxChainLink{Type: LinkSession, MachineID: machine, SessionID: session}})
}

// actOnHandedSuggestion is actOnSuggestion for a suggestion a conversation the event was handed to handed in
// (g.Conversation): what the user does with it is told there, never to the event's processing conversation, whose
// state stays as it is. A confirmed reply files the event as replied, as /reply does: nobody here follows the other
// side's answer. Called with b.mu held; it lets it go.
func (s *Service) actOnHandedSuggestion(ctx context.Context, it *InboxItem, g *InboxSuggestion, in suggestionReq, text string) (InboxItem, error) {
	b := &s.inbox
	now := time.Now()
	l := b.userLang()
	edited := text != g.Text
	to, title := *g.Conversation, clip(oneLine(it.Title), 80)
	it.Suggestion = nil
	if in.Action == suggestConfirm {
		it.ReplyInstruction = nil
	}
	execute := in.Action == suggestConfirm && !g.Handback && g.Kind != SuggestConclusion
	var note *inboxNote
	closed := false
	switch {
	case in.Action == suggestReject:
		it.ReplyInstruction = nil
		b.chainAdd(it, rejectedEntry(l, g.Text, now))
		note = &inboxNote{Name: prompts.NoteRejected, Text: g.Text}
	case in.Action == suggestInstruct:
		words := strings.TrimSpace(*in.Text)
		b.chainAdd(it, instructedEntry(l, words, now))
		instruction := it.Chain[len(it.Chain)-1]
		it.ReplyInstruction = &instruction
		note = &inboxNote{Name: prompts.NoteInstructed, Text: words}
	case g.Handback:
		b.chainAdd(it, confirmedEntry(l, text, edited, now))
		note = &inboxNote{Name: prompts.NoteHandback, Text: text, Edited: edited}
	case g.Kind == SuggestConclusion:
		b.chainAdd(it, confirmedEntry(l, text, false, now))
		b.file(it, now, "user")
		closed = b.closeHandling(it, "user", now) // a processing conversation still on it stops
	default:
		b.chainAdd(it, confirmedEntry(l, text, edited, now))
	}
	b.mu.Unlock()
	if !execute {
		s.saveInbox(ctx, []*InboxItem{it})
		if closed {
			s.tellSoon(ctx, it)
		}
		if note != nil {
			s.tellHandoff(ctx, it.ID, title, to, *note)
		}
		b.mu.Lock()
		out := it.listed()
		b.mu.Unlock()
		return out, nil
	}
	if g.Kind == SuggestAgent {
		return s.confirmHandedAgent(ctx, it, g, text, edited, in.StartNew, in.Readonly, to, title)
	}
	return s.confirmHandedReply(ctx, it, g, text, edited, in.ClientID, to, title)
}

// confirmHandedReply sends a hand-off conversation's confirmed reply through /reply's once-only path and files the
// event; the conversation is told it went out. A send that fails puts that on the chain.
func (s *Service) confirmHandedReply(ctx context.Context, it *InboxItem, g *InboxSuggestion, text string, edited bool, clientID string,
	to SessionRef, title string) (InboxItem, error) {
	if !validClientID(clientID) { // the same suggestion confirmed again is the same send
		clientID = namedClientID(fmt.Sprintf("suggestion\n%s\n%d", it.ID, g.Version))
	}
	var out InboxItem
	var err error
	if target := g.MailTarget; target != nil {
		out, err = s.replyInboxCheckedDo(ctx, it.ID, text, clientID, false, true, &target.UID, &target.Version, g.Changes...)
	} else if it.Mail != nil {
		err = errMailReplyTargetChanged // a pre-upgrade mail suggestion has no trustworthy target
	} else {
		out, err = s.replyInboxDoMentions(ctx, it.ID, text, clientID, false, true, activeReplyMentions(text, g.Mentions), g.Changes...)
	}
	b := &s.inbox
	if err != nil {
		b.mu.Lock()
		l := b.userLang()
		b.chainAdd(it, InboxChainEntry{Kind: ChainFailed, At: time.Now().UTC(), Text: i18n.T(l, "assistant-inbox_chain.failed"),
			Detail: i18n.T(l, "assistant-inbox_chain.failed_send")})
		out = it.listed()
		b.mu.Unlock()
		s.saveInbox(ctx, []*InboxItem{it})
		return out, err
	}
	b.mu.Lock()
	open := it.open()
	b.mu.Unlock()
	if open { // new messages came in while it was out: the reply's own save left the item as it was
		s.saveInbox(ctx, []*InboxItem{it})
	}
	s.tellHandoff(ctx, it.ID, title, to, inboxNote{Name: prompts.NoteSent, Text: text, Edited: edited})
	return out, nil
}

// confirmHandedAgent starts or continues the Agent of a hand-off conversation's confirmed suggestion;
// the chain links the sub-session.
func (s *Service) confirmHandedAgent(ctx context.Context, it *InboxItem, g *InboxSuggestion, text string, edited bool,
	startNewOverride, readonlyOverride *bool, to SessionRef, title string) (InboxItem, error) {
	hs := &handoffStart{item: it.ID}
	continued, machine, session, turnFloor, _, _, err := executeInboxAgentConfirm(ctx, s, it, g, text, to.SessionID, startNewOverride, readonlyOverride, false, s.inboxConfigFresh, hs)
	b := &s.inbox
	b.mu.Lock()
	l, now := b.userLang(), time.Now().UTC()
	switch {
	case err != nil:
		b.chainAdd(it, InboxChainEntry{Kind: ChainFailed, At: now, Text: i18n.T(l, "assistant-inbox_chain.failed"),
			Detail: inboxreconcile.FormatAgentConfirmFailureReason(l, continued, err)})
	case continued:
		b.chainAdd(it, InboxChainEntry{Kind: ChainAgent, At: now, TurnAt: turnFloor,
			Text: inboxreconcile.AgentConfirmText(l, true, text), Detail: text, Link: &InboxChainLink{Type: LinkSession, MachineID: machine, SessionID: session}})
	case hs.session == "": // the start's answer was lost on the way: the chain still says it started
		b.chainAdd(it, InboxChainEntry{Kind: ChainAgent, At: now, Text: inboxreconcile.AgentConfirmText(l, false, text)})
	default:
		session = hs.session
	}
	out := it.listed()
	b.mu.Unlock()
	s.saveInbox(ctx, []*InboxItem{it})
	if err == nil {
		s.tellHandoff(ctx, it.ID, title, to, inboxNote{Name: prompts.NoteAgentStarted, Text: text, Edited: edited,
			Machine: machine, Session: session, Continued: continued})
	}
	return out, err
}

func (b *inboxBook) agentSourceRefLocked(it *InboxItem, larkDefault int) inboxcontext.AgentSourceRef {
	switch {
	case it.Lark != nil:
		return inboxcontext.NewLarkAgentSourceRef(it.Lark.FeedID, larkItemAccount(it), larkDefault)
	case it.Doc != nil:
		return inboxcontext.NewDocAgentSourceRef(it.Doc.URL, len(it.Doc.Rows) > 0)
	case it.Moment != nil:
		return inboxcontext.NewMomentAgentSourceRef(it.Moment.PostID)
	case it.Connector != nil:
		var name, via, viaSource string
		b.srcMu.RLock()
		if v, ok := b.vias[it.Source]; ok {
			name, via, viaSource = b.names[it.Source], v.connector, v.source
		}
		b.srcMu.RUnlock()
		return inboxcontext.NewConnectorAgentSourceRef(it.Source, it.Connector.URL, it.Connector.ReplyTo, name, via, viaSource)
	case it.Mail != nil && len(it.Mail.UIDs) > 0:
		return inboxcontext.NewMailAgentSourceRef(it.Mail.AccountID, it.Mail.Mailbox, it.Mail.UIDs[len(it.Mail.UIDs)-1])
	}
	return inboxcontext.AgentSourceRef{}
}

func draftAgentLiveErrLocked(s *Service, b *inboxBook, id string, vis *assistantwire.InboxVisibilityConfig, checkVis bool) (*InboxItem, error) {
	live := b.items[id]
	switch {
	case live == nil:
		return nil, errNoInboxItem
	case !live.open():
		return nil, errInboxItemDone
	case live.VisibilityExcluded || (checkVis && (inboxVisibilityWithMembersExcludedLocked(b, live, vis) || !s.inboxVisibilityProviderAllowed(vis, live.Source))):
		return nil, errCannotReply
	}
	return live, nil
}

func draftReplyWithAgent(s *Service, ctx context.Context, id string, in inboxcontext.DraftAgentRequest) (InboxItem, SessionRef, error) {
	b := &s.inbox
	if !b.draftAgentStarting.TryBegin(id) {
		return InboxItem{}, SessionRef{}, inboxcontext.ErrDraftAgentInProgress
	}
	defer b.draftAgentStarting.End(id)
	hello := s.hello(ctx)
	language := answerLanguage(hello.Locale)
	initialCfg, policy, err := inboxDraftPolicyInit(s, ctx, id)
	if err != nil {
		return InboxItem{}, SessionRef{}, err
	}
	b.mu.Lock()
	it, gateErr := draftAgentLiveErrLocked(s, b, id, nil, false)
	if gateErr == nil && legacyReplyPolicyConfig(initialCfg.ReplyPolicy) && replyPolicyItemApplies(initialCfg.ReplyPolicy, it) {
		gateErr = replyPolicySuggestionGate(it, SuggestReply, initialCfg.ReplyPolicy)
	}
	if gateErr != nil {
		b.mu.Unlock()
		return InboxItem{}, SessionRef{}, gateErr
	}
	item, source, title := b.promptItemIn(it, language), suggestionReplyTarget(it), clip(oneLine(it.Title), 80)
	ref, styleTarget := b.agentSourceRefLocked(it, max(b.larkAccount, 1)), b.ownerStyleTargetLocked(it)
	styleTarget.TargetLang = outboundvoice.InferTargetLang(it.Context, it.Summary, it.Title, in.Instruction())
	draftSnap, policyApplied := b.richContextSnapshotLocked(it, styleTarget.KbChat), policy.appliesToItem(it)
	var policyItem replyPolicyItemData
	var existingSnap *InboxReplyPolicySnapshot
	if policyApplied {
		policyItem, existingSnap = snapshotItemForReplyPolicyLocked(it), cloneReplyPolicySnapshot(it.ReplyPolicy)
	}
	b.mu.Unlock()
	if allowed, vErr := s.inboxVisibilityModelAllowed(ctx, it); vErr != nil {
		return InboxItem{}, SessionRef{}, errReplyPolicyDenied
	} else if !allowed {
		return InboxItem{}, SessionRef{}, errCannotReply
	}
	if policyApplied {
		if _, err := s.gateReplyPolicySuggestion(ctx, policy, policyItem, existingSnap, in.Instruction()); err != nil {
			return InboxItem{}, SessionRef{}, errReplyPolicyBlocked
		}
	}
	freshCfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return InboxItem{}, SessionRef{}, errReplyPolicyDenied
	}
	freshPolicy := compileReplyPolicy(freshCfg.ReplyPolicy)
	b.mu.Lock()
	live, liveErr := draftAgentLiveErrLocked(s, b, id, freshCfg.Visibility, true)
	policyChanged := live != nil && freshPolicy.enabled && freshPolicy.appliesToItem(live) && (!policyApplied || !reflect.DeepEqual(initialCfg.ReplyPolicy, freshCfg.ReplyPolicy))
	b.mu.Unlock()
	if liveErr != nil {
		if errors.Is(liveErr, errCannotReply) {
			s.quarantineInboxVisibility(ctx, freshCfg.Visibility)
		}
		return InboxItem{}, SessionRef{}, liveErr
	}
	if policyChanged {
		return InboxItem{}, SessionRef{}, errReplyPolicyBlocked
	}
	machine, err := inboxcontext.ResolveDraftAgentMachine(in.MachineID(), s.settings(ctx).MachineID, freshCfg.Agent.Machine, func(mid string) (bool, bool) {
		d, ok := s.device(ctx, mid)
		return ok, d.Online
	})
	if err != nil {
		return InboxItem{}, SessionRef{}, err
	}
	inboxCtx := context.WithValue(ctx, models.InboxAssistantFitKey{}, true)
	sel, err := inboxcontext.ResolveDraftAgentSelection(machine, in, models.ValidPickEffort,
		func(tier, launcher, model string) (inboxcontext.DraftAgentTierPick, error) {
			p, pErr := s.models().PickTierCandidate(ctx, tier, models.TierFacts{Machine: machine, Launcher: launcher, Model: model})
			if pErr != nil {
				return inboxcontext.DraftAgentTierPick{}, pErr
			}
			return inboxcontext.NewDraftAgentTierPick(p.Name, p.Tier.Launcher, p.Tier.Model, p.Tier.Effort, p.ResolvedModel, p.Bypass), nil
		},
		func(launcher string) error {
			return s.models().ModelPickRefusal(inboxCtx, machine, launcher, s.lang(ctx), false)
		})
	if err != nil {
		return InboxItem{}, SessionRef{}, err
	}
	var extContext []prompts.ExtensionContext
	var bg *prompts.InboxDraftContext
	var style ownerstyle.Guidance
	var knowledgeDir string
	if freshCfg.Agent.ReadProfile == "" {
		extContext, _, style, _, bg = inboxDraftContextBundle(s, ctx, hello.Owner, language, in.Instruction(), styleTarget, draftSnap, freshCfg.Visibility)
		extContext = append(extContext, s.inboxMemoryContext(ctx, prompts.RenderInboxDraftInput(prompts.InboxDraftInput{Language: language, Item: item, Instruction: in.Instruction()}))...)
		knowledgeDir = s.knowledge.Dir()
	}
	prompt := inboxcontext.RenderDraftAgentPrompt(language, inboxPromptOwner(hello), id, title, item, ref, bg, s.notes(ctx), extContext, in.Instruction(), knowledgeDir, styleTarget.KbChat, style.Samples, style.Profile, style.Card, ownerstyle.NewTag, ownerstyle.NewProfileTag)
	sess, err := s.Start(inboxCtx, StartParams{
		Text: prompt, Purpose: models.PurposeAgent, Launcher: sel.Launcher(), Model: sel.Model(), Effort: sel.Effort(),
		RequireLauncher: sel.Launcher() != "", MachineID: sel.Machine(), Untitled: true, Origin: OriginInbox, OriginRef: id,
	})
	if err != nil {
		return InboxItem{}, SessionRef{}, err
	}
	s.titleFixed(sess.MachineID, sess.SessionID, time.Now(), titleInbox, title)
	if style.Tone != (proto.ToneCardRef{}) {
		s.tonecards().Spoke(sess.SessionID, style.Tone)
	}
	postCfg, postErr := s.inboxConfigFresh(ctx)
	now := time.Now().UTC()
	b.mu.Lock()
	live, liveErr = draftAgentLiveErrLocked(s, b, id, postCfg.Visibility, postErr == nil)
	if liveErr != nil {
		b.draftAgentStarting.End(id)
		b.mu.Unlock()
		go executeInboxHardBrakes(context.WithoutCancel(ctx), s, []inboxautoagent.HardBrakeTarget{
			inboxautoagent.NewHardBrakeTarget(id, "self_replied", sess.MachineID, sess.SessionID, "", ""),
		})
		if errors.Is(liveErr, errCannotReply) && postErr == nil {
			s.quarantineInboxVisibility(ctx, postCfg.Visibility)
		}
		return InboxItem{}, SessionRef{}, liveErr
	}
	live.Handoffs = inboxreconcile.AppendHandoff(live.Handoffs, InboxHandoff{
		MachineID: sess.MachineID, SessionID: sess.SessionID, At: now, PendingSuggestion: true, SourceOf: source,
	}, handoffsMax)
	b.chainAdd(live, InboxChainEntry{
		Kind: ChainHandling, At: now, Detail: clip(in.Instruction(), 200), Via: ViaUser,
		Text: inboxcontext.DraftAgentChainText(b.userLang(), sel.Tier(), cmp.Or(sess.Launcher, sel.Launcher()), cmp.Or(sess.Model, sel.Model())),
		Link: &InboxChainLink{Type: LinkSession, MachineID: sess.MachineID, SessionID: sess.SessionID},
	})
	b.draftAgentStarting.End(id)
	out := live.listed()
	b.mu.Unlock()
	if failed := s.saveInbox(ctx, []*InboxItem{live}); failed[id] {
		s.logf("inbox: %s draft agent %s started but could not be saved; the live state stays until the next save", id, short(sess.SessionID))
	}
	s.publish(ctx)
	return out, SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID}, nil
}
