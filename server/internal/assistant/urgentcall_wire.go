package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The urgent calls' side of the root package (internal/assistant/urgentcall): the component on first use, its Host,
// and the hub's call.ring, which is a method of the root's BusHub. The owner's "what counts as urgent" list in
// persona_settings stays in urgent_call_rules.go, with the settings tool's types it is built from.

// urgentcall is the Service's urgent calls' component (internal/assistant/urgentcall). A Service gets it at its first
// use, a Service a test builds as a literal too, with the loop's wake-up the Service's own field had before the move.
func (s *Service) urgentcall() *urgentcall.Component {
	if c := s.urgentcallComponent.Load(); c != nil {
		return c
	}
	s.urgentcallComponent.CompareAndSwap(nil, urgentcall.New(urgentcallHost{s, s, s}))
	return s.urgentcallComponent.Load()
}

// CallRing is call.ring: the hub rings the owner's phones once.
func (b *BusHub) CallRing(ctx context.Context, c assistantwire.CallRing) (assistantwire.CallRingResult, error) {
	res, err := buswire.Call(ctx, b.client, assistantwire.CallRingMethod, assistantwire.CallRingRequest{Call: c})
	return res, busError(err)
}

// urgentcallHost is the urgent calls' Host: the Service it forwards to, held in a field (platform_host.go says why).
type urgentcallHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ urgentcall.Host = urgentcallHost{}
var _ urgentcall.CallRinger = (*BusHub)(nil) // Ringer's type assertion fails silently (nothing rings): checked here

func (h urgentcallHost) Presence(ctx context.Context, now time.Time, itemKey string) assistantwire.UrgentCallPresence {
	h.s.fleet.mu.Lock()
	desktop := h.s.fleet.clients.DesktopActive
	h.s.fleet.mu.Unlock()
	activeRec := false
	if m := h.s.settings(ctx).MachineID; m != "" {
		activeRec, _ = h.s.meetingTurnAgentRunning(ctx, m)
	}
	return urgentcall.PresenceOf(desktop, snapshotCalendar(h.s.connectorSnapshots(ctx), now), activeRec, h.s.inboxItemHandled(itemKey), now)
}

func (h urgentcallHost) ChannelsCopied(machine string, session string, title string, body string) {
	h.s.channelsCopied(machine, session, title, body)
}

func (h urgentcallHost) ChannelsPushed(machine string, session string, title string, body string) {
	h.s.channelsPushed(machine, session, title, body)
}

func (h urgentcallHost) ExitRedacts(ctx context.Context, text string, sid string, space string) bool {
	return h.s.exitPolicy(ctx, text, sid, space).Redact
}

func (h urgentcallHost) JustMeNow(machine, sid string) bool { return h.s.justMeNow(machine, sid) }

func (h urgentcallHost) MainConversation(ctx context.Context) (machine, conversation string) {
	set := h.s.settings(ctx)
	return set.MachineID, set.Main
}

func (h urgentcallHost) NorthStarNoted() { h.s.northStar().RecordingNoted() }

func (h urgentcallHost) PendingIx(id string) (proto.Interaction, bool) { return h.s.pendingIx(id) }

func (h urgentcallHost) PushResult(ctx context.Context, n Notification) (NotifyResult, error) {
	return h.s.pushResult(withCard(ctx, cardUrgentCall), n) // every push of a call carries its card source
}

func (h urgentcallHost) RecordNotify(ctx context.Context, machine string, session string, missed string) {
	h.s.northStar().RecordNotify(ctx, machine, session, missed)
}

func (h urgentcallHost) RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string) {
	return h.s.redactedNotice(ctx, l, space)
}

func (h urgentcallHost) ReviewCallLive(ctx context.Context, c db.UrgentCall, state string, device wireids.DeviceID, now time.Time) {
	h.s.reviewCallLive(ctx, c, state, device, now)
}

func (h urgentcallHost) Ringer() urgentcall.CallRinger {
	r, _ := h.s.hub.(urgentcall.CallRinger)
	return r
}

func (h urgentcallHost) SelfSpace(ctx context.Context, self string) (string, bool) {
	return h.s.selfSpace(ctx, self)
}

func (h urgentcallHost) ToolsChanged() {
	if err := h.s.hub.Tell(assistantwire.EventToolsChanged, map[string]any{}); err != nil {
		h.s.logf("assistant: %s: %v", assistantwire.EventToolsChanged, err)
	}
}

func (h urgentcallHost) TrackRedacts(ctx context.Context, space string) bool {
	return h.s.trackPolicy(ctx, space).Redact
}

func (h urgentcallHost) WorkEvent(machine string, session string, kind string, detail map[string]any) {
	h.s.workEvent(machine, session, kind, detail)
}
