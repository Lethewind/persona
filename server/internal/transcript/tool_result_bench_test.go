package transcript

import (
	"fmt"
	"strings"
	"testing"
)

// BenchmarkParseToolResults parses the lines a conversation is mostly made of: a call and its result, in the envelope
// Claude Code writes and with the output twice, as it does.
func BenchmarkParseToolResults(b *testing.B) {
	const env = `"parentUuid":"00000000-0000-4000-8000-000000000000","isSidechain":false,"userType":"external","cwd":"/work/project",` +
		`"sessionId":"11111111-2222-4333-8444-555555555555","version":"2.1.0","gitBranch":"feature/reader",`
	const usage = `"usage":{"input_tokens":3,"cache_creation_input_tokens":1520,"cache_read_input_tokens":48211,"output_tokens":412,"service_tier":"standard"}`
	for _, size := range []int{1 << 10, 6 << 10, 60 << 10} {
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			output := strings.Repeat("12\tfunc read(path string) error { return nil }\n", size/47+1)
			lines := [][]byte{
				[]byte(`{` + env + `"type":"assistant","uuid":"a1","timestamp":"2026-11-05T01:00:00.000Z","message":{"id":"m1","role":"assistant","content":[` +
					`{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"cat read.go","description":"Read the file"}}],"stop_reason":"tool_use",` + usage + `},"requestId":"req_1"}`),
				fmt.Appendf(nil, `{`+env+`"type":"user","uuid":"r1","timestamp":"2026-11-05T01:00:01.000Z","message":{"role":"user","content":[`+
					`{"type":"tool_result","tool_use_id":"t1","content":%q,"is_error":false}]},"toolUseResult":{"stdout":%q,"stderr":"","interrupted":false}}`, output, output),
			}
			b.SetBytes(int64(len(lines[0]) + len(lines[1])))
			b.ReportAllocs()
			for b.Loop() {
				var m Meta
				for i, line := range lines {
					if len(ParseLine(i+1, line, &m)) != 1 {
						b.Fatal("no item")
					}
				}
			}
		})
	}
}
