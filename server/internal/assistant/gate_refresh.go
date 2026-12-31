package assistant

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/commandgate"
	"github.com/nwverse/persona/server/internal/assistant/feed"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) invalidateAssistantLark(ctx context.Context) (buswire.None, error) {
	if s.devs == nil {
		return buswire.None{}, nil
	}
	return buswire.None{}, commandgate.InvalidateNodes(ctx, s.devs.ConnectedNodeIDs(), func(ctx context.Context, id string) error {
		return s.nodeCall(ctx, id, assistantwire.MethodAssistantLarkInvalidate, struct{}{}, nil)
	})
}

// commandGateHost is the command gate component's Host (assistant/commandgate): the policy lives in manager.json
// (ownconfig.ReadCommandGatePolicy), and a change reaches the nodes as invalidateAssistantLark above.
type commandGateHost struct{ s *Service }

var _ commandgate.Host = commandGateHost{}

func (s *Service) sotaToolSurfaceOn(ctx context.Context) bool {
	return s.ToolSurfaceStatus(ctx).EffectiveMode == assistantwire.ToolSurfaceCompact
}

func (s *Service) ToolSurfaceStatus(ctx context.Context) assistantwire.ToolSurfaceStatus {
	return s.ToolSettings(ctx).Surface(s.commandGate.Features().ToolSurfaceMode())
}

func (s *Service) UpdateToolSurface(ctx context.Context, update assistantwire.ToolSurfaceUpdate) (assistantwire.ToolSurfaceStatus, error) {
	if s.store() == nil {
		return assistantwire.ToolSurfaceStatus{}, errors.New("no database on this hub")
	}
	_, err := s.updateSettings(ctx, func(v *Settings) error {
		return v.Tools.UseSurface(s.commandGate.Features().ToolSurfaceMode(), update)
	})
	if err == nil && update.Mode != update.ExpectedMode {
		s.mcpChanges.Notify()
		s.broadcastEvent(context.WithoutCancel(ctx), assistantwire.SettingsChangedEvent{Type: assistantwire.SettingsChangedEventType, Manager: assistantwire.ManagerID(s.id)})
	}
	return s.ToolSurfaceStatus(ctx), err
}

func (h commandGateHost) ConfigFile() string { return h.s.repositoryConfig }
func (h commandGateHost) ReadPolicy(file string) (proto.CommandGatePolicy, error) {
	return ownconfig.ReadCommandGatePolicy(file, maxSupervisionBatchMinutes)
}
func (h commandGateHost) notifyPolicyRejected(ctx context.Context, id string) bool {
	cfg, ok := h.s.savedSettings(ctx)
	if !ok || cfg.Main == "" || h.s.conversationIDAvailable(ctx, cfg.Main) != nil {
		return false
	}
	text := i18n.T(h.s.lang(ctx), "assistant-profile.command_gate_rejected")
	_, err := h.s.appendFeedOnce(ctx, feed.OwnerNoticePrefix+id, cfg.Main, feedNotice, "", noticeBody{Text: text})
	return err == nil
}
func (h commandGateHost) InvalidateLark(ctx context.Context) error {
	_, err := h.s.invalidateAssistantLark(ctx)
	return err
}
func (h commandGateHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
