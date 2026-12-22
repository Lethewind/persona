package mcpserver

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestReadonlyRoutineDirectCatalog(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	t.Setenv(assistantwire.CodexReadonlyRoutineEnv, "1")
	for _, mode := range []string{"plain", "folded", "compact"} {
		t.Run(mode, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{
				"folding": mode != "plain", "sota_surface": mode == "compact",
				"tools": []foldNodeTool{
					{Name: "kb_get"}, {Name: "schedule_state_set", DeferLoading: true},
					{Name: "kb_list", DeferLoading: true}, {Name: "mail_send"}, {Name: "secret_run", DeferLoading: true},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			rec := installFoldRecorder(t, body, nil)
			ctx := context.Background()
			snapshot, err := listToolsOnce(ctx, toolSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, tool := range snapshot.Tools {
				names = append(names, tool["name"].(string))
			}
			want := []string{"kb_get", "kb_list", "schedule_state_set"}
			if mode != "plain" {
				want = append(want, foldSearchTool)
			}
			if !slices.Equal(names, want) {
				t.Fatalf("tools = %v, want %v", names, want)
			}
			if strings.Contains(initializeInstructions(ctx, "", "codex"), foldCallTool) {
				t.Fatal("suggested the blocked dispatcher")
			}
			if mode != "plain" {
				answer, e := handle(ctx, "test", foldCallRequest(t, foldSearchTool, map[string]any{"names": []string{"kb_list", "mail_send"}}))
				if e != nil {
					t.Fatal(e)
				}
				if text, failed := foldResultText(t, answer); failed || !strings.Contains(text, "kb_list") || strings.Contains(text, "mail_send") {
					t.Fatalf("unexpected search result: %s", text)
				}
			}
			for _, name := range []string{"kb_list", "schedule_state_set"} {
				if _, e := handle(ctx, "test", foldCallRequest(t, name, map[string]any{})); e != nil {
					t.Fatal(e)
				}
			}
			for _, name := range []string{"mail_send", "secret_run", foldCallTool, legacyAgyCallName, workSearchName} {
				if _, e := handle(ctx, "test", foldCallRequest(t, name, map[string]any{"name": "mail_send"})); e == nil {
					t.Fatalf("accepted %q", name)
				}
			}
			if calls := rec.callRequests(); len(calls) != 2 {
				t.Fatalf("forwarded %d calls", len(calls))
			}
		})
	}
}

func TestReadonlyRoutineTimelineOnly(t *testing.T) {
	got := readonlyRoutineCall("kb_update", json.RawMessage(`{"kind":"projects","id":"test","log":"new entry","op_id":"example"}`))
	if !strings.Contains(string(got), `"create":false`) || !strings.Contains(string(got), `"op_id":"example"`) {
		t.Fatal("rejected timeline append")
	}
	for _, args := range []string{
		`{"kind":"projects","id":"test","log":"new entry","create":true}`,
		`{"kind":"chats","id":"test","log":"new entry"}`,
		`{"kind":"projects","id":"test","log":"new entry","merge_into":"other"}`,
		`{"kind":"projects","id":"test","log":"new entry","Summary":"replace"}`,
		`{"kind":"projects","id":"test","log":"new entry","id":"other"}`,
		`{"kind":"projects","id":"test","log":""}`,
		`{"kind":"projects","log":"new entry"}`,
	} {
		if readonlyRoutineCall("kb_update", json.RawMessage(args)) != nil {
			t.Errorf("accepted %s", args)
		}
	}
}
