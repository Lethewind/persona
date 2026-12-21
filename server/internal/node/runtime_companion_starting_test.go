//go:build !node_shard || node_runtime

package node

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Right after a node starts, the built-in Antigravity companion has not dialled the runtime socket yet. Calls about one
// of its conversations are refused as away (retryable) until it has, never answered as a transcript that does not
// exist (session.item: not_found) or as history that is gone (assistant.handoff), and they reach the companion once it
// connects (#19728). A stdio node enables the companions on itself, a resident node on its shared runtime host.
func TestCompanionSessionWhileCompanionConnecting(t *testing.T) {
	const sid = "agy-19728000-0000-4000-8000-000000000001"
	for _, mode := range []string{"stdio", "resident"} {
		t.Run(mode, func(t *testing.T) {
			n, _ := runtimeNode(t)
			if mode == "stdio" {
				n.autoCompanions = true
			} else {
				n.runtimeHost.autoCompanions = true // set after Listen: no real companion is started
			}
			n.state.put(sid, sessionState{Cwd: identity.AssistantDir(n.home)}) // the assistant's conversation
			item := map[string]any{"session_id": sid, "item_id": "1"}
			away := func(what string, err error) {
				t.Helper()
				if code, _ := refusalOf(t, err); code != "runtime_away" {
					t.Errorf("%s: code %q (%v), want runtime_away", what, code, err)
				}
			}

			_, err := request(t, n, "session.item", item)
			away("session.item before any runtime", err)
			_, err = nodeCall(t, n, "assistant.handoff", map[string]any{"session_id": sid})
			away("assistant.handoff before any runtime", err)

			// Another runtime connects first and does not have it: still away, and not remembered as unclaimed.
			other := dialRuntime(t, n, dshHello())
			other.mu.Lock()
			other.answer = func(string, json.RawMessage) (any, error) {
				return nil, &rpc.Error{Code: codeNotFound, Message: "no such session"}
			}
			other.mu.Unlock()
			_, err = request(t, n, "session.item", item)
			away("session.item with only another runtime", err)
			if len(other.got("session.items")) == 0 {
				t.Fatal("the connected runtime was not asked")
			}

			hello := assistantRuntimeHello()
			hello["runtime"], hello["name"], hello["launcher"] = agyRuntimeID, "Antigravity", agyRuntimeID
			hello["companion_hash"] = builtinAgyPackageHash()
			agy := dialRuntime(t, n, hello)
			question := proto.Item{Seq: 1, Kind: proto.KindText, Role: "user", Text: "Question"}
			answer := proto.Item{Seq: 2, Kind: proto.KindText, Role: "assistant", Text: "Answer"}
			agy.mu.Lock()
			agy.answer = func(method string, _ json.RawMessage) (any, error) {
				switch method {
				case "session.items":
					return map[string]any{"items": []proto.Item{question, answer}}, nil
				case "session.item":
					return question, nil
				}
				return map[string]any{"ok": true}, nil
			}
			agy.mu.Unlock()
			res, err := request(t, n, "session.item", item)
			if err != nil || res["text"] != "Question" {
				t.Fatalf("session.item once connected = %v, %v", res, err)
			}
			raw, err := nodeCall(t, n, "assistant.handoff", map[string]any{"session_id": sid})
			if err != nil {
				t.Fatalf("assistant.handoff once connected: %v", err)
			}
			var got Handoff
			want := Handoff{Recent: []HandoffTurn{{Role: "user", Text: "Question"}, {Role: "assistant", Text: "Answer"}}}
			if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("handoff %s: %v", raw, err)
			}
		})
	}
}

// Sessions that are not a built-in companion's keep the node's own answer while no runtime is connected: a Claude
// session without a transcript, or another runtime's session, is still not_found.
func TestNonCompanionSessionWithoutRuntimeNotFound(t *testing.T) {
	n, _ := runtimeNode(t)
	n.autoCompanions = true
	for _, sid := range []string{"19728000-0000-4000-8000-000000000002", "dsh-19728-missing"} {
		_, err := request(t, n, "session.item", map[string]any{"session_id": sid, "item_id": "1"})
		if code, _ := refusalOf(t, err); code != codeNotFound {
			t.Fatalf("%s: code %q (%v), want %s", sid, code, err, codeNotFound)
		}
	}
}
