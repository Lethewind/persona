package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

func claudeFastModel(model, version string, env procEnv) bool {
	return termhost.FastModel(model, version, env.FastUnavailable, env.Vertex)
}

func (n *Node) terminalSpeedPane(id, pane string) bool {
	if pane == "" || host.ParsePane(pane).Kind == host.Botmux || n.codexBlocked(id) || len(n.alsoOpenIn(id)) != 0 {
		return false
	}
	h, _ := n.hosts.Pane(pane)
	return h != nil && drivesScreen(h)
}

func (n *Node) claudeTerminalSpeedChoices(id string, m quickMeta) []proto.ServiceTier {
	env, _ := n.sessionEnv(id)
	if m.surface != transcript.SurfaceDesktop && claudeFastModel(n.shownModel(id, m.model), m.version, env) {
		return []proto.ServiceTier{{ID: "default", Name: "Standard"}, {ID: "priority", Name: "Fast"}}
	}
	return nil
}

func (n *Node) terminalSpeedAvailable(s *proto.Session) bool {
	return s.Status != proto.StatusOffline && s.Status != proto.StatusInterrupted && !s.Starting &&
		!s.IsSubagent && !s.Assistant && (s.Capabilities == nil || s.Capabilities.Send) &&
		n.terminalSpeedPane(s.SessionID, s.PaneID)
}

func (n *Node) claudeTerminalSpeedRow(s *proto.Session, m quickMeta) {
	if !n.terminalSpeedAvailable(s) {
		return
	}
	if tiers := n.claudeTerminalSpeedChoices(s.SessionID, m); len(tiers) > 0 {
		s.ServiceTiers = tiers
		if m.speed.Tier != "" {
			s.ServiceTier = m.speed.Tier
		}
	}
}

func speedUnsupported() error {
	return refusal("session_speed_unsupported", "This session does not offer the selected speed.", nil)
}

func terminalSpeedUnconfirmed() error {
	return &rpc.Error{Code: "session_speed_unconfirmed", Message: "The terminal did not confirm the speed change. Check the terminal before trying again.", Data: json.RawMessage(`{"delivered":"unknown"}`)}
}

func (n *Node) setTerminalSpeed(ctx context.Context, id, tier string) error {
	a, live := n.agent(id)
	n.mu.Lock()
	parked := n.onAgentsList[id]
	n.mu.Unlock()
	if parked || !live || n.isAssistantSession(id) || a.AgentStatus == proto.StatusOffline || a.AgentStatus == proto.StatusInterrupted {
		return speedUnsupported()
	}
	pane := a.PaneID
	if !n.terminalSpeedPane(id, pane) || n.sessionOfPane(pane) != id {
		return speedUnsupported()
	}
	switch a.Agent {
	case "codex":
		return n.setCodexTerminalSpeed(ctx, id, tier)
	case "claude":
		return n.setClaudeTerminalSpeed(ctx, id, pane, tier)
	default:
		return speedUnsupported()
	}
}

func (n *Node) setClaudeTerminalSpeed(ctx context.Context, id, pane, tier string) error {
	err := termhost.SetClaudeSpeed(claudeSpeedDeps{n: n}, ctx, id, pane, tier)
	switch {
	case errors.Is(err, termhost.ErrSpeedUnsupported):
		return speedUnsupported()
	case errors.Is(err, termhost.ErrSpeedUnconfirmed):
		return terminalSpeedUnconfirmed()
	default:
		var refused *termhost.SpeedRefused
		if errors.As(err, &refused) {
			return refusal("session_speed_refused", refused.Reason(), nil)
		}
		return err
	}
}

// claudeSpeedDeps adapts the Node seams to the termhost /fast confirmation state machine.
type claudeSpeedDeps struct{ n *Node }

var _ termhost.ClaudeSpeedDeps = claudeSpeedDeps{}

func (d claudeSpeedDeps) TranscriptPath(id string) string { return d.n.transcriptPath(id) }

func (d claudeSpeedDeps) TierAllowed(id, path string, st os.FileInfo, tier string) bool {
	m := d.n.metaNow(path, st)
	return slices.ContainsFunc(d.n.claudeTerminalSpeedChoices(id, m), func(choice proto.ServiceTier) bool {
		return choice.ID == tier
	})
}

func (d claudeSpeedDeps) CheckPaneReady(ctx context.Context, pane string) error {
	return d.n.checkPaneFor(ctx, pane, "claude", sendOpts{readBox: true, boxByCaller: true})
}

func (d claudeSpeedDeps) PlainDraftRefusal(ctx context.Context, pane string) error {
	if !d.n.plainScreen(pane) { // checkPaneFor reads the box with colors elsewhere; a plain screen's is read here
		return nil
	}
	box, err := d.n.claudeBox(ctx, pane, true)
	if err != nil {
		return err
	}
	if box.draft {
		return inputDraftRefusal("speed", box)
	}
	return nil
}

func (d claudeSpeedDeps) ReadPane(ctx context.Context, pane string) (string, error) {
	return d.n.readPane(ctx, pane, "visible", 60)
}

func (d claudeSpeedDeps) Prompt(ctx context.Context, pane, cmd string) error {
	return d.n.prompt(ctx, pane, cmd)
}
func (d claudeSpeedDeps) DeliveryRefusal(err error) error         { return deliveryRefusal(err) }
func (d claudeSpeedDeps) Uncertain(err error) error               { return uncertain(err) }
func (d claudeSpeedDeps) Typed(pane, cmd string)                  { d.n.execution().Input().Typed(pane, cmd) }
func (d claudeSpeedDeps) RefreshMeta(path string, st os.FileInfo) { d.n.metaNow(path, st) }
func (d claudeSpeedDeps) NotifySessionsSoon()                     { d.n.notifySessionsSoon() }
func (d claudeSpeedDeps) WaitTimeout() time.Duration              { return codexEffortTimeout }
func (d claudeSpeedDeps) PollInterval() time.Duration             { return modelLook }
