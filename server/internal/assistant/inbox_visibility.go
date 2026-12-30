package assistant

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxvisibility"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
)

// Visibility boundary bridge to internal/assistant/inboxvisibility and Inbox-side quarantine/reply checks.
func (s *Service) inboxVisibility() *inboxvisibility.Component {
	return inboxvisibility.New(inboxVisibilityHost{s, s})
}

// ownerstyle is the owner's style and tone component, made on first use for a Service a test builds as a literal too.
// The inbox's target and visibility rules stay here, beside the book they read under the inbox's lock.
func (s *Service) ownerstyle() *ownerstyle.Component {
	if c := s.ownerstyleComponent.Load(); c != nil {
		return c
	}
	s.ownerstyleComponent.CompareAndSwap(nil, assembly.NewOwnerStyle(s, s, assembly.OwnerStylePorts{
		ConversationVisibilityExcluded: s.inboxConversationVisibilityExcluded,
		InboxConfigFresh:               s.inboxConfigFresh,
		Knowledge:                      func() *knowledge.Component { return s.knowledge },
		Models:                         s.models,
		RepositoryConfig:               func() string { return s.repositoryConfig },
		VisibilityProviderAllowed:      s.inboxVisibilityProviderAllowed,
		ToneResolver:                   s.tonecards().Resolve,
	}))
	return s.ownerstyleComponent.Load()
}

type inboxVisibilityHost struct {
	platform.Base
	s *Service
}

var _ inboxvisibility.Host = inboxVisibilityHost{}

func (h inboxVisibilityHost) InboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.s.inboxConfigFresh(ctx)
}
func (h inboxVisibilityHost) IsInboxModelCall(ctx context.Context, machine, session, originHint string) bool {
	return h.s.isInboxModelCall(ctx, machine, session, originHint)
}
func (h inboxVisibilityHost) ToolPreflight(name string) bool {
	preflight, ok := h.s.ext.(interface{ InboxVisibilityPreflight(string) bool })
	return ok && preflight.InboxVisibilityPreflight(name)
}

func (h inboxVisibilityHost) ToolSource(name string) (source string, visibilityArgs, ok bool) {
	resolve, ok := h.s.ext.(interface{ InboxVisibilitySource(string) (string, bool) })
	if !ok {
		return "", false, false
	}
	source, ok = resolve.InboxVisibilitySource(name)
	return source, ok && h.s.inbox.sources.LimitsToolArgs(source), ok
}

// requiresChosenSender says whether an automatic reply to source must wait for the user to choose its sender.
func (s *Service) requiresChosenSender(source string) bool {
	return s.inbox.sources.RequiresChosenSender(source)
}

// inboxVisibilityBatchAllowed runs before pre-admission grouping can call its model, group tool, fallback or append.
// The fresh configuration is returned so candidate events from the same batch can be filtered with the same snapshot.
func (s *Service) inboxVisibilityBatchAllowed(ctx context.Context, src string, t connector.InboxThing) (assistantwire.InboxConfig, bool) {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return assistantwire.InboxConfig{}, false
	}
	if source.ThingItem(src, t).IsVisibilityExcluded(cfg.Visibility) {
		s.quarantineInboxVisibility(ctx, cfg.Visibility)
		return cfg, false
	}
	return cfg, true
}

// inboxVisibilityProviderAllowed requires positive provider support before any selected source's content reaches a
// model. The two Lark providers implement the boundary; every other source must declare it through the extension
// manager. This also protects transient dry-run items, which have no stored quarantine marker.
func (s *Service) inboxVisibilityProviderAllowed(cfg *assistantwire.InboxVisibilityConfig, source string) bool {
	if cfg == nil || !cfg.DirectChats && len(cfg.Chats) == 0 || !cfg.AppliesTo(source) {
		return true
	}
	if source == "lark" {
		return true
	}
	provider, ok := s.ext.(interface{ InboxVisibilityProvider(string) bool })
	return ok && provider.InboxVisibilityProvider(source)
}

func inboxVisGate(s *Service) inboxcontext.VisGate {
	loadCfg := func(ctx context.Context) (*assistantwire.InboxVisibilityConfig, error) {
		cfg, err := s.inboxConfigFresh(ctx)
		return cfg.Visibility, err
	}
	return inboxcontext.NewVisGate(s.inboxUp, loadCfg, s.inboxVisibilityProviders,
		func(ctx context.Context, id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) (bool, error) {
			return s.inbox.GateItemVisible(ctx, id, visCfg, allowed)
		}, errInboxUnavailable, ledger.ErrNoItem)
}

func inboxItemUp(s *Service, w http.ResponseWriter, r *http.Request) bool {
	return inboxVisGate(s).ItemUp(w, r)
}

// resolveExtRuleVis resolves the extension-rule visibility snapshot from the hub configuration. It is the root side of
// the ledger's RuleVisibility port.
func resolveExtRuleVis(ctx context.Context, s *Service, hasExt bool) (inboxcontext.RuleVisSnapshot, bool) {
	return inboxcontext.ResolveRuleVis(ctx, hasExt, func(c context.Context) (*assistantwire.InboxVisibilityConfig, error) {
		cfg, err := s.inboxConfigFresh(c)
		return cfg.Visibility, err
	}, s.inboxVisibilityProviders)
}

func inboxExtensionName(s *Service, id string, l i18n.Lang) string {
	if named, ok := s.ext.(interface {
		ExtensionDisplayName(string, i18n.Lang) string
	}); id != "" && ok {
		return inboxcontext.ExtensionLabel(named.ExtensionDisplayName(id, l))
	}
	return ""
}

// inboxVisibilityModelAllowed authorizes one item immediately before any model prompt is built from its content.
// The display cache is not an authorization input. Existing items are quarantined in the same pass; callers handling
// a not-yet-admitted item persist the excluded verdict themselves. A configuration error never permits a model read.
func (s *Service) inboxVisibilityModelAllowed(ctx context.Context, it *record.InboxItem) (bool, error) {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil || it == nil {
		return it == nil && err == nil, err
	}
	source, allowed := s.inbox.ModelVisibilityFacts(it, cfg.Visibility)
	return s.modelMayRead(ctx, cfg.Visibility, source, allowed), nil
}

// inboxRefModelAllowed authorizes the object a Ref names immediately before a model prompt is built from its content.
// The current object wins inside the ledger; a removed one is judged by the original, keeping the old removed-item
// exception. A configuration error never permits a model read.
func (s *Service) inboxRefModelAllowed(ctx context.Context, r ledger.Ref) (bool, error) {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return false, err
	}
	source, allowed := s.inbox.ModelVisibilityFor(r, cfg.Visibility)
	return s.modelMayRead(ctx, cfg.Visibility, source, allowed), nil
}

// inboxItemModelAllowed is inboxVisibilityModelAllowed for who holds only a copy of the item under id: one that left the
// inbox goes to no model.
func (s *Service) inboxItemModelAllowed(ctx context.Context, id string) (bool, error) {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return false, err
	}
	source, allowed := s.inbox.StoredVisibilityFacts(id, cfg.Visibility)
	return s.modelMayRead(ctx, cfg.Visibility, source, allowed), nil
}

func (s *Service) modelMayRead(ctx context.Context, cfg *assistantwire.InboxVisibilityConfig, source string, allowed bool) bool {
	if s.inboxVisibilityProviderAllowed(cfg, source) && allowed {
		return true
	}
	s.quarantineInboxVisibility(ctx, cfg)
	return false
}

// quarantineInboxVisibility makes the source boundary retroactive without deleting content or sent-attempt audit.
// The persistent marker also closes old suggestions and direct confirmation calls, including if a source later
// redelivers the same stored item. A matched item's unfinished handling returns to the owner in the same pass.
func (s *Service) quarantineInboxVisibility(ctx context.Context, cfg *assistantwire.InboxVisibilityConfig) {
	writes := s.inbox.QuarantineVisibility(cfg, time.Now())
	s.inbox.SaveWrites(ctx, writes, "the chat visibility quarantine")
}

// lookupInboxReplyPreview returns a bounded single-line preview for replyTo in
// target from open, non-excluded inbox items matching channel's family,
// enforcing visCfg fail-closed and breaking ties deterministically by
// UpdatedAt descending, then ID ascending.
func (s *Service) lookupInboxReplyPreview(channel, target, replyTo string, visCfg *assistantwire.InboxVisibilityConfig) string {
	return s.inbox.ReplyPreview(outboundvoice.ChannelFamily, channel, target, replyTo, visCfg)
}

func unambiguousConnectorSender(tags []connector.Tag) string {
	return inboxcontext.UnambiguousConnectorSender(tags)
}

// ownerStyleTargetLocked captures the conversation coordinates for an inbox item
// while the caller holds b.mu (takes the directory's lock, never disk or DB).
func (b *inboxBook) ownerStyleTargetLocked(it *record.InboxItem) ownerstyle.Target {
	if it == nil {
		return ownerstyle.Target{}
	}
	var todoID, larkFeed, larkSender, mailAcct, mailFrom, connThread string
	var larkGroup, larkTopic bool
	var connTags []connector.Tag
	if it.Agent != nil {
		todoID = strings.TrimSpace(it.Agent.TodoID)
	}
	if it.Lark != nil {
		larkFeed, larkSender, larkGroup, larkTopic = it.Lark.FeedID, it.Lark.SenderID, it.Lark.IsGroup, it.Lark.IsTopic
	}
	if it.Mail != nil {
		mailAcct, mailFrom = it.Mail.AccountID, it.Mail.From.Email
	}
	if it.Connector != nil {
		connThread, connTags = it.Connector.Thread, it.Connector.Tags
	}
	src, conv, contactID, account, isDirect, isBot, isGroup, _, isMail := inboxreconcile.ResolveOwnerStyleTargetFields(
		it.Source, it.Kind, it.AccountName,
		it.Lark != nil, larkFeed, larkSender, larkGroup, larkTopic,
		it.Mail != nil, mailAcct, mailFrom,
		it.Connector != nil, connThread, connTags,
		migratedConnectorID, b.sources.MessageTarget, outboundvoice.LarkChatFeed, unambiguousConnectorSender,
	)
	out := ownerstyle.Target{Source: src, Conversation: conv, KbChat: b.sources.KBChat(it), ItemID: strings.TrimSpace(it.ID), TodoID: todoID, ContactID: contactID, Account: account, IsDirect: isDirect, IsBot: isBot}
	if isMail {
		out.Chat = assistantwire.ToneChatMail
	} else if it.Lark != nil && strings.TrimSpace(it.Lark.FeedID) != "" {
		out.Chat = ownerstyle.ChatShape(!it.Lark.IsGroup, it.Lark.IsGroup, it.Lark.IsTopic)
	} else if it.Connector != nil {
		out.Chat = ownerstyle.ChatShape(it.Kind == KindDM, isGroup, false)
	}
	return out
}

type ownerStyleSessionRef struct {
	machine string
	session string
}

// inboxConversationVisibilityExcluded reports whether any stored inbox item for
// the conversation (or any item in its bidirectional MergedInto/MergedFrom/
// VisibilityContentRefs connected component) is quarantined by VisibilityExcluded,
// excluded by visCfg, active in a "Just me" private turn, or linked to a session/Todo/
// agent in an isolated/redacting space. Fails closed if inbox, noted-space, or todo
// state cannot be read.
func (s *Service) inboxConversationVisibilityExcluded(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool, visCfg *assistantwire.InboxVisibilityConfig) bool {
	if err := s.inboxReady(ctx); err != nil {
		// Fail closed on cold-start or DB read error so persisted quarantine markers are never bypassed.
		return true
	}
	todoIDs := map[string]bool{}
	if tid := strings.TrimSpace(target.TodoID); tid != "" {
		todoIDs[tid] = true
	}
	sessions := map[ownerStyleSessionRef]bool{}

	c := ownerStyleConversation(target, chats, targetIDs)
	if s.ownerStyleRelated(target.ItemID, &c, chats, visCfg, todoIDs, sessions) {
		return true
	}
	return s.ownerStyleComponentBlocked(ctx, todoIDs, sessions, false)
}

func (s *Service) ownerStyleComponentBlocked(ctx context.Context, todoIDs map[string]bool, sessions map[ownerStyleSessionRef]bool, requireKnown bool) bool {
	for ref := range sessions {
		if s.ownerStyleSessionBlocked(ctx, ref.machine, ref.session, requireKnown) {
			return true
		}
	}
	for todoID := range todoIDs {
		t, ok, err := s.todo(ctx, todoID)
		if err != nil || (ok && s.ownerStyleTodoBlocked(ctx, t)) {
			return true
		}
	}
	return false
}

// ownerStyleRelated says whether the item id or one of conversation c (nil: none), or anything merged with them, excludes the
// conversation alone, and else notes the to-dos and the sessions they are linked to.
func (s *Service) ownerStyleRelated(id string, c *source.Conversation, chats []*kb.Chat, visCfg *assistantwire.InboxVisibilityConfig, todoIDs map[string]bool, sessions map[ownerStyleSessionRef]bool) bool {
	to, excluded := s.inbox.sources.RelatedTo(id, c, visCfg, func(from string) bool {
		return ownerstyle.VisibilityApplies(visCfg, from, chats) && visCfg.DirectChats
	})
	for _, id := range to.Todos() {
		todoIDs[id] = true
	}
	for _, ref := range to.Sessions() {
		sessions[ownerStyleSessionRef{machine: ref.MachineID, session: ref.SessionID}] = true
	}
	return excluded
}

func ownerStyleConversation(target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool) source.Conversation {
	at := make([][2]string, len(chats))
	for i, c := range chats {
		at[i] = [2]string{c.SourceID, knowledge.ChatConnector(c)}
	}
	return source.NewConversation(target.Source, target.ContactID, targetIDs, at)
}

// ownerStyleSessionBlocked reports whether session sid is in an active "Just me"
// private turn or belongs to an isolated/redacting track (failing closed on store errors).
func (s *Service) ownerStyleSessionBlocked(ctx context.Context, hintMachine, sid string, requireKnown ...bool) bool {
	sid = strings.TrimSpace(sid)
	if sid == "" {
		return false
	}
	hintMachine = strings.TrimSpace(hintMachine)
	if s.sessionSpacePolicyBlocked(ctx, hintMachine, sid) {
		return true
	}
	cfg := s.settings(ctx)
	seenMachine := map[string]bool{}
	checkJustMe := func(m string) bool {
		m = s.canonical(strings.TrimSpace(m))
		if m == "" || seenMachine[m] {
			return false
		}
		seenMachine[m] = true
		return s.meetingHooks().JustMeNow(m, sid)
	}
	if checkJustMe(hintMachine) || checkJustMe(cfg.MachineID) || checkJustMe(cfg.mainRouteMachine()) || checkJustMe(s.conversationMachine(ctx, sid, "")) {
		return true
	}
	for _, d := range s.devices(ctx) {
		if checkJustMe(d.ID) {
			return true
		}
	}
	noted, err := s.readNotedSpaces(ctx, []string{sid})
	if err != nil {
		return true
	}
	if sp, known := noted[sid]; !known && len(requireKnown) > 0 && requireKnown[0] {
		session, ok := s.session(ctx, hintMachine, sid)
		return !ok || s.trackPolicy(ctx, runSpace(session)).BlocksTaskTransfer()
	} else if sp != "" {
		if pol := s.trackPolicy(ctx, sp); pol.ConfirmsOutbound() || pol.Redacts() {
			return true
		}
	}
	return false
}

// ownerStyleTodoBlocked mirrors visual_evidence.go:askPolicyBlocked across the Todo's
// own spaces, origin, supervisor, and all bound agents (including Cwd-derived spaces,
// "Just me" turns, and noted conversation spaces; store errors fail closed).
func (s *Service) ownerStyleTodoBlocked(ctx context.Context, t Todo) bool {
	hintMachine := lastAgent(t).MachineID
	if s.todoPolicyBlocked(ctx, hintMachine, t) {
		return true
	}
	if t.Origin != "" && s.ownerStyleSessionBlocked(ctx, hintMachine, t.Origin) {
		return true
	}
	if t.Supervision != nil && t.Supervision.Supervisor != "" && s.ownerStyleSessionBlocked(ctx, hintMachine, t.Supervision.Supervisor) {
		return true
	}
	for _, ag := range t.Agents {
		if ag.MachineID != "" && ag.SessionID != "" && s.meetingHooks().JustMeNow(ag.MachineID, ag.SessionID) {
			return true
		}
		if ag.Cwd != "" {
			if sp := identity.SpaceAt(ag.Cwd); sp != "" {
				if pol := s.trackPolicy(ctx, sp); pol.ConfirmsOutbound() || pol.Redacts() {
					return true
				}
			}
		}
		if ag.SessionID != "" && s.ownerStyleSessionBlocked(ctx, ag.MachineID, ag.SessionID) {
			return true
		}
	}
	return false
}

// ownerStyleHasBotInboxItem reports whether any InboxItem matching the target conversation
// or contact is classified as KindBot. Fails closed if the inbox store cannot be loaded.
func (s *Service) ownerStyleHasBotInboxItem(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool) bool {
	if err := s.inboxReady(ctx); err != nil {
		return true
	}
	return s.inbox.sources.HasBot(ownerStyleConversation(target, chats, targetIDs))
}

// ownerStyleInboxItemIDExcluded reports whether a specific inbox item (e.g. an conversationhistory.OriginInbox
// session's Ref) or any member of its merge component is visibility-excluded or linked to a
// blocked session/todo. Fails closed if the inbox store cannot be loaded.
func (s *Service) ownerStyleInboxItemIDExcluded(ctx context.Context, itemID string, visCfg *assistantwire.InboxVisibilityConfig, requireKnown ...bool) bool {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return false
	}
	if err := s.inboxReady(ctx); err != nil {
		return true
	}
	todoIDs, sessions := map[string]bool{}, map[ownerStyleSessionRef]bool{}
	excluded := s.ownerStyleRelated(itemID, nil, nil, visCfg, todoIDs, sessions)
	return excluded || s.ownerStyleComponentBlocked(ctx, todoIDs, sessions, len(requireKnown) > 0 && requireKnown[0])
}
