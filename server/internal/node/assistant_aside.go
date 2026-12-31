package node

import (
	"cmp"
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// Side chats of assistant conversations (docs/assistant/assistant.md "Side chats"; the manager's aside.go). The owner
// asks a question beside an assistant conversation (the main chat, a direction's lead, an ordinary chat) without
// interrupting it. Its history stays separate while its model, permission mode and tools match the source. The manager
// attributes its Persona tool calls to the source; the prompt requests read-only behavior unless the user asks to act.
//
// The node makes the side's starting point; the manager starts and names it:
//   - a Claude Code conversation is copied as a Branch is (fork.go), up to its last finished turn when one is running,
//     under the id the manager chose and noted first, with the side's origin and its link (record.View.SideOf);
//   - any other (Codex, and an Antigravity runtime with caps.assistant) gets a read-only record of the conversation,
//     which the manager puts in the first message of a new conversation of the same launcher, then links
//     (assistant.aside_link). Other runtime engines still use their existing unsupported response.

// originAside is the manager's OriginAside: a side chat of another assistant conversation.
const originAside = "aside"

// asideToolSet marks discovery before a new Codex id has reached the manager's origin book. It no longer narrows tools.
const asideToolSet = "aside"

func init() {
	nodeRPC("assistant.aside", (*Node).assistantAsideRPC)
	nodeRPC("assistant.aside_link", (*Node).assistantAsideLinkRPC)
}

type assistantAsideParams struct {
	SessionID    string `json:"session_id"`     // the conversation the side is opened from (its current segment)
	NewSessionID string `json:"new_session_id"` // the copy's id for a Claude Code conversation
	Title        string `json:"title"`          // the copy's name
}

// assistantAsideResult: a copy (SessionID, MidTurn when it ends before a turn still running) or, when the conversation
// cannot be copied, its record and what it runs on, for the manager to start the side with.
type assistantAsideResult struct {
	SessionID      string `json:"session_id,omitempty"`
	MidTurn        bool   `json:"mid_turn,omitempty"`
	Record         string `json:"record,omitempty"`
	Agent          string `json:"agent,omitempty"`
	Launcher       string `json:"launcher,omitempty"`
	Model          string `json:"model,omitempty"`
	Parent         string `json:"parent,omitempty"` // the conversation's segment the side was made from, which its link names
	Cwd            string `json:"cwd,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
	Effort         string `json:"effort,omitempty"`
	ConfigDir      string `json:"config_dir,omitempty"`
}

func (n *Node) assistantAsideRPC(ctx context.Context, p assistantAsideParams) (assistantAsideResult, error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return assistantAsideResult{}, err
	}
	parent, ok := n.sideParent(ctx, p.SessionID)
	if !ok {
		return assistantAsideResult{}, refusal("aside_unsupported", "This conversation is not on this computer's list", nil)
	}
	agent, reason := n.asideRefusal(parent)
	if reason != "" {
		return assistantAsideResult{}, refusal("aside_unsupported", reason, nil)
	}
	side := n.cli(agent).(sideSource) // asideRefusal let it through
	if copied, err := side.copySide(ctx, parent, p); copied != nil || err != nil {
		if err != nil {
			return assistantAsideResult{}, err
		}
		n.notifySessions()
		copied.Agent, copied.Parent = agent, parent.SessionID
		return *copied, nil
	}
	st, _ := n.state.Get(parent.SessionID)
	_, owned := n.state.PersonaStart(parent.SessionID)
	n.mu.Lock()
	m, _ := n.settings.View(parent.SessionID)
	n.mu.Unlock()
	mode := firstValidMode(agent, side.sideMode(parent.SessionID), parent.PermissionMode)
	launcher, cwd := firstNonEmpty(parent.Launcher, st.Launcher()), firstNonEmpty(parent.Cwd, st.Cwd())
	launcher = firstNonEmpty(launcher, side.sideLauncher(parent))
	model := modelswitch.InheritedModelForAgent(agent, parent.SourceKind, parent.RequestedModel, firstNonEmpty(n.pickedModel(parent.SessionID), st.Model()), parent.Model, owned)
	notedEffort := m.EffortFor(model)
	modelEffort := modelswitch.InheritedModelEffort(model, st.Model(), st.ModelEffort(), agySameModel)
	effort := ""
	if !proto.IsOrchestratorModelID(model) {
		effort = firstValidEffort(agent, parent.Effort, notedEffort, st.AppEffort(), modelEffort)
	}
	return assistantAsideResult{Record: n.sideRecord(ctx, parent), Agent: agent, Launcher: launcher, Model: model,
		Parent: parent.SessionID, Cwd: cwd, PermissionMode: mode, Effort: effort, ConfigDir: st.ConfigDir()}, nil
}

// asideRefusal is the agent of assistant conversation s, or why it cannot have a side chat.
func (n *Node) asideRefusal(s proto.Session) (agent, reason string) {
	id := s.SessionID
	isGuest, _, _, _, _ := n.guests(nil).Resolve(id, s.Cwd)
	switch {
	case !s.Assistant && !n.isAssistantSession(id):
		return "", "Side chats of this kind are for assistant conversations"
	case isGuest:
		return "", "A guest conversation cannot have a side chat"
	case n.sessionFlags().Visitor(id):
		return "", "A visitor session cannot have a side chat"
	case s.Archived:
		return "", "This conversation is archived"
	case s.Starting:
		return "", "This conversation is still starting"
	}
	switch n.assistantOrigin(id) {
	case originInbox:
		return "", "An Inbox conversation cannot have a side chat"
	case originAside:
		return "", "A side chat cannot have a side chat of its own"
	}
	agent = cmp.Or(s.Agent, "claude")
	if s.SourceKind == proto.SourceRuntime || n.runtimeAssistant(id) {
		agent = agyAgent // the one runtime that runs assistant conversations with side chats
	}
	if side, ok := n.cli(agent).(sideSource); !ok || !side.hasSides(s) {
		return "", "Side chats are not available yet for conversations on this engine"
	}
	return agent, ""
}

// sideSource is a CLI whose assistant conversations can have a side chat.
type sideSource interface {
	hasSides(s proto.Session) bool
	// copySide makes parent's side a copy of it. nil: it cannot be copied, and the side starts from a record.
	copySide(ctx context.Context, parent proto.Session, p assistantAsideParams) (*assistantAsideResult, error)
	// sideMode is the permission mode conversation id has now, and sideLauncher what runs one whose row names none.
	sideMode(id string) string
	sideLauncher(parent proto.Session) string
}

func (claudeCLI) hasSides(proto.Session) bool { return true }
func (c claudeCLI) copySide(ctx context.Context, parent proto.Session, p assistantAsideParams) (*assistantAsideResult, error) {
	id, midTurn, err := c.n.forkWith(ctx, parent.SessionID, "", forkOptions{newID: p.NewSessionID, title: strings.TrimSpace(p.Title), asideOf: parent.SessionID})
	if err == nil {
		return &assistantAsideResult{SessionID: id, MidTurn: midTurn}, nil
	}
	if code := rpcCode(err); code == "fork_unsupported" || code == "fork_turn_running" {
		return nil, nil // its only turn still running, or a transcript the copy cannot read
	}
	return nil, err
}
func (c claudeCLI) sideMode(id string) string       { return c.n.assistantModeOf(id) }
func (claudeCLI) sideLauncher(proto.Session) string { return "" }

func (codexCLI) hasSides(proto.Session) bool { return true }
func (codexCLI) copySide(context.Context, proto.Session, assistantAsideParams) (*assistantAsideResult, error) {
	return nil, nil
}
func (c codexCLI) sideMode(id string) string       { return c.n.codexPermissionMode(id) }
func (codexCLI) sideLauncher(proto.Session) string { return "" }

// Only an assistant-capable runtime can start the side's new conversation on the same engine.
func (c agyCLI) hasSides(s proto.Session) bool { return c.n.agyAsideRuntime(s) != nil }
func (agyCLI) copySide(context.Context, proto.Session, assistantAsideParams) (*assistantAsideResult, error) {
	return nil, nil
}
func (c agyCLI) sideMode(id string) string { return c.n.assistantModeOf(id) }

// A runtime's listed row may not name its launcher; the manager needs it to start the side on the same engine.
func (c agyCLI) sideLauncher(s proto.Session) string {
	if h := c.n.agyAsideRuntime(s); h != nil {
		return firstNonEmpty(h.helloLauncher(), agyAgent)
	}
	return ""
}

// agyAsideRuntime is the assistant-capable Antigravity runtime behind conversation s, when it can run a side chat's
// new conversation; nil for another engine, or an Antigravity runtime without caps.assistant.
func (n *Node) agyAsideRuntime(s proto.Session) *runtimeConn {
	h, _, _ := n.runtimes.belongs(s.SessionID)
	if h == nil && s.Launcher != "" {
		h = n.assistantRuntime(s.Launcher)
	}
	if h == nil || !h.assistant() || h.agent() != agyAgent {
		return nil
	}
	return h
}

type assistantAsideLinkParams struct {
	SessionID string `json:"session_id"` // the side chat the manager started
	SideOf    string `json:"side_of"`    // the conversation it was opened from
}

// assistantAsideLinkRPC links a side chat the manager started (a Codex one, under the id Codex chose) to its
// conversation, so the list folds it there. Only a conversation the node runs as a side chat is linked.
func (n *Node) assistantAsideLinkRPC(_ context.Context, p assistantAsideLinkParams) (map[string]bool, error) {
	if p.SessionID == "" || p.SideOf == "" || p.SessionID == p.SideOf {
		return nil, refusal("aside_unsupported", "A side chat and its conversation are needed", nil)
	}
	if n.assistantOrigin(p.SessionID) != originAside {
		return nil, refusal("aside_unsupported", "That conversation is not a side chat", nil)
	}
	n.markSide(p.SessionID, p.SideOf)
	return map[string]bool{"ok": true}, nil
}

// Shared refusal for guest and closed-worker socket commands.
const asideScriptRefusal = "this conversation cannot use this command"
