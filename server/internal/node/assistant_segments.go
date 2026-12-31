package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/steerrest"
	"github.com/nwverse/persona/server/internal/proto"
)

type workspaceRuntimeKey struct{}

func (n *Node) workspaceRuntime(h *runtimeConn, launcher string) bool {
	return h != nil && agy.IsBuiltinRuntimeLauncher(h.id(), launcher) && h.agent() == launcher && h.assistant() && !h.isDaemon() && !h.remoteAgent() && (n.isBuiltinAgyRuntime(h) || h.localAgyRuntime())
}

// recordSegmentInput records a positively accepted logical client_msg_id on
// sessionID so assistant.segment.input can reconcile a lost RPC reply without
// tagging relay or internal transcript items as owner messages.
func (n *Node) recordSegmentInput(sessionID, clientMsgID string) {
	if sessionID == "" || clientMsgID == "" {
		return
	}
	n.assistantExec().Segments().Record(sessionID, clientMsgID)
	if n.state != nil {
		n.state.RememberSegmentInput(sessionID, clientMsgID)
	}
}

func (n *Node) segmentInputAccepted(sessionID, clientMsgID string) bool {
	if sessionID == "" || clientMsgID == "" {
		return false
	}
	if n.assistantExec().Segments().Accepted(sessionID, clientMsgID) {
		return true
	}
	if n.state != nil {
		if st, ok := n.state.Get(sessionID); ok && slices.Contains(st.SegmentInputs(), clientMsgID) {
			return true
		}
	}
	return false
}

// flushSegmentInputs folds receipts accepted before state.load completed into
// loaded session records so they are persisted via state.put.
func (n *Node) flushSegmentInputs() {
	if n.state == nil {
		return
	}
	pending := n.assistantExec().Segments().Snapshot()
	for sid, ids := range pending {
		n.state.MergeSegmentInputs(sid, ids)
	}
}

func (n *Node) assistantSegment(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var p map[string]any
	if json.Unmarshal(raw, &p) != nil {
		return nil, errors.New("invalid segment parameters")
	}
	if method == "assistant.segment.retire" {
		id, _ := p["session_id"].(string)
		return nodeassistant.W122SegmentRetire(w122SegmentDeps{n}, n.state, ctx, id, nodeassistant.SegmentEpochParam(p["segment_epoch"]), nodeassistant.SegmentEpochParam(p["superseded_at_epoch"]))
	}
	if method == "assistant.segment.restore" {
		id, _ := p["session_id"].(string)
		return nodeassistant.W122SegmentRestore(w122SegmentDeps{n}, n.state, ctx, id, nodeassistant.SegmentEpochParam(p["segment_epoch"]))
	}
	launcher, _ := p["launcher"].(string)
	if method == "assistant.segment.check" {
		agent := ""
		runtime := n.assistantRuntime(launcher)
		if runtime == nil {
			if provider, known := n.managed.Launcher(launcher); n.ownSegments(launcher) {
				agent = launcher
			} else if known {
				agent = provider.AgentType()
			} else if !proto.IsExternalLauncher(launcher) {
				agent = n.segmentShellAgent(ctx, launcher)
				if _, ok := n.cli(agent).(segmentRuntime); ok {
					runtime = n.assistantRuntime(launcher) // the probe has found whose launcher it is
				}
			} else {
				var err error
				if agent, err = n.assistantAgent(ctx, launcher); err != nil {
					return nil, err
				}
			}
		}
		engine := proto.AssistantExecutionIdentity(agent, "", "", launcher)
		policy := n.ownSegments(agent)
		registered := policy
		if h := runtime; h != nil {
			registered = true
			h.mu.Lock()
			agent = h.hello.Agent
			if agent == "" {
				agent = h.hello.Runtime
			}
			for _, l := range h.hello.Launchers {
				if l.Name == launcher && l.Agent != "" {
					agent = l.Agent
					break
				}
			}
			engine = proto.AssistantExecutionIdentity(agent, proto.SourceRuntime, h.hello.Runtime, launcher)
			h.mu.Unlock()
			policy = h.supervisionPolicy()
		}
		if engine == "" || !registered {
			return nil, refusal("unknown_engine", i18n.T(i18n.From(ctx), "assistant-conversation_segments.unknown_engine"), nil)
		}
		result := map[string]any{"engine": engine, "registered": registered, "supervision_policy": policy, "prepare": true}
		if n.workspaceRuntime(runtime, launcher) && agent == launcher {
			result["empty_prepare"] = proto.WorkspaceEmptyPrepare
		}
		if id, _ := p["resume_session"].(string); id != "" {
			if r, ok := n.cli(agent).(segmentRuntime); ok && r.resumesSegment(ctx, runtime, launcher, id) {
				result["resume_session"] = id
			}
		}
		return result, nil
	}
	if _, workspace := p["empty_prepare"]; workspace {
		h := n.assistantRuntime(launcher)
		if !n.workspaceRuntime(h, launcher) {
			return nil, errors.New("workspace runtime unavailable")
		}
		ctx = context.WithValue(ctx, workspaceRuntimeKey{}, h)
	}
	return nodeassistant.SegmentRequest(ctx, method, p, n.state, n.handleMethod, n.assistantExec().Segments().Start, n.segmentInputAccepted, n.echoes.AcceptedRecord, n.guestPaths(nil).OwnerPath)
}

// preparesSegments is a CLI the node prepares and retires segments of in processes of its own.
type preparesSegments interface{ preparesSegments() }

func (claudeCLI) preparesSegments() {}
func (codexCLI) preparesSegments()  {}

func (n *Node) ownSegments(agent string) bool {
	_, ok := n.cli(agent).(preparesSegments)
	return ok && agent != ""
}

// segmentShellAgent is what a launcher runs that is neither a runtime's, managed nor external. Unlike assistantAgent an
// unrecognized name has none, so it is refused, while a Claude Code or Codex wrapper found in the shell or on PATH stays
// one to switch to when a probe fails or names no agent.
func (n *Node) segmentShellAgent(ctx context.Context, launcher string) string {
	argv := func() bool { _, ok := n.codexArgv(launcher); return ok }
	if argv() {
		return "codex"
	}
	if detail, _ := n.launcherProbeCached(ctx, launcher); detail.Agent != "" {
		return detail.Agent
	}
	if !n.knownLauncher(ctx, launcher) {
		return ""
	}
	if argv() {
		return "codex"
	}
	return n.agentKindOf(launcher, "")
}

// segmentRuntime is a CLI behind a runtime that knows more of a conversation than the row it lists.
type segmentRuntime interface {
	// resumesSegment asks the runtime to load session id without sending input.
	resumesSegment(ctx context.Context, h *runtimeConn, launcher, id string) bool
	// segmentWork is a turn or background work of conversation id that its row does not show.
	segmentWork(h *runtimeConn, id string) (turn, background bool)
	// segmentSettled says a conversation listed with status is at rest, and the status to tell.
	segmentSettled(id, status string) (string, bool)
}

func (c agyCLI) resumesSegment(ctx context.Context, h *runtimeConn, launcher, id string) bool {
	return c.n.canResumeAgy(ctx, h, launcher, id)
}
func (c agyCLI) segmentWork(h *runtimeConn, id string) (turn, background bool) {
	return c.n.runtimes.agyTurnActive(h, id), c.n.agySwarmWorks(id)
}

// The Antigravity companion always marks live companion turns as working, and leaves finished turns unknown when summary
// metadata is behind or an idle ACP worker was reaped. With no active companion work and no external terminal holding the
// conversation, the session is at rest.
func (c agyCLI) segmentSettled(id, status string) (string, bool) {
	if status != proto.StatusUnknown && !steerrest.AtRest(status) {
		return "", false
	}
	if _, _, held := c.n.agyOpenIn(id); held {
		return "", false
	}
	if status == proto.StatusUnknown {
		status = proto.StatusIdle
	}
	return status, true
}

// w122SegmentDeps adapts the node state store, execution directory and runtime
// registry to the assistant subpackage segment ports.
type w122SegmentDeps struct{ n *Node }

func (d w122SegmentDeps) W122SegmentsRetire(id string) (func(), bool) {
	return d.n.assistantExec().Segments().Retire(id)
}
func (d w122SegmentDeps) W122SegmentsRestore(id string) (func(), bool) {
	return d.n.assistantExec().Segments().Restore(id)
}
func (d w122SegmentDeps) W122WritesTryTake(id string) (func(), bool) {
	return d.n.execution().Writes().TryTake(id)
}
func (d w122SegmentDeps) W122LifeTryTake(id string) (func(), bool) {
	return d.n.assistantExec().Life().TryTake(id)
}
func (d w122SegmentDeps) W122SegmentHasInteraction(id string) bool {
	return d.n.segmentHasInteraction(id)
}
func (d w122SegmentDeps) W122InputIdle(id string) bool { return d.n.execution().Input().Idle(id, 0) }
func (d w122SegmentDeps) W122ActiveCompaction(id string) bool {
	return d.n.runtimes.activeCompaction(id) != nil
}
func (d w122SegmentDeps) W122ProcessSession(id string) *nodeassistant.Process {
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	return d.n.processes.Session(id)
}
func (d w122SegmentDeps) W122RefreshCodexTasks(ctx context.Context, p *nodeassistant.Process) {
	refreshCodexTasks(ctx, p, true, false)
}

// WithIdleProcess verifies the generation under N and the process/connection locks, then runs the store commit once.
// The Owner lock only guards the table lookup; N spans the comparison, HoldIdle and commit so a replacement cannot slip
// between them. A busy or replaced process returns false and commit is not called.
func (d w122SegmentDeps) WithIdleProcess(id string, process *nodeassistant.Process, commit func()) bool {
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	if d.n.processes.Session(id) != process {
		return false
	}
	if process == nil {
		commit()
		return true
	}
	release, idle := process.HoldIdle()
	defer release()
	if !idle {
		return false
	}
	commit()
	return true
}
func (d w122SegmentDeps) W122RuntimeState(id string) nodeassistant.W122SegmentRuntimeState {
	h, _, _ := d.n.runtimes.belongs(id)
	if h == nil {
		return nodeassistant.W122SegmentRuntimeState{}
	}
	row, listed := h.row(id)
	turn, background, settled := false, false, func(_, status string) (string, bool) { return status, steerrest.AtRest(status) }
	if r, ok := d.n.cli(h.agent()).(segmentRuntime); ok {
		turn, background = r.segmentWork(h, id)
		settled = r.segmentSettled
	}
	return nodeassistant.NewW122SegmentRuntimeState(row, turn, background, func() (string, bool) {
		if !listed {
			return "", false
		}
		return settled(id, row.Status)
	})
}
func (d w122SegmentDeps) W122CancelRecovery(id string) { d.n.cancelAssistantRecovery(id) }
func (d w122SegmentDeps) W122SendHeld(ctx context.Context, id string) {
	go d.n.sendHeld(context.WithoutCancel(ctx), id)
}
