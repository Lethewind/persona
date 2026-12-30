package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

type segmentTitleKey struct{}

// recordSegmentInput records a positively accepted logical client_msg_id on
// sessionID so assistant.segment.input can reconcile a lost RPC reply without
// tagging relay or internal transcript items as owner messages.
func (n *Node) recordSegmentInput(sessionID, clientMsgID string) {
	if sessionID == "" || clientMsgID == "" {
		return
	}
	n.assistantExec().Segments().Record(sessionID, clientMsgID)
	if n.state != nil {
		n.state.rememberSegmentInput(sessionID, clientMsgID)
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
		if st, ok := n.state.get(sessionID); ok && slices.Contains(st.SegmentInputs, clientMsgID) {
			return true
		}
	}
	return false
}

// flushSegmentInputs folds receipts accepted before state.load completed into
// loaded sessionState records so they are persisted via state.put.
func (n *Node) flushSegmentInputs() {
	if n.state == nil {
		return
	}
	pending := n.assistantExec().Segments().Snapshot()
	for sid, ids := range pending {
		n.state.mergeSegmentInputs(sid, ids)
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
	if method == "assistant.segment.input" {
		id, _ := p["session_id"].(string)
		client, _ := p["client_msg_id"].(string)
		if id == "" || client == "" {
			return map[string]bool{"accepted": false}, nil
		}
		accepted := n.segmentInputAccepted(id, client)
		if !accepted {
			accepted = n.echoes.AcceptedRecord(id, client)
		}
		return map[string]bool{"accepted": accepted}, nil
	}
	operation, _ := p["operation_id"].(string)
	launcher, _ := p["launcher"].(string)
	if method == "assistant.segment.check" {
		agent := ""
		runtime := n.assistantRuntime(launcher)
		if runtime == nil {
			switch {
			case launcher == "claude" || launcher == "codex":
				agent = launcher
			default:
				if provider, known := n.managed.Launcher(launcher); known {
					agent = provider.AgentType()
				} else if !proto.IsExternalLauncher(launcher) {
					agent = nodeassistant.W122SegmentShellAgent(w122SegmentDeps{n}, ctx, launcher)
					if agent == agyAgent {
						runtime = n.assistantRuntime(launcher)
					}
				} else {
					var err error
					agent, err = n.assistantAgent(ctx, launcher)
					if err != nil {
						return nil, err
					}
				}
			}
		}
		engine := proto.AssistantExecutionIdentity(agent, "", "", launcher)
		policy := agent == "claude" || agent == "codex"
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
		if id, _ := p["resume_session"].(string); id != "" && agent == agyAgent && n.canResumeAgy(ctx, runtime, launcher, id) {
			result["resume_session"] = id
		}
		return result, nil
	}
	if operation == "" || len(operation) > 128 {
		return nil, errors.New("invalid segment operation")
	}
	if err := n.state.loaded(ctx); err != nil {
		return nil, err
	}
	if v, _ := p["visitor"].(bool); v {
		return nil, refusal("visitor_unsupported", "Visitor sessions cannot prepare a conversation segment.", nil)
	}
	// A positive persisted receipt can reconcile a lost manager reply. Absence is
	// deliberately unknown after a node restart: it never authorizes a second start.
	if id, ok := n.state.bySegmentOperation(operation); ok {
		return map[string]any{"session_id": id, "prepared": true}, nil
	}
	if method == "assistant.segment.receipt" {
		return map[string]any{"unknown": true}, nil
	}
	if !n.assistantExec().Segments().Start(operation) {
		return map[string]any{"unknown": true}, nil
	}
	// The preparation API accepts no input. The manager's role policy (supervision_instructions) is kept: the first
	// input after epoch activation carries the same policy, so the prepared process needs no restart, which for a
	// Codex thread with no turn yet would start another thread under a new id.
	title, _ := p["title"].(string)
	if title = strings.TrimSpace(title); title == "" {
		title = "Persona"
	}
	ctx = context.WithValue(ctx, segmentTitleKey{}, title)
	for _, key := range []string{"title", "text", "prompt", "images", "session_id", "new_session_id", "client_msg_id"} {
		delete(p, key)
	}
	delete(p, "operation_id")
	data, _ := json.Marshal(p)
	result, err := n.handleMethod(ctx, "assistant.send", data)
	if err != nil {
		return nil, err
	}
	out, _ := json.Marshal(result)
	var reply struct {
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal(out, &reply) != nil || strings.TrimSpace(reply.SessionID) == "" {
		return nil, errors.New("segment start returned no identity")
	}
	if !n.state.prepareSegment(reply.SessionID, operation) {
		return nil, nodeassistant.W122SegmentMissingGeneration(w122SegmentDeps{}, ctx)
	}
	return map[string]any{"session_id": reply.SessionID, "prepared": true}, nil
}

// w122SegmentDeps adapts the node state store, execution directory and runtime
// registry to the assistant subpackage segment ports.
type w122SegmentDeps struct{ n *Node }

func (d w122SegmentDeps) W122SegmentRefusal(code, message string) error {
	return refusal(code, message, nil)
}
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
		return nodeassistant.NewW122SegmentRuntimeState(false, false, false, proto.Session{}, false, false)
	}
	row, listed := h.row(id)
	return nodeassistant.NewW122SegmentRuntimeState(true, listed, h.agent() == agyAgent, row,
		d.n.runtimes.agyTurnActive(h, id), d.n.agySwarmWorks(id))
}
func (d w122SegmentDeps) W122CancelRecovery(id string) { d.n.cancelAssistantRecovery(id) }
func (d w122SegmentDeps) W122SendHeld(ctx context.Context, id string) {
	go d.n.sendHeld(context.WithoutCancel(ctx), id)
}
func (d w122SegmentDeps) W122CodexArgv(launcher string) ([]string, bool) {
	return d.n.codexArgv(launcher)
}
func (d w122SegmentDeps) W122LauncherProbe(ctx context.Context, launcher string) (proto.LauncherDetail, error) {
	return d.n.launcherProbeCached(ctx, launcher)
}
func (d w122SegmentDeps) W122KnownLauncher(ctx context.Context, name string) bool {
	return d.n.knownLauncher(ctx, name)
}
func (d w122SegmentDeps) W122AgentKind(name, given string) string {
	return d.n.agentKindOf(name, given)
}
