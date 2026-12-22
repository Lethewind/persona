package larkxdm

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/guestworkspace"
	"github.com/nwverse/persona/server/internal/proto"
)

// A visitor's conversation is the full Persona session a private-DM visitor holds, and every conversation it opens or
// schedules; a visitor's Agent is one such a conversation, or another visitor's Agent, started. The assistant tells
// them by where they came from, and keeps that across restarts (outward_reader.go). They work with the owner's
// projects, to-dos, conversations and Agents, reading them as an outward conversation does, and they have only the
// tools for that: an allow-list, so a tool not on it is neither listed to them nor run for them, whatever adds it.
// Off it are all of the owner's own surfaces: mail and the owner's chats (Lark, iMessage, message_send; ReplyTool is
// the conversation's way back to the visitor), the owner's phone and computers (phone_, iphone_, computer_, browser_),
// Persona's settings and saved places, the Inbox, the knowledge base's private folders and Agent notes, file
// transfers, A2A peers, and every tool the extensions and connectors serve, the calendar included.

// visitorConversationTools are what a visitor's conversation keeps: the reply to the visitor and the read-only tier
// (and a guest's granted workspace reads), the owner's main-space conversations, Agents started for the work and
// planned tasks, and follow-ups of its own.
var visitorConversationTools = []string{"conversations_list", "conversation_read", "conversation_new", "conversation_send",
	"agent_start", "task_plan", "task_plan_withdraw", "schedule_followup", "list_followups", "cancel_followup", "expand_event"}

// visitorAgentTools are what a visitor's Agent keeps besides those every Agent reports with (AgentToolNames):
// coordinating with the Agents on its machine and spawning or dispatching its own.
var visitorAgentTools = []string{"resource_status", "resource_acquire", "resource_get", "resource_renew", "resource_release",
	"resource_cancel", "expand_event", "task_spawn", "dispatch_start", "dispatch_read", "task_plan", "task_review"}

// VisitorAllows says whether a visitor's conversation (assistant) or Agent may have tool name.
func VisitorAllows(name string, assistant bool) bool {
	if !assistant {
		return slices.Contains(assistantwire.AgentToolNames, name) || slices.Contains(visitorAgentTools, name)
	}
	return name == ReplyTool || IsReadOnlyTool(name) || slices.Contains(guestworkspace.Names(), name) ||
		slices.Contains(visitorConversationTools, name)
}

// VisitorTools is tools as a session has them: for a visitor's conversation (assistant) or Agent, a copy with only
// those it may have.
func VisitorTools(tools []proto.Tool, assistant, visitor bool) []proto.Tool {
	if !visitor {
		return tools
	}
	return slices.DeleteFunc(slices.Clone(tools), func(t proto.Tool) bool { return !VisitorAllows(t.Name, assistant) })
}

// visitorDepth bounds how many sessions VisitorOf looks at; past it, a session is taken for a visitor's.
const visitorDepth = 64

// Unsure is VisitorOf's answer for a session nothing says is a visitor's when what would tell cannot be read (the
// origins, larkx's books), or a chain is too long to walk. It reads as a visitor's does and notes no visitor's mark
// (VisitorCall) nor starts anything (KeepStart) until it can be told, which it is again once they read; it is no
// visitor's tree.
const Unsure = "?"

// VisitorOf is whose tree session on canonical machine is: the root (the visitor's full session or guest) that its own
// record, or that of a session it came from however far back, names; Unsure; "" when it is none of theirs. step tells
// of each session the root its record names (a guest: itself; one noted a visitor's: its root), whether what tells
// could not be read, and the sessions it came from (machine and id); kept is what larkx's books keep of it
// (Service.VisitorKept). A session named machine/session (a task leader's Agent as a to-do's origin, where a start came
// from) is that session, by its bare id. A session nothing tells the origin of is the owner's (one they started by
// hand). A cycle is walked once.
func VisitorOf(ctx context.Context, machine, session string, step func(machine, session string) (root string, unknown bool, from [][2]string),
	kept func(ctx context.Context, session string) (string, error)) string {
	next, seen, unsure := [][2]string{{machine, session}}, map[string]bool{}, false
	for ; len(next) > 0 && len(seen) < visitorDepth; next = next[1:] {
		m, id := next[0][0], next[0][1]
		if lm, lid, ok := strings.Cut(id, "/"); ok && lid != "" {
			m, id = cmp.Or(lm, m), lid
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		root, unknown, from := step(m, id)
		books, err := kept(ctx, id)
		if came, ok := strings.CutPrefix(books, startedFrom); ok { // made while its tree could not be told: from there
			books, from = "", append(from, [2]string{"", came})
		}
		if root = cmp.Or(root, books); root != "" {
			return root
		}
		unsure, next = unsure || unknown || err != nil, append(next, from...)
	}
	if unsure || len(next) > 0 {
		return Unsure
	}
	return ""
}

// CameFrom is what an Agent's row on machine says it came from, each of whose trees it is in (VisitorOf's step): the
// Agent that started it (ParentAgentID), and the conversation it carries on under other ids, the sessions an engine
// switch moved it from (EngineHistory) and its other ids (Aliases).
func CameFrom(machine string, row proto.Session) [][2]string {
	from := [][2]string{{machine, row.ParentAgentID()}}
	for _, leg := range row.EngineHistory() {
		from = append(from, [2]string{machine, leg.SessionID})
	}
	for _, id := range row.Aliases() {
		from = append(from, [2]string{machine, id})
	}
	return from
}

// visitorMarks are the tools whose call notes a visitor's mark on what it opens, schedules or starts: one from a
// session that is Unsure waits until it can be told.
var visitorMarks = []string{"conversation_new", "schedule_followup", "schedule_routine", "agent_start", "task_plan", "task_spawn", "dispatch_start"}

// VisitorCall is ctx of a call of tool name with args from a conversation (assistant) or Agent of root's tree (VisitorOf;
// "" none), marked so (requestrole.WithVisitor), root, and the answer when the call may not run: a tool not on its
// allow-list; one noting a visitor's mark while root is Unsure (a passing state: the call may be made again); a
// follow-up that would wake on, fill or post to the owner's chats and Inbox.
func VisitorCall(ctx context.Context, name string, args json.RawMessage, assistant bool, root string) (context.Context, string, proto.ToolResult, bool) {
	res, refused := visitorRefuses(name, args, assistant, root)
	return requestrole.WithVisitor(ctx, root), root, res, refused
}

// followupReach is what of a follow-up's arguments wakes on, fills or posts to the owner's chats and Inbox, decoded as
// schedule_followup decodes them (encoding/json: a name matches whatever its case, and the last of a name holds).
type followupReach struct {
	WakeOn      json.RawMessage `json:"wake_on"`
	Inbox       json.RawMessage `json:"inbox"`
	InboxSource json.RawMessage `json:"inbox_source"`
	InboxFolder json.RawMessage `json:"inbox_folder"`
	Delivery    json.RawMessage `json:"delivery"`
}

func visitorRefuses(name string, args json.RawMessage, assistant bool, root string) (proto.ToolResult, bool) {
	var a followupReach
	switch {
	case root == "":
		return proto.ToolResult{}, false
	case !VisitorAllows(name, assistant):
		return VisitorRefusal(name), true
	case root == Unsure && slices.Contains(visitorMarks, name):
		return proto.TextResult(name+" cannot run now: whose conversation this is cannot be told yet (what says so cannot be read); "+
			"nothing was changed, try again shortly", true), true
	case name == "schedule_followup" && (json.Unmarshal(args, &a) != nil || slices.ContainsFunc([]json.RawMessage{a.WakeOn, a.Inbox, a.InboxSource,
		a.InboxFolder, a.Delivery}, func(v json.RawMessage) bool { return len(v) > 0 && string(v) != "null" })):
		return proto.TextResult("a visitor's follow-up cannot wake on, fill or post to the owner's chats or Inbox (wake_on, inbox, delivery)", true), true
	}
	return proto.ToolResult{}, false
}

// VisitorRefusal is the answer to a visitor's conversation or Agent calling a tool it may not have.
func VisitorRefusal(name string) proto.ToolResult {
	return proto.TextResult(name+" is not available in a visitor's conversation: it is the owner's own, reaching their data or acting for them", true)
}
