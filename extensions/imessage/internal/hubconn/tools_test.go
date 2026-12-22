package hubconn

// tools_test.go replays the hub read-tool parity golden written by T16271-2 from the built-in Remote at the
// pinned persona commit (../../testdata/parity/hub/tools.json and tool_calls.json): the embedded tools list is
// byte-for-byte the rendered list the built-in served, and each of the three tool cases (imessage_chats,
// imessage_read, imessage_search) must reproduce both the model-facing text (Remote.Call) and the subscription JSON
// (Remote.CallJSON) against the same scripted node answers. Every content read carries keep=contacts with the
// built-in's clamped parameters; a not_handed gate answers the built-in's exact errNotHanded sentence; an unknown
// tool name is unknown_method on the protocol surface. The replay runs under a stderr pipe and must stay silent.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/imessage/internal/imessagewire"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// parityMacName is the display name the T16271-2 writer's personaRemote used ("示例 Mac"); the tool text prefixes
// it, so the replay Conn must name the Mac exactly that.
const parityMacName = "示例 Mac"

func parityName() func() string { return func() string { return parityMacName } }

// toolCallGolden is one testdata/parity/hub/tool_calls.json case.
type toolCallGolden struct {
	Tool    string                     `json:"tool"`
	Args    json.RawMessage            `json:"args"`
	Answers map[string]json.RawMessage `json:"answers"`
	Text    string                     `json:"text"`
	JSON    json.RawMessage            `json:"json"`
}

func loadToolCallsGolden(t *testing.T) []toolCallGolden {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "parity", "hub", "tool_calls.json"))
	if err != nil {
		t.Fatalf("read tool_calls golden: %v", err)
	}
	var cases []toolCallGolden
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatalf("decode tool_calls golden: %v", err)
	}
	if len(cases) != 3 {
		t.Fatalf("tool_calls cases = %d, want 3", len(cases))
	}
	return cases
}

// TestEmbeddedToolsJSONMatchesParityFile pins the slice's first step: the embedded copy in this package is the
// parity writer's rendered tools.json byte for byte, and go:embed serves exactly those bytes.
func TestEmbeddedToolsJSONMatchesParityFile(t *testing.T) {
	parity, err := os.ReadFile(filepath.Join("..", "..", "testdata", "parity", "hub", "tools.json"))
	if err != nil {
		t.Fatalf("read parity tools.json: %v", err)
	}
	embeddedFile, err := os.ReadFile("tools.json") // the package test cwd is internal/hubconn
	if err != nil {
		t.Fatalf("read embedded tools.json: %v", err)
	}
	if !bytes.Equal(embeddedFile, parity) {
		t.Fatal("internal/hubconn/tools.json differs from testdata/parity/hub/tools.json")
	}
	if !bytes.Equal(embeddedToolsJSON, parity) {
		t.Fatal("go:embed tools.json bytes differ from the parity file")
	}

	tools := ToolDefinitions()
	if len(tools) != 3 {
		t.Fatalf("ToolDefinitions = %d tools, want 3", len(tools))
	}
	wantNames := []string{toolChats, toolRead, toolSearch}
	for i, want := range wantNames {
		if tools[i].Name != want {
			t.Errorf("tool %d name = %q, want %q", i, tools[i].Name, want)
		}
		if strings.TrimSpace(tools[i].Description) == "" || len(tools[i].InputSchema) == 0 {
			t.Errorf("tool %q has no description or schema", want)
		}
	}
	// The protocol list wraps the array in {"tools": [...]}.
	raw, err := json.Marshal(wire.ConnectorTools{Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(raw, &listed); err != nil || len(listed.Tools) != 3 {
		t.Fatalf("tools.list shape: %v (%s)", err, raw)
	}
}

// TestToolCallsParityGolden replays every tool_calls case through ToolCall and the connector.tools.call handler.
func TestToolCallsParityGolden(t *testing.T) {
	cases := loadToolCallsGolden(t)
	now := parseMetaNow(t, loadMetaNow(t))
	ctx := context.Background()

	for _, tc := range cases {
		t.Run(tc.Tool, func(t *testing.T) {
			node := &scriptedNode{answers: tc.Answers}
			c := New(Config{
				Machine: testMacID,
				Name:    parityName(),
				Nodes:   node.call,
				Now:     fixedAt(now),
				Zone:    time.UTC,
			})

			var stderr string
			stderr = captureStderr(t, func() {
				text, data, err := c.ToolCall(ctx, tc.Tool, tc.Args)
				if err != nil {
					t.Fatalf("ToolCall %s: %v", tc.Tool, err)
				}
				if text != tc.Text {
					t.Errorf("text differs from the built-in golden\n got: %q\nwant: %q", text, tc.Text)
				}
				assertJSONEqual(t, data, tc.JSON)
			})
			if strings.TrimSpace(stderr) != "" {
				t.Errorf("tool parity run wrote stderr:\n%s", stderr)
			}

			calls := node.recorded()
			if len(calls) != 1 {
				t.Fatalf("%s made %d node calls, want exactly one", tc.Tool, len(calls))
			}
			call := calls[0]
			var params map[string]any
			if err := json.Unmarshal([]byte(call.Params), &params); err != nil {
				t.Fatalf("params %s: %v", call.Params, err)
			}
			if params["id"] != imessagewire.ID || params["keep"] != imessagewire.KeepContacts {
				t.Errorf("%s params = %s, want id=%s keep=contacts", tc.Tool, call.Params, imessagewire.ID)
			}
			switch tc.Tool {
			case toolChats:
				if call.Method != imessagewire.MethodChats {
					t.Errorf("method = %s, want connector.chats", call.Method)
				}
				if params["limit"] != float64(30) {
					t.Errorf("chats limit = %v, want default 30", params["limit"])
				}
			case toolRead:
				if call.Method != imessagewire.MethodOlder {
					t.Errorf("method = %s, want connector.older", call.Method)
				}
				if params["chat"] != "imessage-000000000001" || params["limit"] != float64(5) {
					t.Errorf("read params = %s, want chat imessage-000000000001 limit 5", call.Params)
				}
			case toolSearch:
				if call.Method != imessagewire.MethodSearch {
					t.Errorf("method = %s, want connector.search", call.Method)
				}
				// The exact parameter object the built-in sent (map keys sort on the wire).
				wantParams := `{"days":365,"id":"imessage","keep":"contacts","limit":20,"query":"周五"}`
				if call.Params != wantParams {
					t.Errorf("search params = %s, want %s", call.Params, wantParams)
				}
			}

			// The protocol handler path runs the same ported handler on its own conn and returns the text in
			// ConnectorCallResult.Text (the JSON answer is served by catalog.call, covered in catalog_test).
			hnode := &scriptedNode{answers: tc.Answers}
			hc := New(Config{
				Machine: testMacID, Name: parityName(), Nodes: hnode.call, Now: fixedAt(now), Zone: time.UTC,
			})
			callParams, _ := json.Marshal(wire.ConnectorCallParams{
				Contribution: imessagewire.ID, Name: tc.Tool, Args: tc.Args,
			})
			res, err := hc.Handle(ctx, "tools.call", callParams)
			if err != nil {
				t.Fatalf("Handle tools.call %s: %v", tc.Tool, err)
			}
			cr, ok := res.(wire.ConnectorCallResult)
			if !ok {
				t.Fatalf("tools.call result type %T", res)
			}
			if cr.Text != tc.Text {
				t.Errorf("handler text differs\n got: %q\nwant: %q", cr.Text, tc.Text)
			}
		})
	}
}

// loadMetaNow reads testdata/parity/meta.json's fixed instant.
func loadMetaNow(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "parity", "meta.json"))
	if err != nil {
		t.Fatalf("read meta golden: %v", err)
	}
	var meta struct {
		Now string `json:"now"`
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		t.Fatalf("decode meta: %v", err)
	}
	return meta.Now
}

// TestToolsCallUnknownMethod pins the protocol boundary: a tool name tools.list did not declare is
// unknown_method through Handle (the direct ToolCall error keeps the built-in's "unknown tool" sentence).
func TestToolsCallUnknownMethod(t *testing.T) {
	c := New(Config{Machine: testMacID, Name: testName(), Nodes: func(context.Context, string, string, any, any) error {
		return nil
	}})
	params, _ := json.Marshal(wire.ConnectorCallParams{Contribution: imessagewire.ID, Name: "imessage_send"})
	_, err := c.Handle(context.Background(), "tools.call", params)
	var coded *ext.Error
	if !asExtError(err, &coded) || coded.Code != wire.ErrorCodeUnknownMethod {
		t.Fatalf("tools.call unknown name = %v, want *ext.Error %s", err, wire.ErrorCodeUnknownMethod)
	}
	if _, _, err := c.ToolCall(context.Background(), "imessage_send", nil); err == nil ||
		!strings.Contains(err.Error(), "unknown tool imessage_send") {
		t.Fatalf("ToolCall unknown name error = %v", err)
	}

	// An unknown namespace method still uses the connector-prefixed unknown_method message.
	_, err = c.Handle(context.Background(), "tools.nope", json.RawMessage(`{"contribution":"imessage"}`))
	if !asExtError(err, &coded) || coded.Code != wire.ErrorCodeUnknownMethod {
		t.Fatalf("tools.nope = %v, want unknown_method", err)
	}
}

// TestToolsNotHandedText pins the gate sentence: when the Mac read comes back as the host's not_handed refusal,
// the tool answers the built-in's exact errNotHanded text and clears the Inbox memory.
func TestToolsNotHandedText(t *testing.T) {
	cases := loadToolCallsGolden(t)
	node := &scriptedNode{answers: cases[0].Answers}
	node.refuse(imessagewire.MethodChats, ErrNotHanded)
	c := New(Config{Machine: testMacID, Name: parityName(), Nodes: node.call, Now: time.Now, Zone: time.UTC})
	ctx := context.Background()

	_, _, err := c.ToolCall(ctx, toolChats, json.RawMessage(`{}`))
	if err == nil || err.Error() != errNotHandedText {
		t.Fatalf("gated chats error = %v, want %q", err, errNotHandedText)
	}
	if things := c.Collect(ctx); len(things) != 0 {
		t.Errorf("not_handed tool read left %d Inbox things", len(things))
	}

	params, _ := json.Marshal(wire.ConnectorCallParams{Contribution: imessagewire.ID, Name: toolChats})
	_, err = c.Handle(ctx, "tools.call", params)
	if err == nil || err.Error() != errNotHandedText {
		t.Fatalf("handler gated error = %v, want %q", err, errNotHandedText)
	}
}

// TestToolArgumentValidationAndClamps ports the built-in's argument checks and clamp table.
func TestToolArgumentValidationAndClamps(t *testing.T) {
	ctx := context.Background()
	// Minimal successful pages so a call that passes validation records its params and returns.
	answers := map[string]json.RawMessage{
		imessagewire.MethodChats:  json.RawMessage(`{"chats":[]}`),
		imessagewire.MethodOlder:  json.RawMessage(`{"chat":{"id":"imessage-000000000001","name":"张三","members":[]},"messages":[]}`),
		imessagewire.MethodSearch: json.RawMessage(`{"hits":[]}`),
	}

	t.Run("validation", func(t *testing.T) {
		node := &scriptedNode{answers: answers}
		c := New(Config{Machine: testMacID, Name: parityName(), Nodes: node.call, Zone: time.UTC})
		_, _, err := c.ToolCall(ctx, toolRead, json.RawMessage(`{"chat":"+15550100"}`))
		want := "chat must be a conversation id from imessage_chats or imessage_search (imessage-<12 hex>)"
		if err == nil || err.Error() != want {
			t.Errorf("bad chat id error = %v, want %q", err, want)
		}
		_, _, err = c.ToolCall(ctx, toolSearch, json.RawMessage(`{"query":" "}`))
		if err == nil || err.Error() != "query is empty" {
			t.Errorf("blank query error = %v, want %q", err, "query is empty")
		}
		if _, _, err := c.ToolCall(ctx, toolChats, json.RawMessage(`{not-json`)); err == nil ||
			!strings.HasPrefix(err.Error(), "arguments:") {
			t.Errorf("malformed args error = %v, want arguments: wrap", err)
		}
		if calls := node.recorded(); len(calls) != 0 {
			t.Errorf("validation failures must not reach the Mac, got %d calls", len(calls))
		}
	})

	t.Run("clamps", func(t *testing.T) {
		clampCases := []struct {
			tool   string
			args   string
			method string
			want   map[string]float64
		}{
			{toolChats, `{"limit":999}`, imessagewire.MethodChats, map[string]float64{"limit": 100}},
			{toolChats, `{"limit":0}`, imessagewire.MethodChats, map[string]float64{"limit": 30}},
			{toolChats, `{"limit":-7}`, imessagewire.MethodChats, map[string]float64{"limit": 30}},
			{toolRead, `{"chat":"imessage-000000000001","limit":999}`, imessagewire.MethodOlder, map[string]float64{"limit": 200}},
			{toolRead, `{"chat":"imessage-000000000001","limit":0}`, imessagewire.MethodOlder, map[string]float64{"limit": 40}},
			{toolRead, `{"chat":"imessage-000000000001","limit":5}`, imessagewire.MethodOlder, map[string]float64{"limit": 5}},
			{toolSearch, `{"query":"x","limit":999,"days":99999}`, imessagewire.MethodSearch, map[string]float64{"limit": 50, "days": 3650}},
			{toolSearch, `{"query":"x"}`, imessagewire.MethodSearch, map[string]float64{"limit": 20, "days": 365}},
		}
		for _, tc := range clampCases {
			node := &scriptedNode{answers: answers}
			c := New(Config{Machine: testMacID, Name: parityName(), Nodes: node.call, Zone: time.UTC})
			if _, _, err := c.ToolCall(ctx, tc.tool, json.RawMessage(tc.args)); err != nil {
				t.Fatalf("%s %s: %v", tc.tool, tc.args, err)
			}
			calls := node.recorded()
			if len(calls) != 1 || calls[0].Method != tc.method {
				t.Fatalf("%s %s: calls = %+v", tc.tool, tc.args, calls)
			}
			var params map[string]any
			if err := json.Unmarshal([]byte(calls[0].Params), &params); err != nil {
				t.Fatal(err)
			}
			for key, want := range tc.want {
				if got, ok := params[key].(float64); !ok || got != want {
					t.Errorf("%s %s: %s = %v, want %v (params %s)", tc.tool, tc.args, key, params[key], want, calls[0].Params)
				}
			}
			if params["keep"] != imessagewire.KeepContacts {
				t.Errorf("%s params lack keep=contacts: %s", tc.tool, calls[0].Params)
			}
		}
	})
}

// TestToolEmptyAnswersTexts pins the empty-result sentences the ported text builders produce.
func TestToolEmptyAnswersTexts(t *testing.T) {
	ctx := context.Background()
	c := New(Config{
		Machine: testMacID, Name: parityName(), Zone: time.UTC,
		Nodes: func(_ context.Context, _ string, method string, _ any, out any) error {
			switch method {
			case imessagewire.MethodChats:
				return json.Unmarshal([]byte(`{"chats":[]}`), out)
			case imessagewire.MethodOlder:
				return json.Unmarshal([]byte(`{"chat":{"id":"imessage-1","name":"空"},"messages":[]}`), out)
			case imessagewire.MethodSearch:
				return json.Unmarshal([]byte(`{"hits":[]}`), out)
			}
			return nil
		},
	})
	if text, _, err := c.ToolCall(ctx, toolChats, json.RawMessage(`{}`)); err != nil || text != "没有会话。" {
		t.Errorf("empty chats text = %q, %v", text, err)
	}
	if text, _, err := c.ToolCall(ctx, toolRead, json.RawMessage(`{"chat":"imessage-000000000001"}`)); err != nil ||
		!strings.Contains(text, "（没有消息）") {
		t.Errorf("empty read text = %q, %v", text, err)
	}
	if text, _, err := c.ToolCall(ctx, toolSearch, json.RawMessage(`{"query":"不存在"}`)); err != nil ||
		text != "没有找到含「不存在」的消息。" {
		t.Errorf("empty search text = %q, %v", text, err)
	}
}
