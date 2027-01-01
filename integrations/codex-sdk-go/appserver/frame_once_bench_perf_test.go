package appserver

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

const benchDeltaFrame = `{"jsonrpc":"2.0","method":"item/agentMessage/delta","params":{` +
	`"threadId":"0199f2aa-7c1e-7d33-9b1e-3a5f6c7d8e9f","turnId":"0199f2ab-0000-7d33-9b1e-3a5f6c7d8e9f",` +
	`"itemId":"msg_68f2","delta":" token"}}`

func benchItemFrame(item map[string]any) string {
	b, err := json.Marshal(map[string]any{
		"jsonrpc": JSONRPCVersion,
		"method":  NotifyItemCompleted,
		"params":  map[string]any{"threadId": "th1", "turnId": "tu1", "item": item},
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func BenchmarkFrameDispatch(b *testing.B) {
	cases := []struct{ name, frame string }{
		{"Delta", benchDeltaFrame},
		{"Item2K", benchItemFrame(map[string]any{
			"type": "agentMessage", "id": "msg_1", "phase": "final_answer",
			"text": strings.Repeat("Done. \"quoted\" line\n\u4e2d\u6587 ", 2<<10/27),
		})},
		{"Output256K", benchItemFrame(map[string]any{
			"type": "commandExecution", "id": "cmd_1", "status": "completed",
			"aggregatedOutput": strings.Repeat("ok  \tpkg/path\t0.10s\n", 256<<10/20),
		})},
		{"Response", `{"jsonrpc":"2.0","id":7,"result":{"turn":{"id":"0199f2ab-0000-7d33-9b1e-3a5f6c7d8e9f","status":"inProgress"}}}`},
		{"Malformed", strings.TrimSuffix(benchDeltaFrame, "}")},
	}
	for _, bc := range cases {
		b.Run(bc.name, func(b *testing.B) {
			c := NewClient(NewStdioTransport(strings.NewReader(""), io.Discard), WithEventHandler(func(string, *EventParams) {}))
			line := []byte(bc.frame)
			b.SetBytes(int64(len(line)))
			b.ReportAllocs()
			for b.Loop() {
				c.dispatch(line)
			}
		})
	}
}

func BenchmarkFrameRun1000Deltas(b *testing.B) {
	stream := []byte(strings.Repeat(benchDeltaFrame+"\n", 1000))
	b.SetBytes(int64(len(stream)))
	b.ReportAllocs()
	for b.Loop() {
		events := 0
		c := NewClient(NewStdioTransport(bytes.NewReader(stream), io.Discard), WithEventHandler(func(string, *EventParams) { events++ }))
		if err := c.Run(); err != io.EOF || events != 1000 {
			b.Fatalf("Run = %v after %d events", err, events)
		}
	}
}
