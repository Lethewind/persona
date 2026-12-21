package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/mcpwaitreport"
	"github.com/nwverse/persona/server/internal/devicewire"
)

type mcpWaitNotifier interface {
	Notify(devicewire.NodeEvent)
}

// mcpWaitContext opts in an mcp.call that asked for wait updates (Calls.Open). Only the physical devices have Notify
// (logical_devices.go): without it the call keeps the unknown fallback.
func (s *Service) mcpWaitContext(ctx context.Context, machine, callID string, enabled bool) context.Context {
	var notify func(devicewire.NodeEvent)
	if notifier, ok := s.logicalHistory().PhysicalDevices().(mcpWaitNotifier); ok {
		notify = notifier.Notify
	}
	return s.mcpWaits.Open(ctx, notify, machine, callID, enabled)
}

// mcpWaitElicitContext joins a computer.elicit to its live mcp.call (Calls.Join).
func (s *Service) mcpWaitElicitContext(ctx context.Context, callID string) context.Context {
	return s.mcpWaits.Join(ctx, callID)
}

// endMCPWait ends the mcp.call's registration (Calls.End).
func (s *Service) endMCPWait(ctx context.Context) { s.mcpWaits.End(ctx) }

// The MCP wait reporter is internal/assistant/mcpwaitreport's; its callers here keep these names.
var (
	mcpWaitParams      = mcpwaitreport.Params
	pushMCPInteraction = mcpwaitreport.PushInteraction
)
