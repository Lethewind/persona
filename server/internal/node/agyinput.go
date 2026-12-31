package node

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Commands waiting for input in Antigravity (agy) panes (#14527, docs/integrations/engines.md "Commands waiting for
// input"). The cache store and orchestration live in node/agentexec/agy; this file binds *Node ports and keeps the
// shared root constants used by runtime_input.go and agyoutside.go.

const (
	// agyInputMaxAge: task logs not written for longer are not looked at.
	agyInputMaxAge = agyinput.MaxAge
	// agyInputSendWait bounds finding agy's language server and its answer to the line.
	agyInputSendWait = agyinput.SendWait
)

// Codes of a refusal to type an answer; the manager says each in the answering app's language (fleet_ix_command.go).
const (
	codeCommandInputLine        = agyinput.CodeLine
	codeCommandInputUnreachable = agyinput.CodeUnreachable
	codeCommandInputRefused     = agyinput.CodeRefused
	codeCommandInputUnconfirmed = agyinput.CodeUnconfirmed
	codeCommandInputGone        = agyinput.CodeGone
)

// agyInputEnv names the variables agy puts in the environment of every command it runs.
const (
	agyLSAddressEnv = agyinput.LSAddressEnv
	agyLSTokenEnv   = agyinput.LSTokenEnv
)

// agyInputs aliases the per-node cache owned by agentexec/agy so codexask_shim keeps its field type.
type agyInputs = agy.InputStore

// inputOrchDeps binds the node-local process, pane and cache helpers the agy
// command-input orchestration in agentexec/agy needs.
func (n *Node) inputOrchDeps() agy.InputOrchDeps {
	return agy.InputOrchDeps{
		AgentName:        agyAgent,
		NotDeliveredCode: notDelivered,
		AgentRows: func() []agy.InputOrchAgent {
			v := n.panes.View()
			rows := make([]agy.InputOrchAgent, 0, v.AgentCount())
			for id, a := range v.Agents() {
				rows = append(rows, agy.InputOrchAgent{
					ID: id, Agent: a.Agent, Pane: a.PaneID, Cwd: a.Cwd, Status: a.AgentStatus,
				})
			}
			return rows
		},
		Agent: func(id string) (agy.InputOrchAgent, bool) {
			a, ok := n.agent(id)
			if !ok {
				return agy.InputOrchAgent{}, false
			}
			return agy.InputOrchAgent{
				ID: id, Agent: a.Agent, Pane: a.PaneID, Cwd: a.Cwd, Status: a.AgentStatus,
			}, true
		},
		Conversation:      n.agyConversation,
		ValidConversation: sessionassistant.UUIDPattern.MatchString,
		RootFor:           n.agyRootFor,
		Store:             &n.cx.input,
		PaneProcesses:     n.paneProcesses,
		ProcessChildren: func(ctx context.Context) (map[int][]int, error) {
			procs, err := listProcs(ctx)
			if err != nil {
				return nil, err
			}
			return procChildren(procs), nil
		},
		ProcEnv:          func(pid int) map[string]string { return agyProcEnv(pid) },
		ProcessStartTime: procinfo.StartTime,
		Tasks: func(root, conversation string, now time.Time) agy.BackgroundTasks {
			if meta, ok := n.agyTranscriptMetaIn(root, conversation, now.UTC(), agyTranscriptPath); ok {
				return meta.background
			}
			return agy.BackgroundTasks{}
		},
		PaneTitle:        func(s *proto.Session, conversation string) { n.agyPaneTitleIn(s, conversation, nil) },
		CompanionDriving: n.agyCompanionDriving,
		Dismiss:          n.cx.dismiss,
		Logf:             n.logf,
		Refusal: func(code, message string, data json.RawMessage) error {
			var m map[string]any
			if len(data) > 0 {
				_ = json.Unmarshal(data, &m)
			}
			return refusal(code, message, m)
		},
		Unconfirmed: func(message string) error {
			data, _ := json.Marshal(map[string]any{"delivered": "unknown"})
			return &rpc.Error{Code: codeCommandInputUnconfirmed, Message: message, Data: data}
		},
	}
}

// commandInputCards are the cards of the commands waiting for input in agy panes, for the node's card list
// (syncCodexCards): one per task stopped at a prompt for agyinput.Quiet.
func (n *Node) commandInputCards(ctx context.Context) []proto.Interaction {
	return agy.InputOrchCards(n.inputOrchDeps(), ctx)
}

// newCommandInputCard is the card shape runtime-input cards share with agy command-input cards.
func newCommandInputCard(id, session, title, cwd, agent, label string, now time.Time, in proto.CommandInput) proto.Interaction {
	return agy.InputOrchNewCard(id, session, title, cwd, agent, label, now, in)
}

// commandInputAnswer types the owner's answer to a command-input card into its task (codexAnswer hands it over).
func (n *Node) commandInputAnswer(ctx context.Context, session, id string, r proto.Resolution) error {
	return agy.InputOrchAnswer(n.inputOrchDeps(), ctx, session, id, r)
}

// agyLS is an agy language server: where it listens, and the CSRF token it asks for.
type agyLS = agyinput.LS

// agyProcEnv reads the language server's two variables from a process's environment: nil when the environment cannot
// be read, empty when it names neither. Tests stand in for it.
var agyProcEnv = readAgyProcEnv

// readAgyProcEnv reads the two variables from pid's environment as it was started.
func readAgyProcEnv(pid int) map[string]string {
	return agy.InputOrchReadProcEnv(readProcEnviron, pid)
}

// loopbackAddress: addr is host:port with a loopback host.
func loopbackAddress(addr string) bool { return agyinput.LoopbackAddress(addr) }

const agyLSService = agyinput.LSService

// agyCompanionDriving: the Antigravity companion runs its own turn on conversation, or is within that turn's settle
// window: nothing from a terminal's language server may go into it then (agy_acp_active).
func (n *Node) agyCompanionDriving(conversation string) bool {
	runtimeID := agyAgent + "-" + conversation
	row, owner, listed := n.runtimes.rowOf(runtimeID)
	now := agyPresenceNow()
	return n.runtimes.agyCompanionOwnsWrite(conversation, now, now) ||
		(listed && n.isBuiltinAgyRuntime(owner) && agyRuntimeRowActive(row) && !n.runtimes.agyNativeRows()[runtimeID])
}

// errAgyUnconfirmed mirrors the leaf sentinel for root callers.
var errAgyUnconfirmed = agyinput.ErrUnconfirmed
