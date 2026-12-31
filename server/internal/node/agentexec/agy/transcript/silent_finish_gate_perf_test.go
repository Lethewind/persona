package transcript

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// silentGateNames spells every Persona and native tool in each namespace, prefix and padding an export has used,
// next to near misses that must not be taken for them.
func silentGateNames() []string {
	bare := []string{
		"", "tool", "message_react", "supervision_finish", "interaction_answer", "persona_call", "persona_tool_call",
		"call_mcp_tool", "update_steps", "write_file", "write_to_file", "edit_file", "replace_file_content",
		"multi_replace_file_content", "run_command", "view_file", "notebook_edit", "invoke_subagent", "Bash", "bash",
		"todo_write", "exit_plan_mode", "supervision_finish2", "Supervision_Finish", "a2a_supervision_finish", "task_plan",
	}
	wrap := []string{
		"%s", "default_api:%s", " %s ", "\tdefault_api:%s\n", "default_api: %s", "default_api:default_api:%s",
		"mcp__persona__%s", "mcp__persona_1a2b3c4d__%s", "mcp__other__%s", "mcp__plugin_persona__%s", "mcp__plugin_x_persona__%s",
		"mcp_persona_%s", "mcp_persona_1a2b3c4d_%s", "default_api:mcp_persona_%s", "mcp(persona/%s)", "mcp(persona_1a2b3c4d/%s)",
		"default_api:mcp(persona/%s)", " mcp__persona__%s ", "default_api:mcp__persona__%s", "persona.%s", "other.%s", "mcp__%s",
	}
	var names []string
	for _, w := range wrap {
		for _, b := range bare {
			names = append(names, fmt.Sprintf(w, b))
		}
	}
	return names
}

var silentGateArgs = []string{
	"", "null", "{}", "[]", `["supervision_finish"]`, `"supervision_finish"`, "{", `{"name":"supervision_finish"`,
	`{"visibility":"silent"}`,
	`{"name":"supervision_finish","arguments":{"visibility":"silent"}}`,
	`{"name":"supervision_finish"}`,
	`{"name":" interaction_answer ","arguments":null}`,
	`{"name":"message_react","arguments":{}}`,
	`{"name":"mcp__persona__supervision_finish","arguments":{}}`,
	`{"name":"notify_user","arguments":{}}`,
	`{"name":"persona_call","arguments":{"name":"supervision_finish"}}`,
	`{"name":"supervision_finish","arguments":[1]}`,
	`{"name":"supervision_finish","name":"notify_user"}`,
	`{"name":"supervision_finish","query":"finish"}`,
	`{"query":"finish"}`,
	`{"name":"\"supervision_finish\"","arguments":"{\"visibility\":\"silent\"}"}`,
	`{"ServerName":"persona","ToolName":"supervision_finish","Arguments":{}}`,
	`{"ServerName":"persona_1a2b3c4d","ToolName":"message_react","Arguments":{}}`,
	`{"ServerName":"\"persona\"","ToolName":"\"interaction_answer\"","Arguments":"{}"}`,
	`{"ServerName":"persona","ToolName":"persona_call","Arguments":{"name":"supervision_finish","arguments":{}}}`,
	`{"ServerName":"other","ToolName":"supervision_finish","Arguments":{}}`,
	`{"steps":[{"title":"supervision_finish","status":"done"}]}`,
	`{"Path":"/w/a.md","Content":"x","ArtifactMetadata":{"RequestFeedback":true}}`,
	`{"Path":"/w/a.md","Edits":[{"Target":"a","Replacement":"b"}]}`,
	"{\"Path\":\"/w/\xff\",\"Content\":\"supervision_finish\"}",
}

// checkSilentGate requires the gate to pass every call whose decoded form is one of the tools the tracker reads.
func checkSilentGate(t *testing.T, name, args string) string {
	t.Helper()
	decoded, input := agyTool(name, json.RawMessage(args))
	bare, _ := transcript.PersonaToolCall(proto.Item{ToolName: decoded, ToolInput: input})
	switch bare {
	case "message_react", supervisionFinishBareTool, interactionAnswerBareTool:
		if !mayFinishSilently(name) {
			t.Fatalf("%q %q is %s, but its name ruled it out", name, args, bare)
		}
		return bare
	}
	return ""
}

// TestSilentFinishGateMatchesDecodedCall tries every spelling of a name with every shape of arguments.
func TestSilentFinishGateMatchesDecodedCall(t *testing.T) {
	seen := map[string]int{}
	for _, name := range silentGateNames() {
		for _, args := range silentGateArgs {
			seen[checkSilentGate(t, name, args)]++
		}
	}
	if len(seen) != 4 {
		t.Errorf("not every tool was reached: %v", seen)
	}
}

func FuzzSilentFinishGate(f *testing.F) {
	for i, name := range silentGateNames() {
		f.Add(name, silentGateArgs[i%len(silentGateArgs)])
	}
	f.Fuzz(func(t *testing.T, name, args string) { checkSilentGate(t, name, args) })
}

// TestSilentFinishGateSkipsOrdinaryArguments pins the point of the gate: a large ordinary call costs nothing to rule out.
func TestSilentFinishGateSkipsOrdinaryArguments(t *testing.T) {
	args := json.RawMessage(`{"Path":"/w/a.go","Content":"` + strings.Repeat(`line\n`, 1000) + `"}`)
	if n := testing.AllocsPerRun(20, func() { silentFinishDisposition("default_api:write_file", args, "ok", false, "") }); n > 0 {
		t.Fatalf("ruling out an ordinary call allocates %v times", n)
	}
}
