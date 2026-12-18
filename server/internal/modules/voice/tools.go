package voice

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The function tools the voice model may call (live dialect with tools): what Persona knows and the agents on the
// user's machines, through the hub's API. Their descriptions are prompts (prompts/mcp/voice), and so is what they
// answer (prompts/voice/tool_result.md, prompts/voice/refused.md).
var toolNames = []string{"search_knowledge", "kb_get", "todo_list", "schedule_list", "list_agents", "send_to_agent", "ask_persona"}

// readTools are the quick tools that only read (#33179): their result goes straight back to the model on its call, never
// held to the user-speech gate (gate.go: reading is not gated) nor sent to a conversation.
var readTools = []string{"search_knowledge", "kb_get", "todo_list", "schedule_list", "list_agents"}

// controlTools are the bound conversation's controls (#33179), in place of the "Status:" / "Stop:" / "Answer:" marks a
// delegation starts with (send.go, which still reads them): get_status reads its live state (not gated), stop_target
// stops its turn and answer_card answers its question (both behind the gate, as their marks are).
var controlTools = []string{"get_status", "stop_target", "answer_card"}

// boundTools are a call bound to a conversation's (protocol 2): the quick tools that only read, the conversation's
// controls, and delegate_task, which hands work to that conversation (docs/assistant/voice.md "Sending, gates, and 409").
var boundTools = slices.Concat(readTools, controlTools, []string{"delegate_task"})

// toolPrompts are the prompts (mcp/voice/voice_*) of the tools declared under another name: kb_get and todo_list are
// other scenes' tools too (mcp/kb, mcp/todo), and every prompt's name is reserved for extensions' MCP tools
// (extmgr), so the generic names stay off that list.
var toolPrompts = map[string]string{"kb_get": "voice_kb_get", "todo_list": "voice_todo_list", "schedule_list": "voice_schedule_list",
	"get_status": "voice_get_status", "stop_target": "voice_stop_target", "answer_card": "voice_answer_card"}

// toolLabelKeys maps voice tools to their localized progress labels shown while a tool runs.
var toolLabelKeys = map[string]string{
	"search_knowledge": "voice-session.tool_search_knowledge",
	"kb_get":           "voice-session.tool_kb_get",
	"todo_list":        "voice-session.tool_todo_list",
	"schedule_list":    "voice-session.tool_schedule_list",
	"list_agents":      "voice-session.tool_list_agents",
	"send_to_agent":    "voice-session.tool_send_to_agent",
	"ask_persona":      "voice-session.tool_ask_persona",
	"delegate_task":    "voice-session.tool_delegate_task",
}

// toolDecls declares the named tools, in toolNames' order, then controlTools' (delegate_task, remain_silent,
// change_look and avatar_expression last). meeting: a meeting call's, whose delegate_task is described as asking the meeting
// conversation (mcp/voice/meeting_delegate_task: none of the bound call's marks, which a meeting call does not read,
// meeting.go).
func toolDecls(names []string, meeting bool, language ...string) []toolDecl {
	out := make([]toolDecl, 0, len(names))
	for _, n := range slices.Concat(toolNames, controlTools, []string{"delegate_task", "remain_silent", lookTool, expressionTool}) {
		if !slices.Contains(names, n) {
			continue
		}
		t := prompts.Tool(cmp.Or(toolPrompts[n], n), language...)
		if meeting && n == "delegate_task" {
			t = prompts.Tool("meeting_delegate_task", language...)
		}
		out = append(out, toolDecl{Type: "function", Name: n, Description: t.Description, Parameters: t.InputSchema})
	}
	return out
}

// runTool runs one of the hub tools (ask_persona is the conversation's: it answers later) and returns what the model
// is told, in language l.
func runTool(ctx context.Context, hub *hubClient, l i18n.Lang, name, args string) string {
	res := prompts.VoiceToolResult{Lang: string(l), Tool: name}
	var in struct {
		Query     string `json:"query"`
		Kind      string `json:"kind"` // search_knowledge: one kind only, as kb_search takes it (recordings for meetings)
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
		Text      string `json:"text"`
		ID        string `json:"id"`
	}
	if strings.TrimSpace(args) != "" && json.Unmarshal([]byte(args), &in) != nil {
		if slices.Contains([]string{"kb_get", "todo_list", "schedule_list"}, name) {
			return prompts.RenderVoiceReadResult(prompts.VoiceReadResult{Tool: name, Code: "bad_args"})
		}
		res.Code = "bad_args"
		return prompts.RenderVoiceToolResult(res)
	}
	switch name {
	case "kb_get", "todo_list", "schedule_list":
		return readTool(ctx, hub, name, strings.TrimSpace(in.Kind), strings.TrimSpace(in.ID), strings.TrimSpace(in.Query))
	case "search_knowledge":
		if strings.TrimSpace(in.Query) == "" {
			res.Code = "bad_args"
			break
		}
		hits, err := hub.searchKnowledge(ctx, in.Query, strings.TrimSpace(in.Kind))
		if err != nil {
			res.Code, res.Reason = "failed", hubReason(err)
			break
		}
		for _, r := range hits[:min(len(hits), searchMost)] {
			res.Hits = append(res.Hits, searchHit(r))
		}
	case "list_agents":
		agents, err := hub.agents(ctx)
		if err != nil {
			res.Code, res.Reason = "failed", hubReason(err)
			break
		}
		for _, a := range agents {
			if a.State == "offline" {
				continue
			}
			res.Agents = append(res.Agents, prompts.VoiceAgent{ID: a.MachineID + "/" + a.SessionID, Title: firstNonEmpty(a.Title, a.Cwd),
				State: a.State, Last: clipRunes(oneLine(a.LastText), 240)})
		}
	case "send_to_agent":
		task := clipRunes(in.Text, taskMost)
		if in.MachineID == "" || in.SessionID == "" || strings.TrimSpace(in.Text) == "" {
			res.Code = "bad_args"
			break
		}
		if channel.IsApprovalWord(answerText(in.Text)) {
			qctx, qcancel := context.WithTimeout(ctx, 5*time.Second)
			ixs, ierr := hub.interactions(qctx)
			qcancel()
			if ierr == nil && slices.ContainsFunc(ixs, func(ix proto.Interaction) bool {
				return ix.MachineID == in.MachineID && ix.SessionID == in.SessionID &&
					slices.Contains(approvalCards, ix.Kind) && requiresScreenConfirm(ix)
			}) {
				return prompts.RenderVoiceRefused(prompts.VoiceRefused{
					Lang:   string(l),
					Code:   "failed",
					Task:   task,
					Reason: i18n.T(l, "voice-session.outbound_approval_on_screen"),
					Agent:  true,
				})
			}
		}
		// As long as a send to the main conversation may take (sendTimeout): an agent that is offline is resumed first.
		sess, _ := hub.session(ctx, in.MachineID, in.SessionID)
		sctx, cancel := context.WithTimeout(ctx, sendTimeout(sess))
		err := hub.send(sctx, in.MachineID, in.SessionID, in.Text, voiceMessageID())
		cancel()
		if err != nil {
			code, reason := sendFailure(maybeSent(err))
			reason, _ = localizeVoiceHubError(l, reason)
			return prompts.RenderVoiceRefused(prompts.VoiceRefused{Lang: string(l), Code: code, Task: task, Reason: reason, Agent: true})
		}
	default:
		res.Code = "unknown_tool"
	}
	return prompts.RenderVoiceToolResult(res)
}

// oneLine is s with its runs of white space (newlines too) as one space.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

const (
	// searchMost is how many entries a search tells the model, each with at most hitLines of its lines.
	searchMost = 8
	hitLines   = 2
	// readRunes is how much of an entry kb_get tells the model; listMost how many to-dos or follow-ups a list does.
	readRunes = 2400
	listMost  = 10
)

// searchHit is an entry a search found as the model is told it: "kind/id name" (what kb_get takes) and its one line
// and first lines; an older hub's line, by its path.
func searchHit(r kbResult) prompts.VoiceHit {
	var lines []string
	if o := strings.TrimSpace(r.Entry.OneLine); o != "" {
		lines = append(lines, o)
	}
	for _, h := range r.Hits[:min(len(r.Hits), hitLines)] {
		lines = append(lines, oneLine(h.Line))
	}
	var path string
	if r.Entry.ID != "" {
		path = r.Entry.Kind + "/" + r.Entry.ID + " " + clipRunes(oneLine(r.Entry.Name), 80)
	} else if len(r.Hits) > 0 {
		path = r.Hits[0].Path
	}
	return prompts.VoiceHit{Path: path, Line: clipRunes(oneLine(strings.Join(lines, " / ")), 300)}
}

// readTool runs one of the quick tools that only read and are answered by voice/read_result (#33179): kb_get (kind,
// id), todo_list (query: words a title has) and schedule_list.
func readTool(ctx context.Context, hub *hubClient, name, kind, id, query string) string {
	res := prompts.VoiceReadResult{Tool: name}
	switch name {
	case "kb_get":
		if kind == "" || id == "" {
			res.Code = "bad_args"
			break
		}
		d, err := hub.kbGet(ctx, kind, id)
		if he, ok := errors.AsType[*hubError](err); ok && he.Status == http.StatusNotFound {
			res.Code = "not_found"
		} else if err != nil {
			res.Code, res.Reason = "failed", hubReason(err)
		} else {
			var meta struct{ Name, Title, Content string }
			_ = json.Unmarshal(d.Meta, &meta)
			kind = firstNonEmpty(d.Kind, kind)
			title := firstNonEmpty(meta.Name, meta.Title, d.ID, id)
			// These entries store their body in meta.content. Chats and recordings use recent.
			if slices.Contains([]string{"docs", "meetings", "events"}, kind) {
				d.Recent = cmp.Or(strings.TrimSpace(meta.Content), d.Recent)
			}
			res.Entry = &prompts.VoiceEntry{Kind: kind, Title: clipRunes(oneLine(title), 120),
				Summary: clipRunes(oneLine(d.Summary), 600), Text: clipRunes(d.Recent, readRunes)}
		}
	case "todo_list":
		todos, err := hub.openTodos(ctx)
		if err != nil {
			res.Code, res.Reason = "failed", hubReason(err)
			break
		}
		matched := filterVoiceTodos(todos, query, listMost)
		var loc *time.Location
		if slices.ContainsFunc(matched, func(t todoRow) bool { return t.DueAt != nil && !t.DueAt.IsZero() }) {
			loc = hub.userLocation(ctx)
		}
		res.Todos = formatVoiceTodos(matched, loc)
	case "schedule_list":
		list, err := hub.followups(ctx)
		if err != nil {
			res.Code, res.Reason = "failed", hubReason(err)
			break
		}
		var matched []followup
		for _, f := range list {
			if len(matched) == listMost {
				break
			}
			if t := strings.TrimSpace(f.Title); t != "" {
				f.Title = t
				matched = append(matched, f)
			}
		}
		var loc *time.Location
		if slices.ContainsFunc(matched, func(f followup) bool { return !f.At.IsZero() }) {
			loc = hub.userLocation(ctx)
		}
		for _, f := range matched {
			res.Followups = append(res.Followups, prompts.VoiceFollowup{Title: clipRunes(oneLine(f.Title), 120), At: spokenTime(f.At, loc)})
		}
	}
	return prompts.RenderVoiceReadResult(res)
}

// voiceTodos are at most most of todos (open, newest first) whose title has every word of query ("" all), as the
// voice model is told them, with due times formatted in loc (the owner's time zone, or explicit UTC when nil).
func voiceTodos(todos []todoRow, query string, most int, loc *time.Location) []prompts.VoiceTodo {
	return formatVoiceTodos(filterVoiceTodos(todos, query, most), loc)
}

func filterVoiceTodos(todos []todoRow, query string, most int) []todoRow {
	words := strings.Fields(strings.ToLower(query))
	var out []todoRow
	for _, t := range todos {
		if len(out) == most {
			break
		}
		title := strings.ToLower(t.Title)
		if slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(title, w) }) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func formatVoiceTodos(todos []todoRow, loc *time.Location) []prompts.VoiceTodo {
	var out []prompts.VoiceTodo
	for _, t := range todos {
		v := prompts.VoiceTodo{Title: clipRunes(oneLine(t.Title), 80)}
		if t.Ask != nil {
			v.State = "waiting"
		}
		if t.DueAt != nil {
			v.Due = spokenTime(*t.DueAt, loc)
		}
		out = append(out, v)
	}
	return out
}

// spokenTime is a time as the model is told it in the owner's time zone ("" for none): it says it the way people do.
// When the owner's zone is unknown (loc == nil), it formats in UTC and says so rather than reading the machine's clock.
func spokenTime(t time.Time, loc *time.Location) string {
	if t.IsZero() {
		return ""
	}
	if loc == nil {
		return t.UTC().Format("Mon 2006-01-02 15:04 UTC")
	}
	return t.In(loc).Format("Mon 2006-01-02 15:04")
}
