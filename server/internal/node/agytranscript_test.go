//go:build !node_shard || node_agy

package node

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestAgyPaneTranscriptMapping(t *testing.T) {
	// The JSONL example from issue #10236.
	const issue = `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"Show the example file"}
{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-01-01T00:00:01Z","content":"I will read the example.","tool_calls":[{"name":"view_file","args":{"AbsolutePath":"/example/notes.txt"}}]}
{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-01-01T00:00:02Z","content":"sample content"}
{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-01-01T00:00:03Z","content":"The file contains sample content."}
`
	// The ordered-steps fixture from integrations/antigravity/test/map.test.js, serialized as JSONL.
	const companion = `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-05T10:00:00Z","content":"<USER_REQUEST>\nCheck files\n</USER_REQUEST>"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-05T10:00:01Z","thinking":"Listing files first","content":"I will list the directory.","tool_calls":[{"name":"run_command","args":{"CommandLine":"ls -la","toolSummary":"List files"}}]}
{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-11-05T10:00:02Z","content":"Created At: 2026-11-05T10:00:02Z\nOutput:\ntotal 0\n"}
`
	const edges = `{"step_index":0,"type":"PLANNER_RESPONSE","created_at":"2026-01-01","tool_calls":[{"name":"replace_file_content","args":{"TargetFile":"/tmp/a.txt","TargetContent":"old","ReplacementContent":"new"}},{"name":"multi_edit","args":{"edits":[]}},{"name":"ls","args":[1,2]},{"name":"invoke_subagent","args":{}}]}
{"step_index":1,"type":"GENERIC","created_at":"not-a-time","content":"edited","media":[{"mime_type":"image/png","uri":"steps/1/image.png"}]}
{"step_index":2,"type":"GENERIC","content":"multi-edited"}
{"step_index":3,"type":"GENERIC","content":"listed"}
{"step_index":4,"type":"GENERIC","content":"delegated"}
{"step_index":5,"type":"ERROR_MESSAGE","error":"quota"}
`
	type mapped struct {
		seq              int
		role, kind, text string
		tool, input      string
		pair             int // 0 for non-tool items
	}
	for _, tc := range []struct {
		name, fixture string
		toSeq         int
		want          []mapped
	}{
		{"issue_fixture", issue, 4, []mapped{
			{seq: 1, role: "user", kind: "text", text: "Show the example file"},
			{seq: 2, role: "assistant", kind: "text", text: "I will read the example."},
			{seq: 2, role: "assistant", kind: "tool_use", tool: "Read", input: `{"file_path":"/example/notes.txt"}`, pair: 1},
			{seq: 3, role: "user", kind: "tool_result", text: "sample content", pair: 1},
			{seq: 4, role: "assistant", kind: "text", text: "The file contains sample content."},
		}},
		{"companion_fixture", companion, 3, []mapped{
			{seq: 1, role: "user", kind: "text", text: "Check files"},
			{seq: 2, role: "assistant", kind: "thinking", text: "Listing files first"},
			{seq: 2, role: "assistant", kind: "text", text: "I will list the directory."},
			{seq: 2, role: "assistant", kind: "tool_use", tool: "Bash", input: `{"command":"ls -la","description":"List files","toolSummary":"List files"}`, pair: 1},
			{seq: 3, role: "user", kind: "tool_result", text: "total 0\n", pair: 1},
		}},
		{"edge_cases", edges, 6, []mapped{
			{seq: 1, role: "assistant", kind: "tool_use", tool: "Edit", input: `{"file_path":"/tmp/a.txt","new_string":"new","old_string":"old"}`, pair: 1},
			{seq: 1, role: "assistant", kind: "tool_use", tool: "MultiEdit", input: `{"edits":[]}`, pair: 2},
			{seq: 1, role: "assistant", kind: "tool_use", tool: "LS", input: `[1,2]`, pair: 3},
			{seq: 1, role: "assistant", kind: "tool_use", tool: "Agent", input: `{"description":"subagent","prompt":""}`, pair: 4},
			{seq: 2, role: "user", kind: "tool_result", text: "edited", pair: 1},
			{seq: 2, role: "assistant", kind: "image", pair: 1},
			{seq: 3, role: "user", kind: "tool_result", text: "multi-edited", pair: 2},
			{seq: 4, role: "user", kind: "tool_result", text: "listed", pair: 3},
			{seq: 5, role: "user", kind: "tool_result", text: "delegated", pair: 4},
			{seq: 6, role: "assistant", kind: "text", text: "API Error: quota"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			file := agyTestFile(t, root, agyTestID, tc.fixture)
			mtime := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
			if err := os.Chtimes(file, mtime, mtime); err != nil {
				t.Fatal(err)
			}
			brain, err := agyBrain(root, agyTestID)
			if err != nil {
				t.Fatal(err)
			}
			defer brain.Close()
			var n Node
			history, _, err := n.agyRead(brain, file, agyTestID, nil)
			if err != nil {
				t.Fatal(err)
			}
			if history.Seq() != tc.toSeq || len(history.Items()) != len(tc.want) {
				t.Fatalf("to_seq %d, items %+v", history.Seq(), history.Items())
			}
			calls := map[string]int{}
			for i, it := range history.Items() {
				if it.Kind == "tool_use" {
					if it.ToolUseID == "" || calls[it.ToolUseID] != 0 {
						t.Fatalf("missing or duplicate tool-use ID: %+v", it)
					}
					calls[it.ToolUseID] = tc.want[i].pair
				}
				got := mapped{it.Seq, it.Role, it.Kind, it.Text, it.ToolName, string(it.ToolInput), calls[it.ToolUseID]}
				if got != tc.want[i] {
					t.Errorf("item %d = %+v, want %+v", i, got, tc.want[i])
				}
				if tc.name == "edge_cases" && !it.TS.Equal(mtime) {
					t.Errorf("item %d timestamp = %v, want file mtime %v", i, it.TS, mtime)
				}
			}
		})
	}
}

// Match the companion's projection using a synthetic native first USER_INPUT record.
func TestAgyContextResourceHistory(t *testing.T) {
	const user = "Please reply OK.\nKeep this second line."
	const label = "Content of persona-context:///snapshot.txt:\n"
	const context = "<persona-context>Attached context with /compact</persona-context>"
	for _, tc := range []struct{ name, content, want string }{
		{"editor snapshot", "<USER_REQUEST>ask@[file]@[/.persona-snapshot]@[/.persona-snapshot (editor contents)]</USER_REQUEST>", "ask@[file]"},
		{"native first request", "<USER_REQUEST>\n" + label + context + user + "\n</USER_REQUEST>\n<ADDITIONAL_METADATA>clock</ADDITIONAL_METADATA>", user},
		{"unwrapped resource", label + context + user, user},
		{"another Persona URI", "Content of persona-context:///other.txt:\r\n" + context + user, user},
		{"successive resources", label + context + "\n" + label + context + user, user},
		{"no prefix", user, user},
		{"literal label", label + user, label + user},
		{"other URI", "Content of file:///snapshot.txt:\n" + context + user, "Content of file:///snapshot.txt:\n" + user},
		{"similar scheme", "Content of persona-context-extra:///snapshot.txt:\n" + context + user, "Content of persona-context-extra:///snapshot.txt:\n" + user},
		{"quoted label", "Example:\n" + label + user, "Example:\n" + label + user},
		{"incomplete envelope", label + "<persona-context>unfinished", label + "<persona-context>unfinished"},
		{"leading resource with literal context tags", label + "<persona-context><persona-context>inner</persona-context>outer</persona-context>" + user, user},
		{"leading resource with nested prose", label + "<persona-context>outer\n<persona-context>inner</persona-context>\n\nGenerated prose\n</persona-context>\n" + user, user},
		{"trailing resource", user + "\n\n" + label + context, user},
		{"trailing resource with literal context tags", user + "\n\n" + label + "<persona-context><persona-context>inner</persona-context>outer</persona-context>", user},
		{"trailing resource before user prose", user + "\n\n" + label + "<persona-context>generated</persona-context>\n\nMy example: <persona-context>user</persona-context>", user + "\n\nMy example:"},
		{"resources around user prose", user + "\n\n" + label + context + "\n\nkeep me\n\n" + label + context, user + "\n\nkeep me"},
		{"trailing view errors", user + "\n\n<persona-view-errors>bad</persona-view-errors>", user},
		{"malformed trailing URI", user + "\n\nContent of persona-context:// /snapshot.txt:\n" + context, user + "\n\nContent of persona-context:// /snapshot.txt:"},
		{"quoted trailing label", "Example: " + label + context, "Example: Content of persona-context:///snapshot.txt:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content, err := json.Marshal(tc.content)
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			file := agyTestFile(t, root, agyTestID, `{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","content":`+string(content)+"}\n")
			brain, err := agyBrain(root, agyTestID)
			if err != nil {
				t.Fatal(err)
			}
			defer brain.Close()
			var n Node
			history, _, err := n.agyRead(brain, file, agyTestID, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(history.Items()) != 1 || history.Items()[0].Role != "user" || history.Items()[0].Text != tc.want {
				t.Fatalf("history = %+v, want user text %q", history.Items(), tc.want)
			}
		})
	}
}
