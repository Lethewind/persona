package assistant

import (
	"context"
	"net/url"

	"github.com/nwverse/persona/server/internal/assistant/inboxoffer/inboxofferadapt"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// What an Inbox item offers the user now, decided here once for every client (#19151, docs/assistant/inbox.md "Item
// actions"; the rules are internal/assistant/inboxoffer's): can_reply and can_draft on every listed item, actions on its
// suggestion, and on the item's own page the hand-off presets and targets. The list's kept bytes depend on the item
// alone (inbox_list_memo.go), so the item's offers read only the item: the live reply policy, the visibility settings
// and the hub's module flags are still applied when the user acts (POST …/draft re-checks the policy; a client hides a
// mail's reply while the hub's mail module is off, as for every mail surface).

// itemOffers are what listed() writes as the item's can_reply and can_draft.
func itemOffers(it *InboxItem) assistantwire.InboxItemOffers {
	var r inboxofferadapt.Reply
	// The order the reply route tries (replyInboxDoFull): a connector's thread, the extension that took Lark over, mail.
	switch {
	case it.Connector != nil:
		r.Connector(it.Connector.CanReply)
	case migratedThread(it) != "":
		r.Thread()
	case it.Mail != nil:
		r.Mail()
	}
	if it.DoneAt != nil {
		r.Done()
	}
	if g := currentSuggestion(it); g != nil {
		r.Suggestion(g.Kind, g.Handback)
	}
	if it.VisibilityExcluded {
		r.Quarantined()
	}
	if route := listedReplyRoute(it); route != "" {
		r.Policy(route)
	}
	return r.Offers()
}

// listedReplyRoute is the reply policy's route for exactly what the item holds now: the compiled snapshot's, else the
// legacy classification's, and "" when neither was made for its current content (new messages since, or never
// classified: the draft route classifies it then).
func listedReplyRoute(it *InboxItem) string {
	if snap := it.ReplyPolicy; snap != nil && snap.Route != "" {
		if snap.ContentVersion == replyPolicyContentVersion(it) {
			return snap.Route
		}
		return ""
	}
	if it.ReplyMode != "" && it.ReplyClassifiedOf == replyPolicyContentVersion(it) {
		return it.ReplyMode
	}
	return ""
}

// suggestionOffers are what listed() writes as the suggestion's actions.
func suggestionOffers(g *InboxSuggestion) assistantwire.InboxSuggestionOffers {
	if g.TargetStale {
		return assistantwire.InboxSuggestionOffers{Actions: []assistantwire.InboxSuggestionAction{assistantwire.InboxSuggestionActionReject}}
	}
	return inboxofferadapt.Suggestion(g.Kind, g.Handback)
}

// The Inbox detail and the worker both evaluate the owning manager's current view.
func (s *Service) handoffView(ctx context.Context, cfg Settings) inboxreconcile.HandoffView {
	return inboxreconcile.NewHandoffView(s.devs, s.archivedSet, s.guestOf, func(machine string) func(*proto.Session) bool {
		background := s.backgroundMatcher(ctx, machine)
		return func(row *proto.Session) bool {
			return row.SessionID == cfg.Main || row.SessionID == cfg.BackgroundSupervisor || background.matches(row) ||
				spaceOf(*row) != "" || s.isInboxModelCall(ctx, machine, row.SessionID, row.Origin)
		}
	})
}

func (s *Service) inboxHandoffOffers(ctx context.Context, item *InboxItem, lang i18n.Lang, query url.Values) (*assistantwire.InboxHandoffOffers, inboxreconcile.UnavailableChats) {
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
