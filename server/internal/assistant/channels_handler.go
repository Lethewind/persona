package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// handlerHost is the thin root adapter for channelpace's handler flows: each
// method is a one-line delegation or the narrow book/hub boundary.
type handlerHost struct{ s *Service }
type channelInteractions struct {
	Interactions []proto.Interaction `json:"interactions"`
}

func (h handlerHost) FetchInteractions(ctx context.Context) ([]proto.Interaction, error) {
	var r channelInteractions
	err := h.s.call(ctx, DeviceAll, DeviceInteractionsList, map[string]any{}, &r)
	return r.Interactions, err
}
func (h handlerHost) LogWaiting(err error) { h.s.logf("channels: the cards waiting now: %v", err) }
func (h handlerHost) CatchUpReconcile(ixs []proto.Interaction) channelpace.CatchUpResult {
	return h.s.channels().CatchUp(ixs)
}
func (h handlerHost) TodoReport(ctx context.Context) *TodoReport { return h.s.todoReport(ctx) }
func (h handlerHost) Reannounce(ctx context.Context, ix proto.Interaction) {
	h.s.InteractionAnnounced(ctx, InteractionAnnounced{Interaction: ix})
}
func (h handlerHost) AsksCatchUp(ctx context.Context, p map[string]proto.Interaction) {
	if h.s.nativeBot(ctx) {
		h.s.larkModule().AsksCatchUp(ctx, p)
	}
}
func (h handlerHost) AskFollow(ctx context.Context, m, se string) { h.s.askFollow(ctx, m, se) }
func (h handlerHost) ForgetChannelList()                          { h.s.channels().ForgetList() }
func (h handlerHost) ForgetStatus()                               { h.s.larkModule().ForgetStatus() }
func (h handlerHost) ChatStatus(ctx context.Context) error {
	_, err := h.s.chat().Status(ctx)
	return err
}
func (h handlerHost) Logf(format string, args ...any)       { h.s.logf(format, args...) }
func (h handlerHost) RecoverAdmissions(ctx context.Context) { h.s.channels().Recover(ctx) }
func (h handlerHost) BackgroundLang() i18n.Lang             { return h.s.botLang(context.Background()) }
func (h handlerHost) ResolutionHow(l i18n.Lang, ix proto.Interaction, r proto.Resolution) string {
	return resolutionText(l, ix, r)
}
func (h handlerHost) EndedChannel(ix proto.Interaction, how string, inChat, away bool) {
	ctx := context.Background()
	if h.s.nativeBot(ctx) {
		h.s.larkModule().AskEnded(ix, how, inChat)
	}
	if away {
		h.s.channels().CardAway(ctx, ix)
		return
	}
	h.s.channels().CardEnded(ctx, channelPorts{h.s}, ix, how, inChat)
}
func (h handlerHost) BoardChanged()             { h.s.boardChanged() }
func (h handlerHost) Canonical(m string) string { return h.s.canonical(m) }
func (h handlerHost) SessionRestricted(ctx context.Context, m, sid string) bool {
	notOwner, known := h.s.notOwnerSession(ctx, m, sid)
	if !known || notOwner {
		return true
	}
	_, guest, err := h.s.guestOf(ctx, m, sid)
	return err != nil || guest
}
func (h handlerHost) ReadNodeSession(m, sid string) (bool, bool, bool) {
	row, found, err := h.s.readNodeSession(m, sid)
	return row.StartedByPersona, found, err != nil
}
func (h handlerHost) HasSubagentLaunch(ctx context.Context, m, sid string) bool {
	_, ok := h.s.lookupSubagentLink(ctx, m, sid)
	return ok
}
func (h handlerHost) ReadCustodyLaunch(ctx context.Context, m, sid string) (bool, bool, string) {
	st := h.s.custodyStore()
	if st == nil {
		return false, false, ""
	}
	row, err := st.Custody(ctx, m, sid)
	if err != nil || row == nil {
		return false, false, ""
	}
	return true, len(row.ResolvedLaunch) > 0, row.Origin
}
func (h handlerHost) ReadStartOrigin(ctx context.Context, m, sid string) (bool, bool, bool, bool) {
	o, _ := h.s.origins().Of(ctx, sid)
	return o.Noted(), o.ByStart(), o.Visitor(), o.OnMachine(m, h.s.sameMachine)
}
func (h handlerHost) StartingAssistant(m, sid string) bool {
	return h.s.startingAssistants.HasExact(m, sid)
}
func (h handlerHost) NodeOwnedFallback(m, sid string) bool {
	return h.s.channels().NodeStarted(m, sid)
}
func (s *Service) noteNodeSessionsOwned(m string, list []proto.Session) []string {
	s.channels().NodeSessions(s.canonical(m), list)
	return channelpace.StartedSessionIDs(list)
}

func (s *Service) ChannelUnbound(_ context.Context, p ChannelUnbound) error {
	if p.Channel == "" {
		return badRequest(errors.New("a channel without an id"))
	}
	return s.channels().Unbound(p.Channel)
}
func (s *Service) ChannelReceive(ctx context.Context, p ChannelReceive) error {
	m, err := channelpace.ReceiveMessage(p.Message)
	if err != nil {
		if errors.Is(err, channelpace.ErrMessageNotOwner) {
			return badRequest(errors.New(i18n.T(s.botLang(ctx), "assistant-channels_plugin.mention_owner_required")))
		}
		return badRequest(err)
	}
	admission, err := s.channels().Admit(ctx, p.Channel, m, p.Action, p.OwnerGeneration)
	if err != nil {
		return channelpace.CallError(err)
	}
	if admission == nil {
		return nil
	}
	go admission.Deliver()
	return nil
}
func (s *Service) ChannelNoted(_ context.Context, p ChannelNoted) {
	s.channels().NoteConversation(p.Channel, p.MachineID, p.SessionID)
	s.channelsChanged()
}
func (s *Service) channelReplyTools(ctx context.Context, machine, session string) ([]proto.Tool, error) {
	if channelpace.ReplyToolsHidden(machine, session, ctx.Value(asideCallerKey{}) != nil) {
		return nil, nil
	}
	anchors, err := s.channels().Anchors(ctx)
	if !channelpace.AnchorPresent(anchors, s.canonical(machine), session) {
		return nil, err
	}
	return localizedMCPTools(toolsNamed([]string{channelroute.ReplyTool}), s.toolLanguage(ctx)), nil
}
func (s *Service) toolChannelReply(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	anchors, err := s.channels().Anchors(ctx)
	if err != nil {
		return "", err
	}
	return channelpace.SendChannelReply(anchors, s.canonical(machine), session, ctx.Value(asideCallerKey{}) != nil, args,
		s.channels().AnchorHolds,
		func(c string, reply channel.SendParams, m string, cur func() bool) error {
			return s.channelSendFrom(ctx, c, reply, m, session, proto.ToneCardRef{}, cur, nil)
		},
		func(c, replyTo string) { s.channels().Replied(c, s.canonical(machine), session, replyTo) })
}
func (s *Service) InteractionAnnounced(ctx context.Context, p InteractionAnnounced) {
	if !s.channels().Announced(p.Interaction) {
		return
	}
	if s.nativeBot(ctx) {
		go s.larkModule().AskAnnounced(p.Interaction)
	}
	go channelpace.InteractionFanout(context.Background(), channelPorts{s}, p.Interaction)
	go s.taskAsks(p.Interaction)
	s.boardChanged()
}
func (s *Service) heldAnnounced(id string) {
	s.channels().HoldAnnounced(id)
	s.boardChanged()
}
func (s *Service) InteractionEnded(_ context.Context, p InteractionEnded) {
	s.channels().CardOver(p.Interaction)
	channelpace.EndedDispatch(handlerHost{s}, p.Interaction, p.Resolution)
}
func (s *Service) channelsPushed(machine, session, title, body string) {
	go s.feishuPush(machine, session, title, body)
	go s.channelPush(machine, session, title, body)
}
func (s *Service) channelsReconnected(ctx context.Context) {
	channelpace.ReconnectedFollowups(ctx, handlerHost{s}, s.channels().Following())
	go s.sweepChannelRuns()
	s.channelsCatchUp(ctx)
}
func (s *Service) channelsCatchUp(ctx context.Context) { channelpace.CatchUpFlow(ctx, handlerHost{s}) }
