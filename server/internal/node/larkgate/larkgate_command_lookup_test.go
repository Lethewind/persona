package larkgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkCommandLookupFlags(t *testing.T) {
	gates := []proto.CommandGate{exampleGate("")}
	for _, tc := range []struct {
		name, command string
		wantUnknown   bool
		wantCalls     int
	}{
		{"command -p -v lark-cli", `command -p -v lark-cli`, false, 0},
		{"command -p -V lark-cli", `command -p -V lark-cli`, false, 0},
		{"command -pv lark-cli", `command -pv lark-cli`, false, 0},
		{"command -pV lark-cli", `command -pV lark-cli`, false, 0},
		{"command -vp lark-cli", `command -vp lark-cli`, false, 0},
		{"command -v -p lark-cli", `command -v -p lark-cli`, false, 0},
		{"command -v -- lark-cli", `command -v -- lark-cli`, false, 0},
		{"command -p -v gate with read", `command -p -v ex; timeout 20 ex GET /health`, false, 1},
		{"command -pv gate with read", `command -pv ex; timeout 20 ex GET /health`, false, 1},
		{"command -p lark-cli write stays classified", `command -p lark-cli im +messages-send --chat-id oc_example --text hi`, false, 1},
		{"command -p -- lark-cli write stays classified", `command -p -- lark-cli im +messages-send --chat-id oc_example --text hi`, false, 1},
		{"command -p gate write stays classified", `command -p ex POST /messages/example/recall`, false, 1},
		{"command -x -v lark-cli invalid flag stays unknown", `command -x -v lark-cli`, true, 0},
		{"command -- -v lark-cli stays non-lookup", `command -- -v lark-cli`, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := classifyLark(tc.command, gates, t.TempDir(), fakeRisk)
			if v.Unknown != tc.wantUnknown || len(v.Calls) != tc.wantCalls {
				t.Fatalf("classifyLark(%q): unknown=%v calls=%d (nonCall=%v), want unknown=%v calls=%d",
					tc.command, v.Unknown, len(v.Calls), v.NonCallMentionsGateOrCLI, tc.wantUnknown, tc.wantCalls)
			}
		})
	}
}
