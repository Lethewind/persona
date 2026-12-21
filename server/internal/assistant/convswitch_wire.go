package assistant

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// convswitch is the Service's conversation switch book (internal/assistant/convswitch). A Service gets it at its
// first use, a Service a test builds as a literal too.
func (s *Service) convswitch() *convswitch.Component {
	if c := s.convswitchComponent.Load(); c != nil {
		return c
	}
	s.convswitchComponent.CompareAndSwap(nil, convswitch.New(convswitchHost{s, s, s},
		s.settleLimitFallbacks, s.settleMachineFallbacks, s.autoFresh().Settle))
	return s.convswitchComponent.Load()
}

// convswitchHost is the conversation switch book's Host: the Service it forwards to, held in a field (platform_host.go
// says why).
type convswitchHost struct {
	platform.Base
	platform.Routes
	s *Service
}

func (h convswitchHost) AccessibleConversationOnMachine(ctx context.Context, machine string, self string, id string) (proto.Session, error) {
	return h.s.accessibleConversationOnMachine(ctx, machine, self, id)
}

func (h convswitchHost) ConversationSwitch() convswitch.ConversationSwitch {
	st, ok := h.s.store().(logicalhistory.LogicalSwitchStore)
	if !ok {
		return nil
	}
	return logicalSwitches{h.s, st}
}

func (h convswitchHost) ConfirmOutbound(ctx context.Context, machine string, self string, tool string, text string, summary string, input json.RawMessage) (bool, string, error) {
	return h.s.confirmOutbound(ctx, machine, self, tool, text, summary, input)
}

func (h convswitchHost) ConversationSwitchBlocked(machine string, id string, row proto.Session, fresh bool) (blocked, needsYou bool) {
	v := h.s.conversationExecutionView(machine, id, row, fresh)
	return v.SwitchBlocked(), v.NeedsYou()
}

func (h convswitchHost) DirectionMachine(ctx context.Context, id string) string {
	return h.s.directionMachineNow(ctx, id)
}

func (h convswitchHost) AutoFresh() convswitch.RotationPolicy { return h.s.autoFresh() }

func (h convswitchHost) LimitFallbackStatus(ctx context.Context, item convswitch.ConversationSwitchItem, row proto.Session, fb convswitch.ConversationSwitchFallback) (valid, held bool) {
	machine, id := item.Machine, item.ConversationID
	valid = h.s.limitFallbackStillStopped(ctx, machine, id, row, fb) &&
		h.s.limitFallbackPassedOver(ctx, item.Before.Machine, item.Target.Launcher, item.Before.Model) == ""
	return valid, fb.FailedTurnAt.IsZero() && (h.s.conversationSwitchBusy(machine, id, row) || h.s.meetingTurnNow(machine, id))
}

func (h convswitchHost) HistoryWake() { h.s.historyWake() }

func (h convswitchHost) KnownSpace(ctx context.Context, self string) (string, error) {
	return h.s.knownSpace(ctx, self)
}

func (h convswitchHost) LimitRestoreNodeOffline(ctx context.Context, machine string) bool {
	return h.s.limitRestoreNodeOffline(ctx, machine)
}

// LinkDown is the hub saying the machine is offline or its node link closed (busError).
func (h convswitchHost) LinkDown(err error) bool {
	linkErr := busError(err)
	return errors.Is(linkErr, apierr.ErrOffline) || errors.Is(linkErr, rpc.ErrClosed)
}

func (h convswitchHost) LogicalChanged() { h.s.logicalHistory().LogicalChanged() }

func (h convswitchHost) MachineID(ctx context.Context) string { return h.s.settings(ctx).MachineID }

func (h convswitchHost) Models() convswitch.SwitchModels { return h.s.models() }

func (h convswitchHost) Refusal(ctx context.Context, code string) error {
	return logicalRefusal(ctx, code)
}
