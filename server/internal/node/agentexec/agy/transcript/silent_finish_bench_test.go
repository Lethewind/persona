package transcript

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// longConversation is an export whose one turn made n calls, mostly commands and reads, with an edit in eight and a
// whole file written in thirty.
func longConversation(n int) []byte {
	body := func(lines int) string {
		b, _ := json.Marshal(strings.Repeat("func step() { return }\n", lines))
		return string(b)
	}
	short, long := body(8), body(200)
	var raw strings.Builder
	raw.WriteString(`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-12-20T10:00:00Z","content":"go"}` + "\n")
	for i := range n {
		name, args := "run_command", fmt.Sprintf(`{"CommandLine":"go test ./pkg%d/...","Cwd":"/work","toolSummary":"Run the tests of package %d"}`, i, i)
		switch {
		case i%30 == 7:
			name, args = "write_to_file", fmt.Sprintf(`{"TargetFile":"/work/f%d.go","CodeContent":%s}`, i, long)
		case i%8 == 3:
			name, args = "replace_file_content", fmt.Sprintf(`{"TargetFile":"/work/f%d.go","TargetContent":%s,"ReplacementContent":%s}`, i, short, short)
		case i%2 == 1:
			name, args = "view_file", fmt.Sprintf(`{"AbsolutePath":"/work/f%d.go","StartLine":1,"EndLine":200}`, i)
		}
		fmt.Fprintf(&raw, `{"step_index":%d,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-20T10:00:00Z","tool_calls":[{"name":"default_api:%s","args":%s}]}`+"\n", 2*i+1, name, args)
		fmt.Fprintf(&raw, `{"step_index":%d,"type":"GENERIC","status":"DONE","created_at":"2026-12-20T10:00:00Z","content":%s}`+"\n", 2*i+2, short)
	}
	return []byte(raw.String())
}

// BenchmarkLongConversation reads a long conversation that has grown: its summary for the session list, from steps
// parsed for metadata, and its history for a watched pane.
func BenchmarkLongConversation(b *testing.B) {
	const id = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	raw := longConversation(3000)
	b.Run("list", func(b *testing.B) {
		steps := ParseStepsMeta(raw, id)
		b.ReportAllocs()
		for b.Loop() {
			SummarizeTurn(steps)
		}
	})
	b.Run("watched", func(b *testing.B) {
		steps, _ := ParseSteps(raw, id)
		b.ReportAllocs()
		for b.Loop() {
			MapHistory(steps, time.Time{}, nil)
		}
	})
}
