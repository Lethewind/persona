package cursor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCursorACPCLIConfigAndPermissionModeRules(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	workDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(workDir, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	readme := filepath.Join(workDir, "README.md")
	if err := os.WriteFile(readme, []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	allowedOutsideDir := filepath.Join(t.TempDir(), "docs")
	if err := os.MkdirAll(allowedOutsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	allowedOutsideFile := filepath.Join(allowedOutsideDir, "guide.md")
	if err := os.WriteFile(allowedOutsideFile, []byte("guide\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	cliConfigPath := filepath.Join(cursorHome, "cli-config.json")
	origCfg := `{
  "approvalMode": "allowlist",
  "autoAcceptWebSearch": true,
  "permissions": {
    "allow": [
      "Shell(npm test)",
      "Shell(make *)",
      "Read(` + filepath.ToSlash(allowedOutsideDir) + `/**)",
      "Write(` + filepath.ToSlash(filepath.Join(workDir, "generated")) + `/**)",
      "WebFetch(domain:example.com)",
      "Mcp(myserver:lookup)"
    ],
    "deny": [
      "Shell(cat)",
      "Read(README.md)"
    ]
  }
}`
	if err := os.WriteFile(cliConfigPath, []byte(origCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	mustJSON := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	cases := []struct {
		name      string
		mode      string
		toolName  string
		toolInput json.RawMessage
		want      bool
	}{
		// A non-matching Shell rule does not auto-approve the command.
		{"npm run build not in allowlist", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": "npm run build"}), false},
		// cli-config.json allowlist rules auto-approve matching commands/tools.
		{"cli-config Shell(npm test)", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": "npm test -- --watch=false"}), true},
		{"cli-config Shell(make *)", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": "make lint"}), true},
		{"cli-config compound all allowed", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": "npm test && make lint"}), true},
		{"cli-config compound one unallowed", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": "npm test && rm -rf /tmp/x"}), false},
		{"cli-config Read outside allowed", proto.ModeDefault, "Read", mustJSON(map[string]string{"file_path": allowedOutsideFile}), true},
		{"cli-config Write allowed", proto.ModeDefault, "Write", mustJSON(map[string]string{"file_path": filepath.Join(workDir, "generated", "out.go")}), true},
		{"cli-config WebFetch allowed", proto.ModeDefault, "WebFetch", mustJSON(map[string]string{"url": "https://example.com/docs"}), true},
		{"cli-config WebFetch other denied", proto.ModeDefault, "WebFetch", mustJSON(map[string]string{"url": "https://other.invalid/docs"}), false},
		{"cli-config autoAcceptWebSearch", proto.ModeDefault, "WebSearch", mustJSON(map[string]string{"query": "golang"}), true},
		{"cli-config Mcp allowed", proto.ModeDefault, "mcp__myserver:lookup", mustJSON(map[string]string{"id": "1"}), true},
		// acceptEdits auto-approves Edit/Write, never Delete.
		{"acceptEdits edit", "acceptEdits", "Edit", mustJSON(map[string]string{"file_path": filepath.Join(workDir, "pkg", "a.go")}), true},
		{"acceptEdits write", "acceptEdits", "Write", mustJSON(map[string]string{"file_path": filepath.Join(workDir, "pkg", "b.go")}), true},
		{"acceptEdits delete still cards", "acceptEdits", "Delete", mustJSON(map[string]string{"file_path": filepath.Join(workDir, "pkg", "a.go")}), false},
		// bypassPermissions (and "bypass" alias) auto-approve everything.
		{"bypass mutating bash", proto.ModeBypass, "Bash", mustJSON(map[string]string{"command": "rm -rf pkg"}), true},
		{"bypass alias delete", "bypass", "Delete", mustJSON(map[string]string{"file_path": filepath.Join(workDir, "pkg", "a.go")}), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := cursorACPAutoApprove(tc.mode, tc.toolName, tc.toolInput, workDir, home)
			if got != tc.want {
				t.Fatalf("cursorACPAutoApprove(%q, %q, %s) = %v, want %v", tc.mode, tc.toolName, string(tc.toolInput), got, tc.want)
			}
		})
	}

	// Verify ~/.cursor/cli-config.json was strictly read-only and never modified.
	afterCfg, err := os.ReadFile(cliConfigPath)
	if err != nil || string(afterCfg) != origCfg {
		t.Fatalf("cli-config.json modified! got=%q want=%q", string(afterCfg), origCfg)
	}
}

func TestCursorACPAlwaysKeysAndDeleteClassification(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	workDir := filepath.Join(home, "project")
	pkgDir := filepath.Join(workDir, "pkg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wantPkgScope := "/" + filepath.ToSlash(pkgDir) + "/**"

	// 1. Verify Delete is not misclassified as Edit when request_permission sends kind:"edit".
	toolName, toolInput, _, alwaysLabel := cursorACPMapTool(
		acpPermissionToolCall{
			ToolCallID: "del-1",
			Kind:       "edit",
			Title:      "Delete `" + filepath.Join(pkgDir, "note.txt") + "`",
		},
		&cursorACPToolCall{
			ToolCallID: "del-1",
			Kind:       "delete",
			RawInput:   json.RawMessage(`{"path":"` + filepath.ToSlash(filepath.Join(pkgDir, "note.txt")) + `"}`),
		},
	)
	if toolName != "Delete" {
		t.Fatalf("toolName = %q, want Delete (must not be misclassified as Edit)", toolName)
	}
	if !strings.Contains(alwaysLabel, "directory") {
		t.Fatalf("Delete alwaysLabel = %q, want directory-scoped label", alwaysLabel)
	}
	if got := cursorACPAlwaysKeys(toolName, toolInput, workDir, home, ""); !slices.Equal(got, []string{"tool:Delete(" + wantPkgScope + ")"}) {
		t.Fatalf("Delete AlwaysKeys = %v, want [tool:Delete(%s)]", got, wantPkgScope)
	}

	// 2. Edit and Write in the same directory share directory-scoped tool:Edit(//dir/**), including relative paths.
	editKeys := cursorACPAlwaysKeys("Edit", json.RawMessage(`{"file_path":"pkg/a.go"}`), workDir, home, "")
	writeKeys := cursorACPAlwaysKeys("Write", json.RawMessage(`{"file_path":"`+filepath.ToSlash(filepath.Join(pkgDir, "b.go"))+`"}`), workDir, home, "")
	wantEdit := []string{"tool:Edit(" + wantPkgScope + ")"}
	if !slices.Equal(editKeys, wantEdit) || !slices.Equal(writeKeys, wantEdit) {
		t.Fatalf("Edit/Write AlwaysKeys = %v / %v, want both %v", editKeys, writeKeys, wantEdit)
	}

	// 3. Read gets directory-scoped tool:Read(//dir/**).
	readKeys := cursorACPAlwaysKeys("Read", json.RawMessage(`{"file_path":"pkg/a.go"}`), workDir, home, "")
	if !slices.Equal(readKeys, []string{"tool:Read(" + wantPkgScope + ")"}) {
		t.Fatalf("Read AlwaysKeys = %v, want [tool:Read(%s)]", readKeys, wantPkgScope)
	}

	// 4. Bash gets tool:Bash outside Inbox, nil in Inbox.
	if got := cursorACPAlwaysKeys("Bash", json.RawMessage(`{"command":"npm run build"}`), workDir, home, ""); !slices.Equal(got, []string{"tool:Bash"}) {
		t.Fatalf("Bash AlwaysKeys = %v, want [tool:Bash]", got)
	}
	if got := cursorACPAlwaysKeys("Bash", json.RawMessage(`{"command":"npm run build"}`), workDir, home, originInbox); len(got) != 0 {
		t.Fatalf("Inbox Bash AlwaysKeys = %v, want nil", got)
	}

	// 5. Known unscoped tools (Search/Grep/Glob/WebFetch/WebSearch/mcp__*) keep tool:<Name> even with path input.
	for _, tool := range []string{"Search", "Grep", "Glob", "WebFetch", "WebSearch", "mcp__docs_search"} {
		got := cursorACPAlwaysKeys(tool, json.RawMessage(`{"path":"/tmp/work","pattern":"foo"}`), workDir, home, "")
		if !slices.Equal(got, []string{"tool:" + tool}) {
			t.Fatalf("%s with path input: AlwaysKeys = %v, want [tool:%s]", tool, got, tool)
		}
	}

	// 6. Unknown tools with path/command inputs still fail closed.
	if got := cursorACPAlwaysKeys("CustomDangerousTool", json.RawMessage(`{"path":"/tmp/work"}`), workDir, home, ""); len(got) != 0 {
		t.Fatalf("unknown tool with path input: AlwaysKeys = %v, want nil", got)
	}
}

func TestCursorACPStreamingToolCallUpdatesTranscriptAndPermissionCard(t *testing.T) {
	t.Parallel()

	// Capture pushed session.items batches from handleACPNotify / handleACPPermission.
	var mu sync.Mutex
	type pushedBatch struct {
		Items   []proto.Item `json:"items"`
		FromSeq int          `json:"from_seq"`
		ToSeq   int          `json:"to_seq"`
		History string       `json:"history"`
	}
	var batches []pushedBatch
	var askedCards []proto.Interaction

	bridgePeer := cursorACPTestPeerPair(t, func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == "interaction.create" {
			var p struct {
				Interaction proto.Interaction `json:"interaction"`
			}
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
			mu.Lock()
			askedCards = append(askedCards, p.Interaction)
			mu.Unlock()
			return proto.Resolution{Allow: proto.Bool(true), Always: true}, nil
		}
		return nil, nil
	}, func(method string, params json.RawMessage) {
		if method == "session.items" {
			var b pushedBatch
			if json.Unmarshal(params, &b) == nil {
				mu.Lock()
				batches = append(batches, b)
				mu.Unlock()
			}
		}
	})

	home := t.TempDir()
	workDir := filepath.Join(home, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	b := newCursorBridgeForTest(home, bridgePeer)
	s := newCursorSessionForTest("cursor-cli-stream-test", "stream-test", "", false, nil)
	s.cwd = workDir
	s.mode = proto.ModeDefault
	s.toolCalls = make(map[string]*cursorACPToolCall)

	notify := func(update map[string]any) {
		raw, err := json.Marshal(map[string]any{
			"sessionId": s.uuid,
			"update":    update,
		})
		if err != nil {
			t.Fatal(err)
		}
		b.handleACPNotify(s, "session/update", raw)
	}

	// Simulate real cursor-agent acp partialToolCall -> refreshToolCall -> in_progress -> request_permission -> completed,
	// including embedded newline in toolCallId and multi-line SQL command.
	callID := "call-1234-composer\nfc_abc_0"
	partialCmd := "APP_ID=42 mycli query --region sg"
	fullCmd := "APP_ID=42 mycli query --region sg --sql \"\nSELECT date, COUNT(*)\nFROM analytics.events\nWHERE dt = '20261208'\nGROUP BY date\n\""

	// 1. Initial partialToolCall: title="Terminal", rawInput={} (must NOT emit "Bash {}"!).
	notify(map[string]any{
		"sessionUpdate": "tool_call",
		"toolCallId":    callID,
		"title":         "Terminal",
		"kind":          "execute",
		"status":        "pending",
		"rawInput":      map[string]any{},
	})
	s.mu.Lock()
	if len(s.items) != 0 {
		s.mu.Unlock()
		t.Fatalf("pending empty tool_call should be deferred, got %d items: %+v", len(s.items), s.items)
	}
	s.mu.Unlock()

	// 2. Intermediate partialToolCall update supplies partial command.
	notify(map[string]any{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    callID,
		"title":         "`" + partialCmd + "`",
		"rawInput":      map[string]any{"command": partialCmd},
	})

	// 3. Final refreshToolCall update supplies full multi-line SQL command.
	notify(map[string]any{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    callID,
		"title":         "`" + fullCmd + "`",
		"rawInput":      map[string]any{"command": fullCmd},
	})

	// 4. toolCallStarted sets status=in_progress with empty rawInput (must NOT erase command!).
	notify(map[string]any{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    callID,
		"status":        "in_progress",
	})

	// 5. session/request_permission omits rawInput and carries backticked title.
	permParams, _ := json.Marshal(map[string]any{
		"sessionId": s.uuid,
		"toolCall": map[string]any{
			"toolCallId": callID,
			"title":      "`" + fullCmd + "`",
			"kind":       "execute",
			"status":     "pending",
			"content":    []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": "Not in allowlist: mycli"}}},
		},
		"options": []any{
			map[string]any{"optionId": "allow-once", "name": "Allow once", "kind": "allow_once"},
			map[string]any{"optionId": "allow-always", "name": "Allow always", "kind": "allow_always"},
			map[string]any{"optionId": "reject-once", "name": "Reject", "kind": "reject_once"},
		},
	})
	resp, rpcErr := b.handleACPPermission(context.Background(), s, permParams)
	if rpcErr != nil {
		t.Fatalf("handleACPPermission: %+v", rpcErr)
	}
	respJSON, _ := json.Marshal(resp)
	if !strings.Contains(string(respJSON), `"allow-once"`) {
		t.Fatalf("handleACPPermission resp = %s, want allow-once", string(respJSON))
	}

	// 6. Completion notification appends tool_result.
	notify(map[string]any{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    callID,
		"status":        "completed",
		"rawOutput":     map[string]any{"stdout": "ok"},
	})

	// Verify permission card had complete multi-line command and computes AlwaysKeys=["tool:Bash"].
	mu.Lock()
	cards := slices.Clone(askedCards)
	mu.Unlock()
	if len(cards) != 1 {
		t.Fatalf("askedCards = %d, want 1", len(cards))
	}
	var cardIn struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(cards[0].ToolInput, &cardIn); err != nil || cardIn.Command != fullCmd {
		t.Fatalf("card tool_input = %s, want command=%q", string(cards[0].ToolInput), fullCmd)
	}
	if cards[0].Summary != fullCmd {
		t.Fatalf("card summary = %q, want %q", cards[0].Summary, fullCmd)
	}
	if gotKeys := cursorACPAlwaysKeys(cards[0].ToolName, cards[0].ToolInput, workDir, home, ""); !slices.Equal(gotKeys, []string{"tool:Bash"}) {
		t.Fatalf("cursorACPAlwaysKeys = %v, want [tool:Bash]", gotKeys)
	}

	// Verify session transcript has [tool_use(fullCmd), tool_result("ok")] and ZERO empty Bash {}.
	s.mu.Lock()
	items := slices.Clone(s.items)
	s.mu.Unlock()
	if len(items) != 2 {
		t.Fatalf("s.items len = %d, want 2: %+v", len(items), items)
	}
	if items[0].Kind != "tool_use" || items[0].ToolName != "Bash" {
		t.Fatalf("items[0] = %+v, want tool_use Bash", items[0])
	}
	var itemIn struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(items[0].ToolInput, &itemIn); err != nil || itemIn.Command != fullCmd {
		t.Fatalf("items[0].ToolInput = %s, want command=%q", string(items[0].ToolInput), fullCmd)
	}
	if items[1].Kind != "tool_result" || items[1].Text != "ok" {
		t.Fatalf("items[1] = %+v, want tool_result ok", items[1])
	}

	// Verify pushed session.items never pushed an empty Bash {} and did push an in-place update
	// with matching ID/Seq and from_seq == to_seq == item.Seq.
	pollCursorACPCondition(t, 2*time.Second, 10*time.Millisecond, func() bool {
		mu.Lock()
		n := len(batches)
		mu.Unlock()
		return n >= 3
	})
	mu.Lock()
	gotBatches := slices.Clone(batches)
	mu.Unlock()
	sawFullUpdate := false
	for _, batch := range gotBatches {
		for _, it := range batch.Items {
			if it.Kind == "tool_use" && it.ToolName == "Bash" {
				var in struct {
					Command string `json:"command"`
				}
				if err := json.Unmarshal(it.ToolInput, &in); err != nil || strings.TrimSpace(in.Command) == "" {
					t.Fatalf("pushed empty Bash tool_use batch: %+v", batch)
				}
				if in.Command == fullCmd && it.ID == items[0].ID && batch.FromSeq == it.Seq && batch.ToSeq == it.Seq {
					sawFullUpdate = true
				}
			}
		}
	}
	if !sawFullUpdate {
		t.Fatalf("expected in-place session.items update with full command and from_seq==to_seq==%d, got batches=%+v", items[0].Seq, gotBatches)
	}

	// Also verify Read tool_call with empty rawInput followed by tool_call_update materializes with file_path.
	readID := "call-read-1"
	notify(map[string]any{
		"sessionUpdate": "tool_call",
		"toolCallId":    readID,
		"title":         "Read File",
		"kind":          "read",
		"status":        "pending",
		"rawInput":      map[string]any{},
	})
	notify(map[string]any{
		"sessionUpdate": "tool_call_update",
		"toolCallId":    readID,
		"title":         "Read README.md",
		"rawInput":      map[string]any{"path": filepath.Join(workDir, "README.md")},
	})
	s.mu.Lock()
	last := s.items[len(s.items)-1]
	s.mu.Unlock()
	if last.Kind != "tool_use" || last.ToolName != "Read" || !strings.Contains(string(last.ToolInput), "README.md") {
		t.Fatalf("streamed Read tool_use = %+v (%s), want Read with file_path", last, string(last.ToolInput))
	}
}

func TestCursorACPPermissionBeforeUpdateBackfillsTranscriptAndPrefersFullTitle(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	workDir := filepath.Join(home, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Unit check: when cached rawInput only has a partial streamed prefix from partialToolCall,
	// session/request_permission's backticked title (which carries formatOperation's full command,
	// including escaped backticks) must win over the partial prefix.
	fullCmd := "echo `date` && mycli query --sql \"\nSELECT 1\n\""
	escapedTitle := "`" + strings.ReplaceAll(fullCmd, "`", "\\`") + "`"
	cached := &cursorACPToolCall{
		ToolCallID: "call-race-1",
		Title:      "`echo `date``",
		Kind:       "execute",
		RawInput:   json.RawMessage(`{"command":"echo ` + "`date`" + `"}`),
		ItemIndex:  -1,
	}
	toolName, toolInput, summary, alwaysLabel := cursorACPMapTool(acpPermissionToolCall{
		ToolCallID: "call-race-1",
		Title:      escapedTitle,
		Kind:       "execute",
	}, cached)
	if toolName != "Bash" || summary != fullCmd || alwaysLabel == "" {
		t.Fatalf("cursorACPMapTool = (%q, %s, %q, %q), want Bash + full command", toolName, string(toolInput), summary, alwaysLabel)
	}
	var parsed struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(toolInput, &parsed); err != nil || parsed.Command != fullCmd {
		t.Fatalf("toolInput = %s, want command=%q", string(toolInput), fullCmd)
	}
	if got := cursorACPAlwaysKeys(toolName, toolInput, workDir, home, ""); !slices.Equal(got, []string{"tool:Bash"}) {
		t.Fatalf("AlwaysKeys = %v, want [tool:Bash]", got)
	}

	// Also verify when tool_call was deferred (rawInput: {}) and permission arrives first,
	// handleACPPermission materializes the tool_use item with the full command immediately.
	bridgePeer := cursorACPTestPeerPair(t, func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == "interaction.create" {
			return proto.Resolution{Allow: proto.Bool(true)}, nil
		}
		return nil, nil
	}, nil)

	b := newCursorBridgeForTest(home, bridgePeer)
	s := newCursorSessionForTest("cursor-cli-race-test", "race-test", "", false, nil)
	s.cwd = workDir
	s.mode = proto.ModeDefault
	s.toolCalls = make(map[string]*cursorACPToolCall)
	rawTC, _ := json.Marshal(map[string]any{
		"sessionId": s.uuid,
		"update": map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "call-race-2",
			"title":         "Terminal",
			"kind":          "execute",
			"status":        "pending",
			"rawInput":      map[string]any{},
		},
	})
	b.handleACPNotify(s, "session/update", rawTC)

	permParams, _ := json.Marshal(map[string]any{
		"sessionId": s.uuid,
		"toolCall": map[string]any{
			"toolCallId": "call-race-2",
			"title":      escapedTitle,
			"kind":       "execute",
			"status":     "pending",
		},
		"options": []any{
			map[string]any{"optionId": "allow-once", "name": "Allow once", "kind": "allow_once"},
		},
	})
	if _, rpcErr := b.handleACPPermission(context.Background(), s, permParams); rpcErr != nil {
		t.Fatalf("handleACPPermission: %+v", rpcErr)
	}
	s.mu.Lock()
	gotItems := slices.Clone(s.items)
	s.mu.Unlock()
	if len(gotItems) != 1 || gotItems[0].ToolName != "Bash" {
		t.Fatalf("expected 1 materialized Bash item, got %+v", gotItems)
	}
	var gotIn struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(gotItems[0].ToolInput, &gotIn); err != nil || gotIn.Command != fullCmd {
		t.Fatalf("materialized tool_input = %s, want %q", string(gotItems[0].ToolInput), fullCmd)
	}
}
