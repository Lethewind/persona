package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/agentswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// The agents switch's side of the root package (#7891, internal/assistant/agentswitch). The agent_switch tool (#5973)
// moves a running Claude Code agent to another launcher and goes on with it, sending the switch with apply_switch
// (agentswitch/agent_switch.go); agents_switch (#6008) moves many at once and queues the busy ones for the end of their
// turns (agentswitch/agents_switch.go). Here are the Service field's type, the component on each use, the names
// tools.go and service.go call it by, switchStopped, which root files outside the switch read too, and the Host the
// component reaches the rest of the assistant through.

// switchQueue is service.go's switchQ field: the queued switches, which the component reads and writes.
type switchQueue = agentswitch.Queue

// agentSwitch is the Service's agents switch. It holds no state but the Service's switchQ field, so each use makes it
// on that field, on a Service a test builds as a literal too.
func (s *Service) agentSwitch() *agentswitch.Component {
	return agentswitch.New(agentSwitchHost{s}, &s.switchQ)
}

// toolAgentSwitch is the agent_switch tool (tools.go).
func (s *Service) toolAgentSwitch(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	return s.agentSwitch().AgentSwitch(ctx, machine, self, args)
}

// toolAgentsSwitch is the agents_switch tool (tools.go).
func (s *Service) toolAgentsSwitch(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	return s.agentSwitch().AgentsSwitch(ctx, machine, self, args)
}

// queuedSwitchOf is the launcher session id on machine is queued to switch to, "" when none (tools.go).
func (s *Service) queuedSwitchOf(machine, id string) string {
	return s.agentSwitch().QueuedLauncher(machine, id)
}

// switchQueueListed follows machine's new session list: a queued agent whose turn ended is switched now (service.go).
func (s *Service) switchQueueListed(machine string) { s.agentSwitch().Listed(machine) }

// switchStopped: nothing runs agent c now (it stopped, or its terminal went). investigation_findings.go,
// start_auto_retry.go, supervise_duplicates.go, task_workspace_queue.go and tasks_start.go read it too.
func switchStopped(c proto.Session) bool {
	return stoppedAgent(c) || c.Status == proto.StatusOffline || c.Status == proto.StatusInterrupted
}

// agentSwitchHost is the agents switch's Host: the Service it forwards to, held in a field so that the compiler
// writes the adapter no wrapper for each of the Service's methods.
type agentSwitchHost struct{ s *Service }

var _ agentswitch.Host = agentSwitchHost{}

func (h agentSwitchHost) Store() Store                    { return h.s.archiveStore() }
func (h agentSwitchHost) Logf(format string, args ...any) { h.s.logf(format, args...) }
func (h agentSwitchHost) Call(ctx context.Context, device, method string, params, out any) error {
	return h.s.call(ctx, device, method, params, out)
}
func (h agentSwitchHost) Hello(ctx context.Context) Hello { return h.s.hello(ctx) }
func (h agentSwitchHost) Device(ctx context.Context, id string) (Device, bool) {
	return h.s.device(ctx, id)
}
func (h agentSwitchHost) DeviceList(ctx context.Context) []Device { return h.s.devices(ctx) }
func (h agentSwitchHost) Sessions(ctx context.Context, machine string) ([]proto.Session, error) {
	return h.s.sessions(ctx, machine)
}
func (h agentSwitchHost) FindAgent(ctx context.Context, machine, id string) (Device, proto.Session, error) {
	return h.s.findAgent(ctx, machine, id)
}
func (h agentSwitchHost) MachineByName(ctx context.Context, name string) (Device, bool) {
	return h.s.machineByName(ctx, name)
}
func (h agentSwitchHost) DecoratedSession(machine, sid string) (proto.Session, bool) {
	return h.s.decoratedSession(machine, sid)
}
func (h agentSwitchHost) PendingInteractions() []proto.Interaction { return h.s.pendingInteractions() }
func (h agentSwitchHost) SessionUnresolvedApproval(c proto.Session) bool {
	return h.s.sessionUnresolvedApproval(c)
}
func (h agentSwitchHost) ConfirmOutbound(ctx context.Context, machine, self, tool, text, summary string, input json.RawMessage) (bool, string, error) {
	return h.s.confirmOutbound(ctx, machine, self, tool, text, summary, input)
}
func (h agentSwitchHost) OutboundNotDone(outcome, declined, nothing string) string {
	return outboundNotDone(outcome, declined, nothing)
}
func (h agentSwitchHost) SendParams(session, text string, dismissNotice bool) map[string]any {
	return sendParams(session, text, dismissNotice)
}
func (h agentSwitchHost) ExitText(text string) bool                { return exitText(text) }
func (h agentSwitchHost) AutoContinueSource() *proto.MessageSource { return autoContinueSource() }
func (h agentSwitchHost) StoppedAgent(c proto.Session) bool        { return stoppedAgent(c) }
func (h agentSwitchHost) Stopped(c proto.Session) bool             { return switchStopped(c) }
func (h agentSwitchHost) LauncherScopeErr(ctx context.Context, machine, launcher string) error {
	return h.s.models().LauncherScopeErr(ctx, machine, launcher)
}

// SupervisedElsewhere is supervisedElsewhere's answer without the task (agent_control.go): the switch reads only
// whether a conversation other than self supervises the task agent c works for.
func (h agentSwitchHost) SupervisedElsewhere(ctx context.Context, self string, am Device, c proto.Session) (bool, error) {
	_, theirs, err := h.s.supervisedElsewhere(ctx, self, am, c)
	return theirs, err
}

// NodeReady asks the node's word of the physical devices (nodeAnnouncer), which the logical devices do not promote:
// whether this manager connects computer id, and, when it does, whether its node announced capability.
func (h agentSwitchHost) NodeReady(id, capability string) (connected, announced bool) {
	nodes, _ := h.s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	if h.s.devs == nil || nodes == nil || !h.s.devs.Has(id) {
		return false, false
	}
	return true, nodes.NodeAnnounced(id, capability)
}
