package assistant

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxoffer/inboxofferadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Hand to AI with write-back (docs/assistant/inbox.md "Item actions", #1194): the user hands an item to Persona's main
// conversation, which may then write back to it with inbox_suggest (item). The item keeps which conversations it was
// handed to (Handoffs); its processing conversation (Agent, Handling) is not touched, so the AI twin's sweep and
// timeouts never take the main conversation for one of its own. What the user does with a suggestion from there is
// told there (tellHandoff), not to the processing conversation. Later messages on the item are not forwarded to it.

type handoffReq struct {
	Text             string        `json:"text"`
	Images           []proto.Image `json:"images,omitempty"`
	ClientID         string        `json:"client_id"`
	Session          *SessionRef   `json:"session"`
	Kind             string        `json:"kind"`
	Title            string        `json:"title"`
	ReusePending     bool          `json:"reuse_pending,omitempty"`
	reused           *bool
	durable          bool
	markDone         bool
	targetSess       *proto.Session
	version          string
	reviewGeneration *uint64
}

func (s *Service) inboxHandoffRoutes() {
	s.handle(assistantwire.RouteQueueInboxHandoff, s.queueInboxHandoff)
	s.handle("POST /api/v1/inbox/{id}/draft-agent", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) && r.Header.Get(RoleHeader) != roleExtension {
			apierr.Write(w, http.StatusForbidden, errAnswerOnly)
			return
		}
		if !inboxItemUp(s, w, r) {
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
		status, code, retryable, ok := inboxcontext.DraftAgentHTTPStatus(err, errors.Is(err, ledger.ErrNoItem), errors.Is(err, record.ErrItemDone), errors.Is(err, record.ErrReplyPolicyBlocked), errors.Is(err, record.ErrReplyPolicyDenied), errors.Is(err, record.ErrCannotReply))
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
		var in handoffReq
		if !inboxItemUp(s, w, r) || !inboxcontext.DecodeHandoffBody(w, r, &in) {
			return
		}
		in.reused = new(bool)
		var mid, sid string
		if in.Session != nil {
			mid, sid = in.Session.MachineID, in.Session.SessionID
		}
		if err := taskapp.ValidateHandoffRouteInput(in.Session != nil, mid, sid, in.Kind, in.Text, len(in.Images) > 0); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if apierr.ImagesOverLimit(w, proto.HubImageLimits.For(""), len(in.Images)) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 110*time.Second) // a main conversation may have to start
		defer cancel()
		fn := s.handOff
		if in.Session != nil {
			fn = s.recordHandoff
		}
		it, to, err := fn(ctx, r.PathValue("id"), in)
		switch {
		case errors.Is(err, ledger.ErrNoItem):
			apierr.Write(w, http.StatusNotFound, err)
		case err != nil:
			apierr.Call(w, err)
		default:
			apierr.WriteJSON(w, map[string]any{"item": it, "session": to, "reused": *in.reused})
		}
	})
}

// handOff sends the client's text, after a block naming the item, to the main conversation (or starts it with it)
// and records the hand-off. The same request again (its client id, or the item and text) sends nothing more: one
// already recorded is answered as it was. A repeat whose record was lost is dropped by session.send_once when the
// main conversation was there already; one that started it starts another.
func (s *Service) handOff(ctx context.Context, id string, in handoffReq) (record.InboxItem, SessionRef, error) {
	b := &s.inbox
	text := strings.TrimSpace(in.Text)
	op := inboxcontext.NormalizeClientOp(in.ClientID, inboxcontext.HandoffOpSeed(id, text, in.Images), validClientID, namedClientID)
	v, _ := b.handingOff.LoadOrStore(id, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	start, err := b.HandoffStart(id)
	if err != nil {
		if errors.Is(err, ledger.ErrNoItem) {
			b.handingOff.CompareAndDelete(id, mu)
		}
		return record.InboxItem{}, SessionRef{}, err
	}
	r := start.Ref()
	if promise := start.Promise(); promise != nil {
		if err := s.ensureTodosLoaded(ctx); err != nil {
			return record.InboxItem{}, SessionRef{}, errTodosUnavailable
		}
		requestItems, _ := s.inbox.sources.PromiseRequestItems(start.Source(), promise)
		if s.ownerPromiseCovered(requestItems, promise, start.Message(), id) {
			return record.InboxItem{}, SessionRef{}, i18n.Err("assistant-owner_promise.covered")
		}
	}
	allowed, err := s.inboxRefModelAllowed(ctx, r)
	if err != nil {
		return record.InboxItem{}, SessionRef{}, err
	}
	if !allowed {
		return record.InboxItem{}, SessionRef{}, record.ErrCannotReply
	}
	h, err := b.BeginHandoff(r, op, ledger.NewHandoffTerms(in.version, in.reviewGeneration, in.ReusePending))
	if err != nil {
		return record.InboxItem{}, SessionRef{}, err
	}
	if to, out, reused := h.Reused(); reused {
		if in.reused != nil {
			*in.reused = true
		}
		return out, to, nil
	}
	if to, out, known := h.Known(); known {
		return out, to, nil
	}
	to, err := s.sendHandoff(ctx, prompts.RenderInboxHandoff(prompts.InboxHandoff{Language: answerLanguage(s.hello(ctx).Locale), ID: id, Title: h.Title(), Text: text}), op, in.Images...)
	if err != nil {
		return record.InboxItem{}, SessionRef{}, err
	}
	out := h.Sent(to, taskapp.HandoffTargetChainText(b.UserLang(), true, ""), in.ReusePending, time.Now())
	// No rollback: the message is in the conversation. The record stays in memory and the item's next save writes it.
	if failed := s.inbox.Save(ctx, []ledger.Ref{h.Ref()}); failed[id] {
		s.logf("inbox: %s was handed to %s but could not be saved; the live state stays until the next save", id, short(to.SessionID))
	}
	return out, to, nil
}

func (s *Service) recordHandoff(ctx context.Context, id string, in handoffReq) (record.InboxItem, SessionRef, error) {
	b := &s.inbox
	to := SessionRef{MachineID: strings.TrimSpace(in.Session.MachineID), SessionID: strings.TrimSpace(in.Session.SessionID)}
	op := inboxcontext.NormalizeClientOp(in.ClientID, "inbox handoff record\n"+id+"\n"+to.MachineID+"\n"+to.SessionID+"\n"+in.Kind, validClientID, namedClientID)
	v, _ := b.handingOff.LoadOrStore(id, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	h, err := b.RecordingHandoff(id, op, in.reviewGeneration)
	if err != nil {
		b.handingOff.CompareAndDelete(id, mu)
		return record.InboxItem{}, SessionRef{}, err
	}
	r := h.Ref()
	if original, out, known := h.Known(); known {
		if in.durable && b.Save(ctx, []ledger.Ref{r})[id] {
			return record.InboxItem{}, SessionRef{}, ledger.ErrNotPersisted
		}
		return out, original, nil
	}
	now := time.Now().UTC()
	var linked ledger.HandoffTask
	if link := h.Link(); link.Allowed() && inboxreconcile.HandoffGenerationAllowed(h.Generation(), in.reviewGeneration, in.durable) {
		if allowed, err := s.inboxRefModelAllowed(ctx, r); err == nil && allowed {
			todo, title := s.resolveAndPersistHandoffTask(ctx, id, "", in.Kind == "agent", to, in.targetSess, link.Source(), link.Title(), link.URL(), link.Provider(), now)
			linked = ledger.NewHandoffTask(todo, title, in.markDone)
		}
	}
	toAgent, text := taskapp.HandoffRecordChainCopy(b.UserLang(), in.Kind, in.Title)
	out, err := h.Recorded(to, toAgent, text, linked, in.reviewGeneration, in.durable, now)
	if err != nil {
		return record.InboxItem{}, SessionRef{}, handoffErr(err)
	}
	if failed := b.Save(ctx, []ledger.Ref{r}); failed[id] {
		s.logf("inbox: %s was handed to %s but could not be saved; the live state stays until the next save", id, short(to.SessionID))
		if in.durable {
			return record.InboxItem{}, SessionRef{}, ledger.ErrNotPersisted
		}
	}
	return out, to, nil
}

// handoffErr is what the client is told about a hand-off the item went on without.
func handoffErr(err error) error {
	if errors.Is(err, ledger.ErrHandoffStale) {
		return errStaleInboxTurn
	}
	return err
}

func handoffCapabilities() []string { return []string{assistantwire.CapabilityHandoffImages} }

func (s *Service) sendHandoff(ctx context.Context, text, op string, images ...proto.Image) (SessionRef, error) {
	to, started, err := s.handoffMainConversation(ctx, text, images...)
	if err == nil && !started {
		err = s.sendHandoffTo(ctx, to, text, op, images...)
	}
	return to, err
}

func mainHandoffTarget(cfg Settings) SessionRef {
	return inboxreconcile.MainHandoffTarget(cfg.mainRouteMachine(), cfg.Main)
}

// handoffMainConversation opens Main if needed. firstText, when supplied, goes with the start and is not sent again.
func (s *Service) handoffMainConversation(ctx context.Context, firstText string, images ...proto.Image) (SessionRef, bool, error) {
	if to := mainHandoffTarget(s.settings(ctx)); to != (SessionRef{}) {
		return to, false, nil
	}
	held := s.mainConversation().Hold()
	defer held.Release()
	if to := mainHandoffTarget(s.settings(ctx)); to != (SessionRef{}) {
		return to, false, nil
	}
	params := StartParams{Main: true, Images: images}
	if firstText != "" {
		params.Text = s.withWorkspaces(ctx, firstText) // as SendParams does for follow-up messages
	}
	sess, err := s.startUserWith(ctx, params, held.Start)
	return SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID}, err == nil, err
}

// sendHandoffTo sends text to an existing assistant conversation once per op (session.send_once).
func (s *Service) sendHandoffTo(ctx context.Context, to SessionRef, text, op string, images ...proto.Image) error {
	preparing := time.Now()
	s.UserSpoke(ctx, to) // unarchived, and its title the user's to keep
	p := inboxcontext.HandoffSendParams(to.SessionID, text, op, images)
	params, err := s.SendParams(ctx, SendParams{MachineID: to.MachineID, SessionID: to.SessionID, Params: p})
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

func handoffOp(it *record.InboxItem, op string) *InboxHandoff {
	return inboxreconcile.HandoffByOp(it.Handoffs, op)
}

// The connector already checked the sender and exact bot identity. Keep the
// ordinary saved item and handoff ledger, but never make its receipt Needs You.
func (s *Service) handoffBotMentions(ctx context.Context, only ...string) {
	b := &s.inbox
	go func() {
		// Wait in the worker: a scoped request must not be lost behind an older global snapshot.
		b.botHandoff.Lock()
		defer b.botHandoff.Unlock()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 110*time.Second)
		defer cancel()
		s.forwardBotMentions(ctx, only...)
	}()
}

func (s *Service) forwardBotMentions(ctx context.Context, only ...string) {
	s.inbox.sources.HandOverBotMentions(only, namedClientID, func(id, text, op string) bool {
		if ctx.Err() != nil {
			return false
		}
		if _, _, err := s.handOff(ctx, id, handoffReq{Text: text, ClientID: op}); err != nil {
			s.logf("inbox: bot mention %s handoff failed; retained for the next round: %v", id, err)
		}
		return true
	})
}

// renderHandoffNote is a handling note for a conversation the item was handed to, wrapped to name the item.
func renderHandoffNote(n record.InboxNote, owner, id, title string) string {
	return renderHandoffNoteIn(n, owner, id, title, "")
}

func renderHandoffNoteIn(n record.InboxNote, owner, id, title, language string) string {
	return inboxcontext.RenderHandoffNote(n.Name, owner, id, title, language, n.Text, n.Context, n.Machine, n.Session, n.Edited, n.Continued)
}

// tellHandoff tells the conversation a suggestion came from what the user did with it, in the background (a request
// answers first). It is a Persona notice, not the user's words: a plain session.send without a message id, which the
// hub shows the apps as one line (prompts.ParseInjected). A failure is only logged.
func (s *Service) tellHandoff(ctx context.Context, id, title string, to SessionRef, n record.InboxNote) {
	ctx = context.WithoutCancel(ctx)
	go func() {
		cctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		hello := s.hello(cctx)
		r, found := s.inbox.HandoffTarget(id)
		if !found {
			return
		}
		allowed, err := s.inboxRefModelAllowed(cctx, r)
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
	if s.inbox.AgentStarted(hs.item, machine, session, clip(oneLine(prompt), 40), time.Now()) {
		hs.session = session
	}
}

// confirmHandedAgent starts or continues the Agent of a hand-off conversation's confirmed suggestion;
// the chain links the sub-session.
func (s *Service) confirmHandedAgent(ctx context.Context, r ledger.Ref, g *record.InboxSuggestion, text string, edited bool,
	startNewOverride, readonlyOverride *bool, to SessionRef, title string) (record.InboxItem, error) {
	hs := &handoffStart{item: r.ID()}
	continued, machine, session, turnFloor, _, _, err := executeInboxAgentConfirm(ctx, s, r, g, text, to.SessionID, startNewOverride, readonlyOverride, false, s.inboxConfigFresh, hs)
	l, now := s.inbox.UserLang(), time.Now().UTC()
	var e *record.InboxChainEntry
	switch {
	case err != nil:
		e = &record.InboxChainEntry{Kind: ChainFailed, At: now, Text: i18n.T(l, "assistant-inbox_chain.failed"),
			Detail: inboxreconcile.FormatAgentConfirmFailureReason(l, continued, err)}
	case continued:
		e = &record.InboxChainEntry{Kind: ChainAgent, At: now, TurnAt: turnFloor,
			Text: inboxreconcile.AgentConfirmText(l, true, text), Detail: text, Link: &record.InboxChainLink{Type: LinkSession, MachineID: machine, SessionID: session}}
	case hs.session == "": // the start's answer was lost on the way: the chain still says it started
		e = &record.InboxChainEntry{Kind: ChainAgent, At: now, Text: inboxreconcile.AgentConfirmText(l, false, text)}
	default:
		session = hs.session
	}
	out := s.inbox.AddToHistory(r, e)
	s.inbox.Save(ctx, []ledger.Ref{r})
	if err == nil {
		s.tellHandoff(ctx, r.ID(), title, to, record.InboxNote{Name: prompts.NoteAgentStarted, Text: text, Edited: edited,
			Machine: machine, Session: session, Continued: continued})
	}
	return out, err
}

func (b *inboxBook) agentSourceRefLocked(it *record.InboxItem, larkDefault int) inboxcontext.AgentSourceRef {
	switch {
	case it.Lark != nil:
		return inboxcontext.NewLarkAgentSourceRef(it.Lark.FeedID, it.LarkAccount(), larkDefault)
	case it.Doc != nil:
		return inboxcontext.NewDocAgentSourceRef(it.Doc.URL, len(it.Doc.Rows) > 0)
	case it.Moment != nil:
		return inboxcontext.NewMomentAgentSourceRef(it.Moment.PostID)
	case it.Connector != nil:
		var name, via, viaSource string
		if v, ok := b.sources.Subscription(it.Source); ok {
			name, via, viaSource = b.sources.Said(it.Source), v.Connector(), v.Source()
		}
		return inboxcontext.NewConnectorAgentSourceRef(it.Source, it.Connector.URL, it.Connector.ReplyTo, name, via, viaSource)
	case it.Mail != nil && len(it.Mail.UIDs) > 0:
		return inboxcontext.NewMailAgentSourceRef(it.Mail.AccountID, it.Mail.Mailbox, it.Mail.UIDs[len(it.Mail.UIDs)-1])
	}
	return inboxcontext.AgentSourceRef{}
}

// draftable is a copy of the item when a reply may be drafted for it, held to vis when checked.
func (s *Service) draftable(id string, vis *assistantwire.InboxVisibilityConfig, checked bool) (*record.InboxItem, error) {
	it, err := s.inbox.DraftableItem(id, vis, checked)
	if err == nil && checked && !s.inboxVisibilityProviderAllowed(vis, it.Source) {
		err = record.ErrCannotReply
	}
	return &it, err
}

func draftReplyWithAgent(s *Service, ctx context.Context, id string, in inboxcontext.DraftAgentRequest) (record.InboxItem, SessionRef, error) {
	b := &s.inbox
	if !b.draftAgentStarting.TryBegin(id) {
		return record.InboxItem{}, SessionRef{}, inboxcontext.ErrDraftAgentInProgress
	}
	defer b.draftAgentStarting.End(id)
	hello := s.hello(ctx)
	language := answerLanguage(hello.Locale)
	initialCfg, policy, err := inboxDraftPolicyInit(s, ctx, id)
	if err != nil {
		return record.InboxItem{}, SessionRef{}, err
	}
	it, gateErr := s.draftable(id, nil, false)
	if gateErr == nil && inboxsend.IsLegacyReplyPolicyConfig(initialCfg.ReplyPolicy) && record.ReplyPolicyApplies(initialCfg.ReplyPolicy, it) {
		gateErr = record.ReplyPolicySuggestionGate(it, record.SuggestReply, initialCfg.ReplyPolicy)
	}
	if gateErr != nil {
		return record.InboxItem{}, SessionRef{}, gateErr
	}
	item, source, title := b.promptItemIn(it, language), record.SuggestionReplyTarget(it), clip(oneLine(it.Title), 80)
	generation := it.ExternalReviewGen
	ref, styleTarget := b.agentSourceRefLocked(it, b.larkDefault()), b.ownerStyleTargetLocked(it)
	styleTarget.TargetLang = outboundvoice.InferTargetLang(it.Context, it.Summary, it.Title, in.Instruction())
	draftSnap, policyApplied := b.richContextSnapshotLocked(it, styleTarget.KbChat), policy.AppliesTo(it)
	var policyItem record.ReplyPolicySubject
	var existingSnap *record.InboxReplyPolicySnapshot
	if policyApplied {
		policyItem, existingSnap = record.ReplyPolicySubjectOf(it), record.CloneReplyPolicySnapshot(it.ReplyPolicy)
	}
	if allowed, vErr := s.inboxVisibilityModelAllowed(ctx, it); vErr != nil {
		return record.InboxItem{}, SessionRef{}, record.ErrReplyPolicyDenied
	} else if !allowed {
		return record.InboxItem{}, SessionRef{}, record.ErrCannotReply
	}
	if _, there := b.ItemCopy(id); !there {
		// The copy does not show that the item was quarantined before it left: its text goes to no model.
		return record.InboxItem{}, SessionRef{}, ledger.ErrNoItem
	}
	if policyApplied {
		if _, err := s.gateReplyPolicySuggestion(ctx, policy, policyItem, existingSnap, in.Instruction()); err != nil {
			return record.InboxItem{}, SessionRef{}, record.ErrReplyPolicyBlocked
		}
	}
	freshCfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return record.InboxItem{}, SessionRef{}, record.ErrReplyPolicyDenied
	}
	freshPolicy := record.CompileReplyPolicy(freshCfg.ReplyPolicy)
	live, liveErr := s.draftable(id, freshCfg.Visibility, true)
	policyChanged := liveErr == nil && freshPolicy.Enabled() && freshPolicy.AppliesTo(live) && (!policyApplied || !reflect.DeepEqual(initialCfg.ReplyPolicy, freshCfg.ReplyPolicy))
	if liveErr != nil {
		if errors.Is(liveErr, record.ErrCannotReply) {
			s.quarantineInboxVisibility(ctx, freshCfg.Visibility)
		}
		return record.InboxItem{}, SessionRef{}, liveErr
	}
	if policyChanged {
		return record.InboxItem{}, SessionRef{}, record.ErrReplyPolicyBlocked
	}
	machine, err := inboxcontext.ResolveDraftAgentMachine(in.MachineID(), s.settings(ctx).MachineID, freshCfg.Agent.Machine, func(mid string) (bool, bool) {
		d, ok := s.device(ctx, mid)
		return ok, d.Online
	})
	if err != nil {
		return record.InboxItem{}, SessionRef{}, err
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
		return record.InboxItem{}, SessionRef{}, err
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
		RequireLauncher: sel.Launcher() != "", MachineID: sel.Machine(), Untitled: true, Origin: conversationhistory.OriginInbox, OriginRef: id,
	})
	if err != nil {
		return record.InboxItem{}, SessionRef{}, err
	}
	s.titleFixed(sess.MachineID, sess.SessionID, time.Now(), titleInbox, title)
	if style.Tone != (proto.ToneCardRef{}) {
		s.tonecards().Spoke(sess.SessionID, style.Tone)
	}
	postCfg, postErr := s.inboxConfigFresh(ctx)
	if postErr == nil {
		_, err = s.draftable(id, postCfg.Visibility, true)
	}
	var out record.InboxItem
	if now := time.Now().UTC(); err == nil {
		out, err = b.DraftAgentStarted(ctx, id, postCfg.Visibility, postErr == nil,
			InboxHandoff{MachineID: sess.MachineID, SessionID: sess.SessionID, At: now, PendingSuggestion: true, SourceOf: source, ReviewGeneration: generation},
			record.InboxChainEntry{Kind: ChainHandling, At: now, Detail: clip(in.Instruction(), 200), Via: ViaUser,
				Text: inboxcontext.DraftAgentChainText(b.UserLang(), sel.Tier(), cmp.Or(sess.Launcher, sel.Launcher()), cmp.Or(sess.Model, sel.Model())),
				Link: &record.InboxChainLink{Type: LinkSession, MachineID: sess.MachineID, SessionID: sess.SessionID}})
	}
	b.draftAgentStarting.End(id) // a write-back that waits for the hand-off finds it, or that there is none
	if err != nil {
		go executeInboxHardBrakes(context.WithoutCancel(ctx), s, []inboxautoagent.HardBrakeTarget{
			inboxautoagent.NewHardBrakeTarget(id, "self_replied", sess.MachineID, sess.SessionID, "", ""),
		})
		if errors.Is(err, record.ErrCannotReply) && postErr == nil {
			s.quarantineInboxVisibility(ctx, postCfg.Visibility)
		}
		return record.InboxItem{}, SessionRef{}, err
	}
	s.publish(ctx)
	return out, SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID}, nil
}

// A hand-off conversation's write-back as a card in that conversation (#5932, docs/assistant/inbox.md "Item actions"):
// when the conversation an item was handed to hands in a reply or a conclusion, the user sees it where they are
// talking, not only on the item. The card is a snapshot of the suggestion as it was handed in; the item stays the one
// home of the pending request: the apps read the item to tell whether the card can still be sent (its suggestion is
// still this version from this conversation) or how it ended (sent, filed, replaced), and confirm it through
// POST /api/v1/inbox/{id}/suggestion like the item's own card. Nothing is patched into the card afterwards, and it
// is not counted in Needs you: the item is.

// feedInboxSuggestion is the card's feed kind; ref: the inbox item id; body: handoffCard. Apps that do not know it
// draw nothing for it.
const feedInboxSuggestion = "inbox_suggestion"

// handoffCard is what the card shows: the suggestion and enough of the item to draw it without the item.
type handoffCard struct {
	Version  int                `json:"version"`
	Kind     string             `json:"kind"`              // reply | conclusion
	Outcome  string             `json:"outcome,omitempty"` // a conclusion's: fyi | done
	Text     string             `json:"text"`
	Mentions []InboxMention     `json:"mentions,omitempty"`
	Note     string             `json:"note,omitempty"`
	Recap    string             `json:"recap,omitempty"`
	Title    string             `json:"title"`
	Source   string             `json:"source"`
	Account  string             `json:"account,omitempty"`
	Sender   string             `json:"sender,omitempty"`
	Card     *proto.PendingCard `json:"card,omitempty"` // what it asks (#24104); its buttons: the suggestion's offers
}

// handoffCardOf is the card for suggestion g handed in from a conversation the item was handed to, with a
// conclusion's outcome; nil for one that gets none (an Agent to start, a handback: the item's page asks those).
// Under b.mu.
func handoffCardOf(it *record.InboxItem, g *record.InboxSuggestion, outcome string) *handoffCard {
	switch {
	case g == nil || g.Conversation == nil || g.Handback:
		return nil
	case g.Kind == record.SuggestReply:
		outcome = ""
	case g.Kind != SuggestConclusion:
		return nil
	}
	return &handoffCard{Version: g.Version, Kind: g.Kind, Outcome: outcome, Text: g.Text, Mentions: slices.Clone(g.Mentions),
		Note: g.Note, Recap: it.Recap, Title: clip(oneLine(it.Title), 200), Source: it.Source, Account: it.AccountName, Sender: it.Sender, Card: proto.WriteBackCard()}
}

// postHandoffCard puts the card for item itemID into the conversation it came from. A failure is only logged: the
// suggestion is on the item either way.
func (s *Service) postHandoffCard(ctx context.Context, to SessionRef, itemID string, card handoffCard) {
	if _, err := s.appendFeedAt(ctx, to.SessionID, feedInboxSuggestion, itemID, card, time.Now()); err != nil {
		s.logf("inbox %s: card in %s: %v", itemID, short(to.SessionID), err)
	}
}

// The Inbox detail and the worker both evaluate the owning manager's current view.
func (s *Service) handoffView(ctx context.Context, cfg Settings) inboxreconcile.HandoffView {
	return inboxreconcile.NewHandoffView(s.devs, s.archive().Machines, s.guestOf, func(machine string) func(*proto.Session) bool {
		background := s.backgroundMatcher(ctx, machine)
		return func(row *proto.Session) bool {
			return row.SessionID == cfg.Main || row.SessionID == cfg.BackgroundSupervisor || background.matches(row) ||
				spaceOf(*row) != "" || s.isInboxModelCall(ctx, machine, row.SessionID, row.Origin)
		}
	})
}

func (s *Service) inboxHandoffOffers(ctx context.Context, item *record.InboxItem, lang i18n.Lang, query url.Values) (*assistantwire.InboxHandoffOffers, inboxreconcile.UnavailableChats) {
	var exclude *SessionRef
	if item.Agent != nil {
		exclude = &SessionRef{MachineID: item.Agent.MachineID, SessionID: item.Agent.SessionID}
	}
	all := query.Get("handoff_conversations") == "all"
	h, unavailable := s.collectHandoffTargets(ctx, s.settings(ctx), exclude, all && query.Get("handoff_resume") == "1")
	out := h.Offers(string(lang), all)
	return &out, unavailable
}

func (s *Service) collectHandoffTargets(ctx context.Context, cfg Settings, exclude *SessionRef, picker bool) (inboxofferadapt.Handoff, inboxreconcile.UnavailableChats) {
	var h inboxofferadapt.Handoff
	unavailable := s.handoffView(ctx, cfg).Targets(ctx, &h, exclude, picker, s.sameMachine, s.hiddenByDirectory, s.isGuest, func(id string) []proto.Session {
		return s.deletionRows(ctx, id, s.decorated(id), false)
	})
	return h, unavailable
}
