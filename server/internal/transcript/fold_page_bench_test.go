package transcript

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// codingPage is a page of about n items shaped like long coding sessions: turns of about 170 items, a public paragraph
// every four calls, thoughts and narration between them, and one call in thirty that fails and is tried again.
func codingPage(n int) []proto.Item {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	items := make([]proto.Item, 0, n+4)
	add := func(it proto.Item) {
		it.Seq = len(items) + 1
		it.ID, it.TS = fmt.Sprintf("line-%d#0", it.Seq), at.Add(time.Duration(it.Seq)*time.Second)
		items = append(items, it)
	}
	source := strings.Repeat("line of source code that the edit replaces\\n", 50)
	for call := 0; len(items) < n; call++ {
		if call%80 == 0 {
			add(proto.Item{Role: "user", Kind: proto.KindText, Text: "please look into the failing build and fix it"})
		}
		if call%6 == 1 {
			add(proto.Item{Role: "assistant", Kind: proto.KindThinking, Text: "The package may need its generated files first."})
		}
		if call%10 == 3 {
			add(proto.Item{Role: "assistant", Kind: proto.KindText, Narration: true, Text: "Reading the next file."})
		}
		if call%4 == 0 {
			add(proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Now I will check the next package and its tests."})
		}
		of := call
		if call%30 == 12 {
			of = call - 5 // the call that failed, again
		}
		name, input := "Bash", fmt.Sprintf(`{"command":"go test ./pkg%d/... -count=1","description":"Run the tests of package %d"}`, of, of)
		switch of % 5 {
		case 1:
			name, input = "Read", fmt.Sprintf(`{"file_path":"/work/pkg%d/file.go","offset":%d,"limit":200}`, of, of)
		case 2:
			name, input = "Edit", fmt.Sprintf(`{"file_path":"/work/pkg%d/file.go","old_string":"%s","new_string":"changed"}`, of, source[:44*(1+of%50)])
		}
		id := fmt.Sprintf("toolu_%020d", call)
		add(proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: id, ToolName: name, ToolInput: json.RawMessage(input)})
		add(proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: id, Text: "ok  	example/pkg	0.013s", IsError: call%30 == 7})
	}
	return items
}

// BenchmarkFoldWorkPage folds pages as the phone asks for them: forward for a Claude session, whole for the rest.
func BenchmarkFoldWorkPage(b *testing.B) {
	for _, n := range []int{200, 500, 2000} {
		items := codingPage(n)
		for _, fold := range []struct {
			name string
			run  func([]proto.Item) []proto.Item
		}{{"forward", FoldWorkForward}, {"whole", FoldWork}} {
			b.Run(fmt.Sprintf("%s/%d", fold.name, n), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if out := fold.run(items); len(out) == 0 || len(out) >= len(items) {
						b.Fatalf("%d items folded into %d", len(items), len(out))
					}
				}
			})
		}
	}
}
