package tooltelemetry

import (
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

const (
	observationWindow = 24 * time.Hour
	maxSeenCalls      = 65536
)

type sessionObserver struct {
	since time.Time
	queue chan sessionObservation
	seen  map[[3]string]time.Time // machine, runtime session, tool_use_id
}

type sessionObservation struct {
	machine string
	raw     json.RawMessage
	page    assistantwire.SessionItems
	source  func(string) (assistantwire.CLIEngine, toolfold.Scene)
}

func newSessionObserver(at time.Time) sessionObserver {
	return sessionObserver{since: at, queue: make(chan sessionObservation, 64), seen: make(map[[3]string]time.Time)}
}

// ObserveSessionItems offers a normalized node event to the telemetry worker. Recent settled pages may cover the
// same calls as live pushes. The event bytes and page items are owned by the caller and must stay immutable.
func (c *Component) ObserveSessionItems(machine string, raw json.RawMessage, page assistantwire.SessionItems,
	source func(string) (assistantwire.CLIEngine, toolfold.Scene)) {
	if c == nil {
		return
	}
	select {
	case c.observer.queue <- sessionObservation{machine: machine, raw: raw, page: page, source: source}:
	default: // A busy observer cannot hold up session delivery.
	}
}

func (c *Component) drainObservations() {
	for range len(c.observer.queue) {
		c.observeSession(<-c.observer.queue, time.Now())
	}
}

func (o *sessionObserver) expire(now time.Time) {
	cutoff := now.Add(-observationWindow)
	for key, at := range o.seen {
		if at.Before(cutoff) {
			delete(o.seen, key)
		}
	}
}

func (c *Component) observeSession(batch sessionObservation, now time.Time) {
	page := batch.page
	if batch.raw != nil && json.Unmarshal(batch.raw, &page) != nil {
		return
	}
	if page.SessionID == "" || len(page.Items) == 0 {
		return
	}
	cutoff := now.Add(-observationWindow)
	if cutoff.Before(c.observer.since) {
		cutoff = c.observer.since // An initial watch or a restart can replay old transcripts.
	}
	var engine assistantwire.CLIEngine
	var scene toolfold.Scene
	var builtins []assistantwire.CLIBuiltinTool
	resolve := sync.OnceFunc(func() {
		engine, scene = batch.source(page.SessionID)
		builtins = assistantwire.CLIBuiltins(engine)
	})
	for _, item := range page.Items {
		if item.Kind != proto.KindToolUse || item.Role != "assistant" || item.ToolUseID == "" ||
			item.TS.Before(cutoff) || item.TS.After(now.Add(5*time.Minute)) {
			continue
		}
		resolve()
		if !scene.Valid() {
			return
		}
		kind, name, id := observedTool(engine, builtins, item)
		if name == "" || len(c.observer.seen) >= maxSeenCalls {
			continue
		}
		key := [3]string{batch.machine, page.SessionID, id}
		if _, seen := c.observer.seen[key]; seen {
			continue
		}
		c.observer.seen[key] = item.TS
		c.Record(kind, name, scene, false, false, 0, item.TS)
	}
}

func observedTool(engine assistantwire.CLIEngine, builtins []assistantwire.CLIBuiltinTool, item proto.Item) (kind assistantwire.CapabilityUsageKind, name, id string) {
	tool, id := item.ToolName, item.ToolUseID
	if qualified, ok := strings.CutPrefix(tool, "mcp__"); ok {
		server, name, _ := strings.Cut(qualified, "__")
		return externalMCPCall(server, name, id)
	}
	if engine == assistantwire.CLIAgy && (tool == "call_mcp_tool" || tool == "default_api:call_mcp_tool") {
		// Antigravity represents external MCP invocations with the server and tool as separate fields.
		var input struct{ ServerName, ToolName string }
		if json.Unmarshal(item.ToolInput, &input) == nil {
			return externalMCPCall(input.ServerName, input.ToolName, id)
		}
		return "", "", id
	}
	switch tool {
	case "Skill":
		var input struct{ Skill string }
		if json.Unmarshal(item.ToolInput, &input) == nil && validName(input.Skill) {
			return assistantwire.CapabilitySkill, input.Skill, id
		}
		return "", "", id
	case "Read", "read_file", "view_file":
		var input struct {
			FilePath string `json:"file_path"`
			Path     string `json:"path"`
		}
		if json.Unmarshal(item.ToolInput, &input) == nil {
			parts := strings.Split(strings.ReplaceAll(cmp.Or(input.FilePath, input.Path), `\`, "/"), "/")
			if n := len(parts); n >= 3 && parts[n-3] == "skills" && parts[n-1] == "SKILL.md" &&
				parts[n-2] != "." && parts[n-2] != ".." && validName(parts[n-2]) {
				return assistantwire.CapabilitySkill, parts[n-2], id
			}
		}
	}
	tool = nativeTool(engine, tool)
	if !slices.ContainsFunc(builtins, func(t assistantwire.CLIBuiltinTool) bool { return t.Name == tool }) {
		return "", "", id
	}
	if engine == assistantwire.CLICodex && item.ToolName == "Edit" {
		// Codex's normalized transcript gives a multi-file patch one Edit per file with an index suffix.
		if base, suffix, ok := strings.CutLast(id, "-"); ok && base != "" {
			if _, err := strconv.ParseUint(suffix, 10, 32); err == nil {
				id = base
			}
		}
	}
	return assistantwire.CapabilityCLITool, tool, id
}

func externalMCPCall(server, tool, id string) (assistantwire.CapabilityUsageKind, string, string) {
	if tool == "" || !validName(server) || compat.IsMCPServer(server) || server == "persona-desktop" || server == "persona-agy" {
		return "", "", id
	}
	return assistantwire.CapabilityMCPServer, server, id
}

// The app transcript normalizes tool names for display. Usage uses the names in the selected CLI catalog.
func nativeTool(engine assistantwire.CLIEngine, tool string) string {
	switch engine {
	case assistantwire.CLIClaude:
		if tool == "Task" {
			return "Agent"
		}
	case assistantwire.CLICodex:
		return cmp.Or(codexToolNames[tool], tool)
	case assistantwire.CLIAgy:
		return cmp.Or(agyToolNames[tool], tool)
	}
	return tool
}

var codexToolNames = map[string]string{
	"Bash": "exec_command", "Edit": "apply_patch", "WebSearch": "web_search", "WebFetch": "web_search",
	"AskUserQuestion": "request_user_input", "TodoWrite": "update_plan",
}

var agyToolNames = map[string]string{
	"Bash": "run_command", "Read": "read_file", "view_file": "read_file", "Edit": "edit_file",
	"MultiEdit": "edit_file", "replace_file_content": "edit_file", "multi_replace_file_content": "edit_file",
	"Write": "write_file", "write_to_file": "write_file", "NotebookEdit": "notebook_edit", "Grep": "grep_search",
	"Glob": "find_by_name", "WebSearch": "search_web", "WebFetch": "read_url_content",
	"Agent": "invoke_subagent", "Task": "invoke_subagent", "AskUserQuestion": "ask_question",
}
