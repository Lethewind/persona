package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const agentCommunicationKey = "assistant.agent_communication"

// agentCommunicationLegacyTarget is deliberately not a valid oc_ chat id. Builds that predate delegation reject it
// instead of reading the otherwise empty legacy target as permission for every chat in the channel. Recipients live
// only in Delegation; this value is never used as a destination.
const agentCommunicationLegacyTarget = "agent_communication"

// agentCommunicationScope is immutable once the owner confirms its standing grant.
// An optional task narrows the exact session binding; it never authorizes another session.
type agentCommunicationScope struct {
	MachineID     string    `json:"machine_id"`
	SessionID     string    `json:"session_id"`
	TodoID        string    `json:"todo_id,omitempty"`
	Recipients    []string  `json:"recipients"`
	Topic         string    `json:"topic"`
	ExpiresAt     time.Time `json:"expires_at"`
	AllowGroups   bool      `json:"allow_groups"`
	AllowEveryone bool      `json:"allow_everyone"`
}

func checkAgentCommunicationAuthorization(g StandingAuthorization) error {
	m := g.Messages
	d := m.Delegation
	if !outboundvoice.ValidOutboundChannel(m.Channel) || !validMessageIdentity(m.Identity) || m.Scenario != "assistant_message" ||
		(m.Target != "" && m.Target != agentCommunicationLegacyTarget) ||
		g.MachineID != "" || g.Directory != "" || len(g.Actions) != 1 || g.Actions[0] != "send" || len(g.Conditions) != 0 || !g.Reversible {
		return errors.New("communication grants allow only reversible messaging with an explicit channel and identity")
	}
	if !outboundvoice.ValidOutboundToken(d.MachineID, 200) || !outboundvoice.ValidOutboundToken(d.SessionID, 200) ||
		strings.TrimSpace(d.Topic) == "" || len(d.Topic) > 1000 || d.ExpiresAt.IsZero() || len(d.Recipients) == 0 || len(d.Recipients) > 32 {
		return errors.New("communication grants need an exact machine/session, topic, deadline and 1–32 recipients")
	}
	seen := map[string]bool{}
	for _, recipient := range d.Recipients {
		if !outboundvoice.ValidOutboundTarget(recipient) || seen[recipient] {
			return errors.New("communication recipients must be unique exact identifiers")
		}
		seen[recipient] = true
	}
	return nil
}

func (s *Service) agentCommunicationEnabled(ctx context.Context) (bool, error) {
	var enabled bool
	if s.store() == nil {
		return false, nil
	}
	_, err := s.store().Setting(ctx, agentCommunicationKey, &enabled)
	return enabled, err
}

func (s *Service) setAgentCommunication(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var enabled bool
	if json.Unmarshal(raw, &enabled) != nil || string(raw) == "null" {
		return nil, errors.New("agent communication must be true or false")
	}
	before, err := s.agentCommunicationEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if before == enabled {
		return &ownChange{summary: "assistant.agent_communication is unchanged."}, nil
	}
	return &ownChange{decisionClass: "outward", cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-agent_communication.setting_change", i18n.Args{"enabled": fmt.Sprint(enabled)})
	}, apply: func(ctx context.Context) (string, error) {
		s.standingMu.Lock()
		defer s.standingMu.Unlock()
		if s.store() == nil {
			return "", errors.New("communication grants need persistent settings")
		}
		return fmt.Sprint(enabled), s.store().PutSetting(ctx, agentCommunicationKey, enabled)
	}}, nil
}

// Caller identity comes only from the authenticated MCP session. This method is
// called under standingMu, including the final check immediately before delivery.
func (s *Service) agentCommunicationGrant(ctx context.Context, machine, session, id, target string, now time.Time) (*StandingAuthorization, error) {
	enabled, err := s.agentCommunicationEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, errors.New("agent communication is disabled")
	}
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return nil, err
	}
	for _, g := range list.Authorizations {
		if g.ID != id {
			continue
		}
		if g.Messages == nil || g.Messages.Delegation == nil || checkStandingGrant(g) != nil || g.GrantedAt.IsZero() {
			break
		}
		d := g.Messages.Delegation
		if d.MachineID != machine || d.SessionID != session {
			return nil, errors.New("communication grant belongs to another Agent")
		}
		if now.Before(g.GrantedAt) || !now.Before(d.ExpiresAt) {
			return nil, errors.New("communication grant expired")
		}
		if target != "" && !slices.Contains(d.Recipients, target) {
			return nil, errors.New("recipient is outside the communication grant")
		}
		if d.TodoID != "" {
			t, found, err := s.todo(ctx, d.TodoID)
			if err != nil {
				return nil, err
			}
			if !found || t.DoneAt != nil || t.CancelledAt != nil {
				return nil, errors.New("communication grant task has ended")
			}
			// The task is an additional fence, not a replacement for the exact session: once this Agent is
			// detached or reassigned, an old, still-open task must not keep the grant usable.
			active, ok := s.openTodoOfAgent(d.MachineID, d.SessionID)
			if !ok || active.ID != d.TodoID {
				return nil, errors.New("communication grant task is no longer attached to this Agent")
			}
		}
		return &g, nil
	}
	return nil, errors.New("communication grant was revoked or does not exist")
}

func (s *Service) toolAgentCommunication(ctx context.Context, machine, session string, raw json.RawMessage) (string, error) {
	var in struct {
		Action          string                 `json:"action"`
		AuthorizationID string                 `json:"authorization_id"`
		Target          string                 `json:"target"`
		Text            string                 `json:"text"`
		Key             string                 `json:"idempotency_key"`
		Mentions        []outboundtext.Mention `json:"mentions,omitempty"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", err
	}
	if _, guest, err := s.guestOf(ctx, machine, session); err != nil || guest {
		return "", errors.New("communication grants are unavailable to guests")
	}
	if s.outboundSendBlocked(ctx, machine, session) {
		return "", errors.New("this conversation cannot use communication grants")
	}
	if in.Action == "list" {
		s.standingMu.Lock()
		defer s.standingMu.Unlock()
		list, err := s.standingAuthorizations(ctx)
		if err != nil {
			return "", err
		}
		grants := []StandingAuthorization{}
		for _, g := range list.Authorizations {
			if current, err := s.agentCommunicationGrant(ctx, machine, session, g.ID, "", time.Now()); err == nil {
				grants = append(grants, *current)
			}
		}
		b, err := json.Marshal(grants)
		return string(b), err
	}
	if in.Action != "send" && in.Action != "read" {
		return "", errors.New("action must be list, send or read")
	}
	if !outboundvoice.ValidOutboundTarget(in.Target) {
		return "", errors.New("an exact recipient is required")
	}
	s.standingMu.Lock()
	g, err := s.agentCommunicationGrant(ctx, machine, session, in.AuthorizationID, in.Target, time.Now())
	s.standingMu.Unlock()
	if err != nil {
		return "", err
	}
	if in.Action == "read" {
		// Newest page only, no cursor/history or arbitrary connector action is exposed.
		var page connectorwire.ThreadPage
		err := s.AppCall(ctx, assistantwire.AppInbox, assistantwire.InboxThreadPage,
			assistantwire.InboxThreadPageParams{Source: g.Messages.Channel, Thread: in.Target}, &page)
		if err != nil {
			return "", err
		}
		if page.Chat.ID != in.Target || (page.Chat.Kind != "dm" && !(page.Chat.Kind == "group" && g.Messages.Delegation.AllowGroups)) {
			return "", errors.New("read destination is outside the communication grant")
		}
		s.standingMu.Lock()
		defer s.standingMu.Unlock()
		current, err := s.agentCommunicationGrant(ctx, machine, session, in.AuthorizationID, in.Target, time.Now())
		if err != nil {
			return "", err
		}
		page.Messages = slices.DeleteFunc(page.Messages, func(m connectorwire.ThreadMessage) bool { return m.At.Before(current.GrantedAt) })
		// A quote carries the quoted text without its original timestamp. Do not let a new message disclose
		// something said before approval through that embedded copy; expose only the new message itself.
		for i := range page.Messages {
			page.Messages[i].ReplyTo = nil
		}
		// The Agent needs the conversation identity and new messages, not the thread's side-panel body,
		// labels, URLs, avatar or reply action.
		page.Chat = connectorwire.ThreadChat{ID: page.Chat.ID, Kind: page.Chat.Kind}
		cfg, err := s.inboxConfigFresh(ctx)
		if err != nil {
			return "", err
		}
		scope := connectorwire.OutboundChatScopeOwnerDM
		if page.Chat.Kind == "group" {
			scope = connectorwire.OutboundChatScopeGroup
		}
		if outboundvoice.TargetExcludedByVisibility(cfg.Visibility, g.Messages.Channel, g.Messages.Channel, in.Target, in.Target, page.Chat.ID, scope) {
			return "", errors.New("recipient excluded by visibility settings")
		}
		// Privacy policy may have changed while the connector read was in flight, and a visibility query may
		// outlast the grant as well. Release nothing unless both the grant and the current conversation policy
		// still allow it.
		if s.outboundSendBlocked(ctx, machine, session) {
			return "", errors.New("this conversation cannot read communication grant messages")
		}
		if _, err := s.agentCommunicationGrant(ctx, machine, session, in.AuthorizationID, in.Target, time.Now()); err != nil {
			return "", err
		}
		page.Before = ""
		b, err := json.Marshal(page)
		return string(b), err
	}
	if strings.TrimSpace(in.Key) == "" || len(in.Key) > 200 {
		return "", errors.New("a stable idempotency_key is required")
	}
	prepared, err := outboundtext.Prepare(in.Text, in.Mentions)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(prepared.WireText) == "" || len(prepared.WireText) > outboundtext.MaxMessageBytes || utf8.RuneCountInString(prepared.WireText) > 4000 || strings.ContainsRune(prepared.WireText, 0) {
		return "", errors.New("delegated message text must contain 1–4000 characters and at most 16000 bytes")
	}
	for _, m := range prepared.Bindings {
		if m.IsAll && !g.Messages.Delegation.AllowEveryone {
			return "", errors.New("communication grant does not allow everyone mentions")
		}
	}
	if s.outboundPrivacyNeedsOwner(ctx, prepared.WireText) {
		return "", errors.New("message needs separate privacy approval; communication grant cannot bypass it")
	}
	prep, err := s.prepareOutboundRequest(ctx, assistantwire.InboxOutboundPrepareParams{Channel: g.Messages.Channel, Target: in.Target, Text: prepared.EditableText, Mentions: outboundtext.PreparedMentions(prepared.Bindings), DefaultIdentity: connectorwire.OutboundIdentity(g.Messages.Identity)})
	if err != nil {
		return "", err
	}
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return "", err
	}
	if outboundvoice.AnyAliasExcludedByChats(cfg.Visibility, g.Messages.Channel, in.Target, prep.CanonicalTargets, prep.Options) {
		return "", errors.New("recipient excluded by visibility settings")
	}
	var chosen *assistantwire.InboxOutboundOption
	for i := range prep.Options {
		opt := &prep.Options[i]
		if opt.Disabled || outboundvoice.IsBotInviteOption(*opt) || string(opt.Identity) != g.Messages.Identity {
			continue
		}
		// Never authorize a connector redirect or an unclassified destination.
		if opt.DispatchTarget != "" && opt.DispatchTarget != in.Target {
			continue
		}
		resolvedTarget := strings.TrimSpace(opt.ResolvedTarget)
		if resolvedTarget != "" && resolvedTarget != in.Target {
			// A recipient may be a person's user id rather than a conversation id.
			// Only accept the unique canonical target reported by this prepare call;
			// visibility and the final transport check still use both identifiers.
			if opt.ChatScope != connectorwire.OutboundChatScopeOwnerDM || len(prep.CanonicalTargets) != 1 || prep.CanonicalTargets[0] != resolvedTarget {
				continue
			}
		}
		switch opt.ChatScope {
		case connectorwire.OutboundChatScopeGroup:
			if !g.Messages.Delegation.AllowGroups {
				continue
			}
		case connectorwire.OutboundChatScopeOwnerDM, connectorwire.OutboundChatScopeBotDM:
		default:
			continue
		}
		if outboundvoice.TargetExcludedByVisibility(cfg.Visibility, g.Messages.Channel, opt.Connector, in.Target, opt.DispatchTarget, opt.ResolvedTarget, opt.ChatScope) {
			continue
		}
		if chosen != nil {
			return "", errors.New("communication sender is ambiguous")
		}
		chosen = opt
	}
	if chosen == nil {
		return "", errors.New("no verified sender within the communication grant (group permission or identity unavailable)")
	}
	s.standingMu.Lock()
	defer s.standingMu.Unlock()
	current, err := s.agentCommunicationGrant(ctx, machine, session, in.AuthorizationID, in.Target, time.Now())
	if err != nil {
		return "", err
	}
	if s.outboundSendBlocked(ctx, machine, session) {
		return "", errors.New("this conversation cannot send outward messages")
	}
	a := outboundApproval{ID: current.ID, EventID: outboundvoice.NewOutboundEventID(), Kind: "agent_communication", Scenario: current.Messages.Delegation.Topic, Identity: current.Messages.Identity, Machine: machine, Session: session, Todo: current.Messages.Delegation.TodoID, SelectedSender: string(chosen.Key), Recipient: in.Target}
	sendID := "agent-communication:" + namedClientID(machine+"\n"+session+"\n"+in.Key)
	already, err := s.sendPreparedOutbound(ctx, chosen, g.Messages.Channel, in.Target, prepared.WireText, prepared.WireText, sendID, outboundtext.PreparedMentions(prepared.Bindings), "", false, a)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(map[string]bool{"sent": !already, "already_delivered": already})
	return string(b), err
}
