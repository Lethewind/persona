package agentusage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func usageReply(msg, model, usage string) string {
	return `{"type":"assistant","isSidechain":true,"uuid":"u-` + msg + `","timestamp":"2026-11-12T08:00:01Z","message":{"role":"assistant","model":"` +
		model + `","id":"` + msg + `","content":[{"type":"text","text":"working"}],"usage":` + usage + `}}`
}

const usagePrompt = `{"type":"user","isSidechain":true,"uuid":"p","timestamp":"2026-11-12T08:00:00Z","message":{"role":"user","content":"do the work"}}`

func writeUsageLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendUsageLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

func usageAgentNotice(uuid, agent, call, status string) string {
	text := `<task-notification><task-id>` + agent + `</task-id><tool-use-id>` + call + `</tool-use-id><status>` + status +
		`</status><summary>Agent "Review" finished</summary><result>Reviewed.</result></task-notification>`
	b, _ := json.Marshal(map[string]any{"type": "user", "uuid": uuid, "timestamp": "2026-11-12T08:01:00Z",
		"message": map[string]any{"role": "user", "content": text}})
	return string(b)
}

func usageAgentCall(uuid, call string) string {
	return `{"type":"assistant","uuid":"` + uuid + `","timestamp":"2026-11-12T08:00:00Z","message":{"role":"assistant","model":"claude-opus-5-5","id":"m-` + uuid +
		`","content":[{"type":"tool_use","id":"` + call + `","name":"Agent","input":{"description":"Review","prompt":"Review it."}}],"usage":{"input_tokens":1,"output_tokens":2}}}`
}

func usageAgentReceipt(uuid, call, agent string, async bool) string {
	if async {
		return `{"type":"user","uuid":"` + uuid + `","timestamp":"2026-11-12T08:00:01Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + call +
			`","content":"Async agent launched successfully.\nagentId: ` + agent + `"}]},"toolUseResult":{"isAsync":true,"status":"async_launched","agentId":"` + agent + `"}}`
	}
	return `{"type":"user","uuid":"` + uuid + `","timestamp":"2026-11-12T08:00:01Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + call +
		`","content":"Reviewed."}]},"toolUseResult":{"status":"completed","agentId":"` + agent + `"}}`
}

// A finished subagent's result and completion notice carry what its own transcript used, its nested subagents'
// included, one entry per model and speed under its id; a launch still running and a notice that it waits carry none.

func TestAgentFileUsageReadsOnlyAppended(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent-x1.jsonl")
	pad := `{"type":"attachment","isSidechain":true,"attachment":{"type":"note","text":"` + strings.Repeat("x", 300) + `"}}`
	first := usageReply("q1", "claude-opus-5-5", `{"input_tokens":2,"output_tokens":10}`)
	writeUsageLines(t, p, usagePrompt, pad, first)
	if u := AgentFileUsage(p); len(u) != 1 || u[0].Output != 10 {
		t.Fatalf("first read: %+v", u)
	}
	// The same file, the line already read changed in place (past its head) and a request added.
	changed := strings.Replace(first, `"output_tokens":10`, `"output_tokens":90`, 1)
	writeUsageLines(t, p, usagePrompt, pad, changed,
		usageReply("q1", "claude-opus-5-5", `{"input_tokens":2,"output_tokens":12}`), // q1's later block: +2
		usageReply("q2", "claude-opus-5-5", `{"input_tokens":3,"output_tokens":5}`))
	if u := AgentFileUsage(p); len(u) != 1 || u[0].Input != 5 || u[0].Output != 17 {
		t.Fatalf("after the append: %+v (the lines already read were read again?)", u)
	}
	writeUsageLines(t, p, usagePrompt, usageReply("q9", "claude-haiku-4-5", `{"input_tokens":1,"output_tokens":1}`))
	if u := AgentFileUsage(p); len(u) != 1 || u[0].Model != "claude-haiku-4-5" || u[0].Output != 1 {
		t.Fatalf("after a rewrite: %+v", u)
	}
}

// A fork's transcript starts with its launcher's reply that launched it, copied: that request is the launcher's, and
// only what follows the fork's prompt is its own.
func TestAgentFileUsageSkipsAForksCopiedContext(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent-f1.jsonl")
	writeUsageLines(t, p,
		`{"type":"fork-context-ref","agentId":"f1","parentSessionId":"s","parentLastUuid":"x","contextLength":394}`,
		usageReply("parent", "claude-opus-5-5", `{"input_tokens":2,"cache_read_input_tokens":150000,"output_tokens":300}`),
		usagePrompt,
		usageReply("own", "claude-opus-5-5", `{"input_tokens":4,"output_tokens":8}`))
	if u := AgentFileUsage(p); len(u) != 1 || u[0].CacheRead != 0 || u[0].Output != 8 {
		t.Fatalf("fork usage %+v", u)
	}
}

// Nested subagents count once each, even when the metas name each other in a cycle.
func TestSubagentUsageNestedCycle(t *testing.T) {
	dir := t.TempDir()
	for _, a := range []struct{ id, parent string }{{"c1", "c3"}, {"c2", "c1"}, {"c3", "c2"}} {
		writeUsageLines(t, filepath.Join(dir, "agent-"+a.id+".jsonl"), usagePrompt, usageReply(a.id+"r", "claude-opus-5-5", `{"input_tokens":1,"output_tokens":1}`))
		writeUsageLines(t, filepath.Join(dir, "agent-"+a.id+".meta.json"), `{"agentType":"x","parentAgentId":"`+a.parent+`"}`)
	}
	want := []proto.TokenUsage{
		{ID: "agent:c1", Model: "claude-opus-5-5", Input: 1, Output: 1},
		{ID: "agent:c2", Model: "claude-opus-5-5", Input: 1, Output: 1},
		{ID: "agent:c3", Model: "claude-opus-5-5", Input: 1, Output: 1},
	}
	if u := SubagentUsage(dir, "c1"); !reflect.DeepEqual(u, want) {
		t.Fatalf("usage %+v", u)
	}
}

func TestSubagentsDirOf(t *testing.T) {
	for path, want := range map[string]string{
		"/h/.claude/projects/-w/s1.jsonl":                    "/h/.claude/projects/-w/s1/subagents",
		"/h/.claude/projects/-w/s1/subagents/agent-a1.jsonl": "/h/.claude/projects/-w/s1/subagents",
		"/h/.codex/sessions/2026/11/12/rollout-2026-x.jsonl": "",
		"/h/somewhere/history.json":                          "",
	} {
		if got := SubagentsDirOf(path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	for id, ok := range map[string]bool{"a1b2": true, "areview-77550c8cb6361a57": true, "": false, "../x": false, "a/b": false} {
		if AgentFileID(id) != ok {
			t.Errorf("AgentFileID(%q) = %v", id, !ok)
		}
	}
}

// A team's in-process teammate is left out: its spawn result (which the transcript reads as completed) carries none,
// and a subagent's usage does not walk into a teammate it launched (or what that teammate launched).
