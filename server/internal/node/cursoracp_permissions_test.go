//go:build !node_shard || node_cursoracp

package node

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

	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCursorACPAutoApproveReadOnlyAndCLIConfigRules(t *testing.T) {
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
		// Strictly read-only Bash commands auto-approve in default mode.
		{"readonly git status", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": "git status --short"}), true},
		{"readonly git log", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": "git log -n 3 --oneline"}), true},
		{"readonly git branch", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": "git branch --show-current"}), true},
		{"readonly chained cd+echo+git", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": `cd ` + filepath.ToSlash(workDir) + ` && git status --short && echo "---" && git log -n 2 --oneline && echo "---" && git branch --show-current`}), true},
		{"cd outside cwd still cards", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": `cd ` + filepath.Dir(outsideFile) + ` && pwd`}), false}, {"cd outside cwd spelled from / still cards", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": `cd /` + strings.Replace(filepath.ToSlash(filepath.Dir(outsideFile)), ":", "", 1) + ` && pwd`}), false},
		{"echo redirect still cards", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": `echo hi > out.txt`}), false},
		{"echo var expansion still cards", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": `echo "$HOME"`}), false},
		{"readonly pwd", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": "pwd"}), true},
		{"readonly ls", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": "ls -la pkg"}), true},
		// Deny rule in cli-config.json overrides built-in read-only default.
		{"denied cat by cli-config", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": "cat pkg/a.go"}), false},
		{"denied README read by cli-config", proto.ModeDefault, "Read", mustJSON(map[string]string{"file_path": readme}), false},
		// Mutating or sensitive Bash commands still require a card in default mode.
		{"mutating bash", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": "rm -rf pkg"}), false},
		{"redirect bash", proto.ModeDefault, "Bash", mustJSON(map[string]string{"command": "echo hi > out.txt"}), false},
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
		// Workspace read/search auto-approve; outside-workspace read still cards.
		{"workspace read inside cwd", proto.ModeDefault, "Read", mustJSON(map[string]string{"file_path": filepath.Join(workDir, "pkg", "main.go")}), true},
		{"outside workspace read cards", proto.ModeDefault, "Read", mustJSON(map[string]string{"file_path": outsideFile}), false},
		{"workspace search inside cwd", proto.ModeDefault, "Search", mustJSON(map[string]string{"pattern": "foo", "path": workDir}), true},
		{"outside workspace search cards", proto.ModeDefault, "Search", mustJSON(map[string]string{"pattern": "foo", "path": filepath.Dir(outsideFile)}), false},
		// acceptEdits auto-approves Edit/Write, never Delete or mutating Bash.
		{"acceptEdits edit", "acceptEdits", "Edit", mustJSON(map[string]string{"file_path": filepath.Join(workDir, "pkg", "a.go")}), true},
		{"acceptEdits write", "acceptEdits", "Write", mustJSON(map[string]string{"file_path": filepath.Join(workDir, "pkg", "b.go")}), true},
		{"acceptEdits delete still cards", "acceptEdits", "Delete", mustJSON(map[string]string{"file_path": filepath.Join(workDir, "pkg", "a.go")}), false},
		{"acceptEdits mutating bash still cards", "acceptEdits", "Bash", mustJSON(map[string]string{"command": "rm -rf pkg"}), false},
		// bypassPermissions (and "bypass" alias) auto-approve everything.
		{"bypass mutating bash", proto.ModeBypass, "Bash", mustJSON(map[string]string{"command": "rm -rf pkg"}), true},
		{"bypass alias delete", "bypass", "Delete", mustJSON(map[string]string{"file_path": filepath.Join(workDir, "pkg", "a.go")}), true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := cursor.ECursorACPAutoApprove(tc.mode, tc.toolName, tc.toolInput, workDir, home)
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
	home := t.TempDir()
	workDir := filepath.Join(home, "project")
	pkgDir := filepath.Join(workDir, "pkg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wantPkgScope := "/" + filepath.ToSlash(pkgDir) + "/**"

	// 1. Verify Delete is not misclassified as Edit when request_permission sends kind:"edit".
	toolName, toolInput, _, alwaysLabel := cursor.ECursorACPMapTool(
		cursor.EAcpPermissionToolCall{
			ToolCallID: "del-1",
			Kind:       "edit",
			Title:      "Delete `" + filepath.Join(pkgDir, "note.txt") + "`",
		},
		&cursor.ECursorACPToolCall{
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
	if got := cursor.ECursorACPAlwaysKeys(toolName, toolInput, workDir, home, ""); !slices.Equal(got, []string{"tool:Delete(" + wantPkgScope + ")"}) {
		t.Fatalf("Delete AlwaysKeys = %v, want [tool:Delete(%s)]", got, wantPkgScope)
	}

	// 2. Edit and Write in the same directory share directory-scoped tool:Edit(//dir/**), including relative paths.
	editKeys := cursor.ECursorACPAlwaysKeys("Edit", json.RawMessage(`{"file_path":"pkg/a.go"}`), workDir, home, "")
	writeKeys := cursor.ECursorACPAlwaysKeys("Write", json.RawMessage(`{"file_path":"`+filepath.ToSlash(filepath.Join(pkgDir, "b.go"))+`"}`), workDir, home, "")
	wantEdit := []string{"tool:Edit(" + wantPkgScope + ")"}
	if !slices.Equal(editKeys, wantEdit) || !slices.Equal(writeKeys, wantEdit) {
		t.Fatalf("Edit/Write AlwaysKeys = %v / %v, want both %v", editKeys, writeKeys, wantEdit)
	}

	// 3. Read gets directory-scoped tool:Read(//dir/**).
	readKeys := cursor.ECursorACPAlwaysKeys("Read", json.RawMessage(`{"file_path":"pkg/a.go"}`), workDir, home, "")
	if !slices.Equal(readKeys, []string{"tool:Read(" + wantPkgScope + ")"}) {
		t.Fatalf("Read AlwaysKeys = %v, want [tool:Read(%s)]", readKeys, wantPkgScope)
	}

	// 4. Bash gets tool:Bash outside Inbox, nil in Inbox.
	if got := cursor.ECursorACPAlwaysKeys("Bash", json.RawMessage(`{"command":"npm run build"}`), workDir, home, ""); !slices.Equal(got, []string{"tool:Bash"}) {
		t.Fatalf("Bash AlwaysKeys = %v, want [tool:Bash]", got)
	}
	if got := cursor.ECursorACPAlwaysKeys("Bash", json.RawMessage(`{"command":"npm run build"}`), workDir, home, originInbox); len(got) != 0 {
		t.Fatalf("Inbox Bash AlwaysKeys = %v, want nil", got)
	}

	// 5. Known unscoped tools (Search/Grep/Glob/WebFetch/WebSearch/mcp__*) keep tool:<Name> even with path input.
	for _, tool := range []string{"Search", "Grep", "Glob", "WebFetch", "WebSearch", "mcp__docs_search"} {
		got := cursor.ECursorACPAlwaysKeys(tool, json.RawMessage(`{"path":"/tmp/work","pattern":"foo"}`), workDir, home, "")
		if !slices.Equal(got, []string{"tool:" + tool}) {
			t.Fatalf("%s with path input: AlwaysKeys = %v, want [tool:%s]", tool, got, tool)
		}
	}

	// 6. Unknown tools with path/command inputs still fail closed.
	if got := cursor.ECursorACPAlwaysKeys("CustomDangerousTool", json.RawMessage(`{"path":"/tmp/work"}`), workDir, home, ""); len(got) != 0 {
		t.Fatalf("unknown tool with path input: AlwaysKeys = %v, want nil", got)
	}
}

func TestCursorACPPermissionModePersistenceResumeAndLoad(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cursorHome := filepath.Join(home, ".cursor")
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	uuid := "eeee5555-5555-4555-8555-555555555555"
	wantSID := cursor.ECursorIDPrefix + uuid
	useFakeCursorACP(t, cursorHome, "normal", uuid, traceFile)

	// Short idle timeout so worker is reclaimed and reloaded via session/load.
	t.Cleanup(setCursorACPIdleTimeoutForTest(200 * time.Millisecond))

	n, _, asked, cleanup1 := setupCursorACPTestNode(t, home, func(ix proto.Interaction) proto.Resolution {
		yes := true
		return proto.Resolution{Allow: &yes}
	})

	// 1. Start with bypassPermissions: mutating RUN_PERM must auto-approve with 0 user cards!
	rawRes, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"permission_mode": proto.ModeBypass,
		"prompt":          "RUN_PERM bypass-start",
	})
	if err != nil {
		t.Fatalf("session.start bypass: %v", err)
	}
	if !strings.Contains(string(rawRes), `"permission_mode":"bypassPermissions"`) {
		t.Fatalf("start row missing bypassPermissions: %s", string(rawRes))
	}
	waitCursorACPTrace(t, traceFile, "perm_response", 1)
	if len(*asked) != 0 {
		t.Fatalf("bypassPermissions start showed %d cards, want 0", len(*asked))
	}

	// Verify state was persisted in session dir (never in cli-config.json).
	st := cursor.EReadCursorACPState(filepath.Join(cursorHome, "acp-sessions", uuid))
	if st.PermissionMode != proto.ModeBypass {
		t.Fatalf("persisted PermissionMode = %q, want %q", st.PermissionMode, proto.ModeBypass)
	}

	// 2. Wait for idle reclaim, then send another RUN_PERM: session/load MUST preserve bypassPermissions (still 0 cards!).
	waitCursorACPIdleReclaimed(t, filepath.Join(cursorHome, "acp-sessions", uuid))
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": wantSID,
		"text":       "RUN_PERM after-load",
	}); err != nil {
		t.Fatalf("session.send after load: %v", err)
	}
	waitCursorACPTrace(t, traceFile, "session/load", 1)
	waitCursorACPTrace(t, traceFile, "perm_response", 2)
	if len(*asked) != 0 {
		t.Fatalf("after session/load in bypassPermissions showed %d cards, want 0", len(*asked))
	}

	// 3. Stop the first node (simulating personad restart) and start a fresh Node;
	// verify persisted bypassPermissions is restored, then resume with explicit acceptEdits.
	cleanup1()
	n2, _, asked2, _ := setupCursorACPTestNode(t, home, func(ix proto.Interaction) proto.Resolution {
		yes := true
		return proto.Resolution{Allow: &yes}
	})
	// Before resume, sessions.list must already report persisted bypassPermissions (not reset to default!).
	pollCursorACPCondition(t, 3*time.Second, 50*time.Millisecond, func() bool {
		raw, err := nodeCall(t, n2, "sessions.list", map[string]any{})
		return err == nil && strings.Contains(string(raw), wantSID) && strings.Contains(string(raw), `"permission_mode":"bypassPermissions"`)
	})

	// Resume with explicit acceptEdits -> s.ModeForTest() updates to acceptEdits and persists; mutating Bash now prompts (1 card).
	resumeRaw, err := nodeCall(t, n2, "session.start", map[string]any{
		"cwd":               workDir,
		"launcher":          "cursor",
		"resume_session_id": wantSID,
		"permission_mode":   "acceptEdits",
		"prompt":            "RUN_PERM resumed-accept-edits",
	})
	if err != nil {
		t.Fatalf("session.start resume acceptEdits: %v", err)
	}
	if !strings.Contains(string(resumeRaw), `"permission_mode":"acceptEdits"`) {
		t.Fatalf("resumed row missing acceptEdits: %s", string(resumeRaw))
	}
	waitCursorACPTrace(t, traceFile, "perm_response", 3)
	if len(*asked2) != 1 {
		t.Fatalf("acceptEdits mutating bash showed %d cards, want 1", len(*asked2))
	}
	st2 := cursor.EReadCursorACPState(filepath.Join(cursorHome, "acp-sessions", uuid))
	if st2.PermissionMode != "acceptEdits" {
		t.Fatalf("persisted PermissionMode after resume = %q, want acceptEdits", st2.PermissionMode)
	}
}

// TestCursorACPRealLivePermissionsReadOnlyAndAlwaysAllow exercises the real `cursor-agent acp`
// binary end-to-end through Persona's Node + cursorACPBridge to verify:
//  1. A multi-tool read-only task in default mode pops 0 user cards (down from 3 before fix).
//  2. Clicking "Always allow" once on a non-read-only Bash command auto-approves a different
//     Bash command in the same session without mutating ~/.cursor/cli-config.json permissions.
func TestCursorACPRealLivePermissionsReadOnlyAndAlwaysAllow(t *testing.T) {
	if os.Getenv("PERSONA_REAL_CURSOR_ACP") == "" {
		t.Skip("set PERSONA_REAL_CURSOR_ACP=1 to run live cursor-agent acp permission verification")
	}
	realHome := userHome()
	t.Setenv("PERSONA_CURSOR_HOME", filepath.Join(realHome, ".cursor"))
	home := t.TempDir()
	if cursor.EFindCursorAgentExecutable() == "" {
		t.Skip("cursor-agent not installed")
	}
	cliConfigPath := filepath.Join(realHome, ".cursor", "cli-config.json")
	beforeCfg, err := os.ReadFile(cliConfigPath)
	if err != nil {
		t.Fatalf("read cli-config.json: %v", err)
	}
	var beforeMap map[string]json.RawMessage
	if err := json.Unmarshal(beforeCfg, &beforeMap); err != nil {
		t.Fatalf("parse before cli-config.json: %v", err)
	}

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Clean(filepath.Join(wd, "..", "..", ".."))
	var cardMu sync.Mutex
	remembered := map[string]bool{}
	userCards := []proto.Interaction{}
	autoAllowed := 0

	n, _, _, _ := setupCursorACPTestNode(t, home, func(ix proto.Interaction) proto.Resolution {
		cardMu.Lock()
		defer cardMu.Unlock()
		if ix.Kind == proto.IxPermission {
			for _, k := range ix.AlwaysKeys {
				if remembered[k] {
					autoAllowed++
					yes := true
					return proto.Resolution{Allow: &yes, Remembered: true}
				}
			}
			userCards = append(userCards, ix)
			for _, k := range ix.AlwaysKeys {
				remembered[k] = true
			}
			yes := true
			return proto.Resolution{Allow: &yes, Always: true}
		}
		return proto.Resolution{Dismiss: true}
	})

	liveCall := func(method string, params any) (json.RawMessage, error) {
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		out, err := n.handle(ctx, method, raw)
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}

	// Phase 1: Simple read-only task in default mode (same task that popped 3 cards before fix).
	rawStart, err := liveCall("session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"model":           "composer-2.5-fast",
		"permission_mode": "default",
		"prompt": "Do these read-only checks and end your reply with READONLY_DONE:\n" +
			"1. Read the first 10 lines of README.md and AGENTS.md\n" +
			"2. Find files matching *cursoracp* in server/internal/node\n" +
			"3. Search for handleACPPermission in server/internal/node\n" +
			"4. Run these read-only shell commands separately: `git status --short`, `git log -n 2 --oneline`, `git branch --show-current`, `ls server/internal/node/cursoracp*`\n" +
			"Do not modify any files.",
	})
	if err != nil {
		t.Fatalf("live session.start: %v", err)
	}
	var startRes struct {
		Session struct {
			SessionID string `json:"session_id"`
		} `json:"session"`
	}
	if err := json.Unmarshal(rawStart, &startRes); err != nil || startRes.Session.SessionID == "" {
		t.Fatalf("bad start response: %s (%v)", string(rawStart), err)
	}
	sid := startRes.Session.SessionID
	if uuid, ok := cursor.ECursorACPUUIDFromID(sid); ok {
		t.Cleanup(func() { _ = os.RemoveAll(filepath.Join(cursor.ECursorACPSessionsRoot(home), uuid)) })
	}

	waitDoneFor := func(targetSID, marker string) {
		pollCursorACPCondition(t, 90*time.Second, 400*time.Millisecond, func() bool {
			raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": targetSID, "limit": 100})
			if err != nil {
				return false
			}
			var page struct {
				Items []proto.Item `json:"items"`
			}
			if json.Unmarshal(raw, &page) != nil {
				return false
			}
			found := false
			for _, it := range page.Items {
				if it.Role != "user" && strings.Contains(it.Text, marker) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
			listRaw, _ := nodeCall(t, n, "sessions.list", map[string]any{})
			return !strings.Contains(string(listRaw), `"status":"working"`) && !strings.Contains(string(listRaw), `"status":"blocked"`)
		})
	}
	waitDone := func(marker string) { waitDoneFor(sid, marker) }

	waitDone("READONLY_DONE")
	cardMu.Lock()
	readOnlyCards := len(userCards)
	cardMu.Unlock()
	t.Logf("Phase 1 (read-only task in default mode): userCards=%d", readOnlyCards)
	if readOnlyCards != 0 {
		t.Fatalf("read-only task popped %d user cards, want 0 (cards=%+v)", readOnlyCards, userCards)
	}

	// Phase 2: Two DIFFERENT non-read-only Bash commands; first pops 1 card (Always -> tool:Bash),
	// second is auto-approved by hub AlwaysKeys (0 new cards).
	if _, err := liveCall("session.send", map[string]any{
		"session_id": sid,
		"text":       `Run the shell command: python3 -c "print('FIRST_' + 'LIVE_91')" and include its stdout in your reply.`,
	}); err != nil {
		t.Fatalf("phase 2a send: %v", err)
	}
	waitDone("FIRST_LIVE_91")
	cardMu.Lock()
	cardsAfterFirst := len(userCards)
	firstKeys := []string(nil)
	firstLabel := ""
	if len(userCards) > 0 {
		firstKeys = slices.Clone(userCards[0].AlwaysKeys)
		firstLabel = userCards[0].AlwaysLabel
	}
	cardMu.Unlock()
	t.Logf("Phase 2a (first non-readonly bash): userCards=%d keys=%v label=%q", cardsAfterFirst, firstKeys, firstLabel)
	if cardsAfterFirst != 1 || !slices.Equal(firstKeys, []string{"tool:Bash"}) || firstLabel == "" {
		t.Fatalf("Phase 2a: userCards=%d keys=%v label=%q, want 1 / [tool:Bash] / non-empty label", cardsAfterFirst, firstKeys, firstLabel)
	}

	if _, err := liveCall("session.send", map[string]any{
		"session_id": sid,
		"text":       `Now run a DIFFERENT shell command: python3 -c "print('SECOND_' + 'LIVE_92')" and include its stdout in your reply.`,
	}); err != nil {
		t.Fatalf("phase 2b send: %v", err)
	}
	waitDone("SECOND_LIVE_92")
	cardMu.Lock()
	cardsAfterSecond := len(userCards)
	auto2 := autoAllowed
	cardMu.Unlock()
	t.Logf("Phase 2b (different bash after Always): userCards=%d autoAllowed=%d", cardsAfterSecond, auto2)
	if cardsAfterSecond != 1 || auto2 < 1 {
		t.Fatalf("Phase 2b: userCards=%d autoAllowed=%d, want 1 / >=1", cardsAfterSecond, auto2)
	}

	// Verify live session.items has complete commands on every Bash tool_use (zero "Bash {}").
	itemsRaw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": sid, "limit": 200})
	if err != nil {
		t.Fatalf("live session.items: %v", err)
	}
	var livePage struct {
		Items []proto.Item `json:"items"`
	}
	if err := json.Unmarshal(itemsRaw, &livePage); err != nil {
		t.Fatalf("unmarshal live items: %v", err)
	}
	bashCount := 0
	for _, it := range livePage.Items {
		if it.Kind != "tool_use" || !strings.EqualFold(it.ToolName, "Bash") {
			continue
		}
		bashCount++
		var in struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(it.ToolInput, &in); err != nil || strings.TrimSpace(in.Command) == "" {
			t.Fatalf("live Bash tool_use seq=%d id=%s has empty/invalid tool_input: %s", it.Seq, it.ID, string(it.ToolInput))
		}
	}
	if bashCount < 2 {
		t.Fatalf("expected >=2 Bash tool_use items in live session.items, got %d", bashCount)
	}

	// Phase 3: Brand-new session WITHOUT permission_mode defaults to bypassPermissions,
	// runs a non-read-only command with 0 user cards (underlying allow-once only, no cli-config.json edit).
	cardMu.Lock()
	cardsBeforeBypass := len(userCards)
	cardMu.Unlock()
	rawBypassStart, err := liveCall("session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"model":    "composer-2.5-fast",
		"prompt":   `Run the shell command: python3 -c "print('BYPASS_' + 'LIVE_93')" and include its stdout in your reply.`,
	})
	if err != nil {
		t.Fatalf("live bypass session.start: %v", err)
	}
	var bypassStartRes struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(rawBypassStart, &bypassStartRes); err != nil || bypassStartRes.Session.SessionID == "" {
		t.Fatalf("bad bypass start response: %s (%v)", string(rawBypassStart), err)
	}
	bypassSID := bypassStartRes.Session.SessionID
	if uuid, ok := cursor.ECursorACPUUIDFromID(bypassSID); ok {
		t.Cleanup(func() { _ = os.RemoveAll(filepath.Join(cursor.ECursorACPSessionsRoot(home), uuid)) })
	}
	if bypassStartRes.Session.PermissionMode != proto.ModeBypass {
		t.Fatalf("Phase 3 default permission_mode = %q, want %q", bypassStartRes.Session.PermissionMode, proto.ModeBypass)
	}
	waitDoneFor(bypassSID, "BYPASS_LIVE_93")
	cardMu.Lock()
	cardsAfterBypass := len(userCards)
	cardMu.Unlock()
	t.Logf("Phase 3 (default bypassPermissions): mode=%q newUserCards=%d", bypassStartRes.Session.PermissionMode, cardsAfterBypass-cardsBeforeBypass)
	if cardsAfterBypass != cardsBeforeBypass {
		t.Fatalf("Phase 3 bypassPermissions raised %d user cards, want 0", cardsAfterBypass-cardsBeforeBypass)
	}

	// Phase 4: Resuming the existing "default" session without permission_mode preserves "default"
	// even though the launcher's default permission mode is bypassPermissions.
	rawResume, err := liveCall("session.start", map[string]any{
		"cwd":               workDir,
		"launcher":          "cursor",
		"resume_session_id": sid,
	})
	if err != nil {
		t.Fatalf("live resume session.start: %v", err)
	}
	var resumeRes struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(rawResume, &resumeRes); err != nil {
		t.Fatalf("bad resume response: %s (%v)", string(rawResume), err)
	}
	t.Logf("Phase 4 (resume existing default session): session=%s mode=%q", resumeRes.Session.SessionID, resumeRes.Session.PermissionMode)
	if resumeRes.Session.SessionID != sid || resumeRes.Session.PermissionMode != proto.ModeDefault {
		t.Fatalf("Phase 4 resume = (%q, %q), want (%q, %q)", resumeRes.Session.SessionID, resumeRes.Session.PermissionMode, sid, proto.ModeDefault)
	}

	// Verify ~/.cursor/cli-config.json permissions remained untouched.
	afterCfg, err := os.ReadFile(cliConfigPath)
	if err != nil {
		t.Fatalf("read after cli-config.json: %v", err)
	}
	var afterMap map[string]json.RawMessage
	if err := json.Unmarshal(afterCfg, &afterMap); err != nil {
		t.Fatalf("parse after cli-config.json: %v", err)
	}
	if string(beforeMap["permissions"]) != string(afterMap["permissions"]) {
		t.Fatalf("cli-config.json permissions mutated! before=%s after=%s", string(beforeMap["permissions"]), string(afterMap["permissions"]))
	}
}

func TestCursorACPStreamingToolCallUpdatesTranscriptAndPermissionCard(t *testing.T) {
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
	s.SetCwdForTest(workDir)
	s.SetModeForTest(proto.ModeDefault)
	s.SetToolCallsForTest(make(map[string]*cursor.ECursorACPToolCall))

	notify := func(update map[string]any) {
		raw, err := json.Marshal(map[string]any{
			"sessionId": s.UUIDForTest(),
			"update":    update,
		})
		if err != nil {
			t.Fatal(err)
		}
		b.HandleACPNotifyForTest(s, "session/update", raw)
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
	s.MuLockForTest()
	if len(s.ItemsForTest()) != 0 {
		s.MuUnlockForTest()
		t.Fatalf("pending empty tool_call should be deferred, got %d items: %+v", len(s.ItemsForTest()), s.ItemsForTest())
	}
	s.MuUnlockForTest()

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
		"sessionId": s.UUIDForTest(),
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
	resp, rpcErr := b.HandleACPPermissionForTest(context.Background(), s, permParams)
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
	if gotKeys := cursor.ECursorACPAlwaysKeys(cards[0].ToolName, cards[0].ToolInput, workDir, home, ""); !slices.Equal(gotKeys, []string{"tool:Bash"}) {
		t.Fatalf("cursorACPAlwaysKeys = %v, want [tool:Bash]", gotKeys)
	}

	// Verify session transcript has [tool_use(fullCmd), tool_result("ok")] and ZERO empty Bash {}.
	s.MuLockForTest()
	items := slices.Clone(s.ItemsForTest())
	s.MuUnlockForTest()
	if len(items) != 2 {
		t.Fatalf("s.ItemsForTest() len = %d, want 2: %+v", len(items), items)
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
	s.MuLockForTest()
	last := s.ItemsForTest()[len(s.ItemsForTest())-1]
	s.MuUnlockForTest()
	if last.Kind != "tool_use" || last.ToolName != "Read" || !strings.Contains(string(last.ToolInput), "README.md") {
		t.Fatalf("streamed Read tool_use = %+v (%s), want Read with file_path", last, string(last.ToolInput))
	}
}

func TestCursorACPPermissionBeforeUpdateBackfillsTranscriptAndPrefersFullTitle(t *testing.T) {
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
	cached := &cursor.ECursorACPToolCall{
		ToolCallID: "call-race-1",
		Title:      "`echo `date``",
		Kind:       "execute",
		RawInput:   json.RawMessage(`{"command":"echo ` + "`date`" + `"}`),
		ItemIndex:  -1,
	}
	toolName, toolInput, summary, alwaysLabel := cursor.ECursorACPMapTool(cursor.EAcpPermissionToolCall{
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
	if got := cursor.ECursorACPAlwaysKeys(toolName, toolInput, workDir, home, ""); !slices.Equal(got, []string{"tool:Bash"}) {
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
	s.SetCwdForTest(workDir)
	s.SetModeForTest(proto.ModeDefault)
	s.SetToolCallsForTest(make(map[string]*cursor.ECursorACPToolCall))
	rawTC, _ := json.Marshal(map[string]any{
		"sessionId": s.UUIDForTest(),
		"update": map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "call-race-2",
			"title":         "Terminal",
			"kind":          "execute",
			"status":        "pending",
			"rawInput":      map[string]any{},
		},
	})
	b.HandleACPNotifyForTest(s, "session/update", rawTC)

	permParams, _ := json.Marshal(map[string]any{
		"sessionId": s.UUIDForTest(),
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
	if _, rpcErr := b.HandleACPPermissionForTest(context.Background(), s, permParams); rpcErr != nil {
		t.Fatalf("handleACPPermission: %+v", rpcErr)
	}
	s.MuLockForTest()
	gotItems := slices.Clone(s.ItemsForTest())
	s.MuUnlockForTest()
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

func TestCursorACPDefaultPermissionModeAndResumePreservation(t *testing.T) {
	home := t.TempDir()
	cursorHome := filepath.Join(home, ".cursor")
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)
	workDir := filepath.Join(home, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Pre-seed two existing Cursor sessions on disk BEFORE starting the bridge:
	// 1) A Persona-managed session whose .persona-acp-state.json saved "default"
	// 2) A legacy session WITHOUT .persona-acp-state.json (must stay "default", never escalate to bypass)
	savedUUID := "11111111-2222-3333-4444-555555555551"
	legacyUUID := "11111111-2222-3333-4444-555555555552"
	newUUID := "11111111-2222-3333-4444-555555555553"
	for _, u := range []string{savedUUID, legacyUUID} {
		dir := filepath.Join(cursorHome, "acp-sessions", u)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		meta, _ := json.Marshal(cursor.ECursorACPMeta{SchemaVersion: 1, Cwd: workDir, Title: "existing-" + u[len(u)-1:]})
		if err := os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "store.db"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cursor.EWriteCursorACPState(filepath.Join(cursorHome, "acp-sessions", savedUUID), cursor.ECursorACPState{
		PermissionMode: proto.ModeDefault,
	})

	// Seed ~/.cursor/cli-config.json so we can verify bypass mode never mutates it.
	cliCfgPath := filepath.Join(cursorHome, "cli-config.json")
	origCLICfg := []byte(`{"permissions":{"allow":["Shell(ls)"],"deny":[]}}`)
	if err := os.WriteFile(cliCfgPath, origCLICfg, 0o600); err != nil {
		t.Fatal(err)
	}

	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	useFakeCursorACP(t, cursorHome, "full", newUUID, traceFile)

	n, _, asked, cleanup := setupCursorACPTestNode(t, home, func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Allow: proto.Bool(true)}
	})
	defer cleanup()

	// Verify node.configure partial update for cursor_default_permission_mode does NOT wipe ClaudeDirs.
	n.cdirs = newClaudeDirs()
	n.setKnownClaudeDirsWithExplicit([]string{"/keep/me"}, nil)
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"cursor_default_permission_mode": "bypassPermissions"}); err != nil {
		t.Fatalf("node.configure: %v", err)
	}
	n.cdirs.mu.Lock()
	gotKnown := slices.Clone(n.cdirs.known)
	n.cdirs.mu.Unlock()
	if !slices.Equal(gotKnown, []string{"/keep/me"}) {
		t.Fatalf("knownClaudeDirs wiped on partial node.configure: got %v, want [/keep/me]", gotKnown)
	}
	if got := n.cursorDefaultPermissionMode(); got != proto.ModeBypass {
		t.Fatalf("cursorDefaultPermissionMode = %q, want %q", got, proto.ModeBypass)
	}

	listByID := func() map[string]proto.Session {
		raw, err := nodeCall(t, n, "sessions.list", map[string]any{})
		if err != nil {
			t.Fatalf("sessions.list: %v", err)
		}
		var res struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatalf("unmarshal sessions.list: %v", err)
		}
		out := map[string]proto.Session{}
		for _, s := range res.Sessions {
			out[s.SessionID] = s
		}
		return out
	}

	// 1. Existing sessions discovered via refresh keep their saved/legacy modes (NOT escalated to bypass).
	var rows map[string]proto.Session
	pollCursorACPCondition(t, 5*time.Second, 25*time.Millisecond, func() bool {
		rows = listByID()
		_, ok1 := rows["cursor-cli-"+savedUUID]
		_, ok2 := rows["cursor-cli-"+legacyUUID]
		return ok1 && ok2
	})
	if got := rows["cursor-cli-"+savedUUID].PermissionMode; got != proto.ModeDefault {
		t.Fatalf("saved existing session mode = %q, want %q", got, proto.ModeDefault)
	}
	if got := rows["cursor-cli-"+legacyUUID].PermissionMode; got != proto.ModeDefault {
		t.Fatalf("legacy existing session mode = %q, want %q", got, proto.ModeDefault)
	}

	// 2. Starting a brand-new Cursor ACP session without permission_mode defaults to bypassPermissions,
	// auto-approves with allow-once (no card raised), persists bypassPermissions, and never writes cli-config.json.
	startRaw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
		"prompt":   "RUN_PERM first",
	})
	if err != nil {
		t.Fatalf("session.start (default bypass): %v", err)
	}
	var startRes struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(startRaw, &startRes); err != nil {
		t.Fatal(err)
	}
	if startRes.Session.PermissionMode != proto.ModeBypass {
		t.Fatalf("new session permission_mode = %q, want %q", startRes.Session.PermissionMode, proto.ModeBypass)
	}

	entries := waitCursorACPTrace(t, traceFile, "perm_response", 1)
	sawAllowOnce := false
	for _, entry := range entries {
		if entry["event"] == "perm_response" {
			resStr, _ := json.Marshal(entry["result"])
			if !strings.Contains(string(resStr), `"optionId":"allow-once"`) {
				t.Fatalf("bypass permission outcome = %s, want allow-once", string(resStr))
			}
			sawAllowOnce = true
		}
	}
	if !sawAllowOnce {
		t.Fatalf("expected perm_response=allow-once in fake ACP trace, got %+v", entries)
	}
	if len(*asked) != 0 {
		t.Fatalf("bypassPermissions should auto-approve without raising cards, got %d cards", len(*asked))
	}
	gotCLICfg, err := os.ReadFile(cliCfgPath)
	if err != nil || string(gotCLICfg) != string(origCLICfg) {
		t.Fatalf("cli-config.json modified: got %q, want %q (err=%v)", string(gotCLICfg), string(origCLICfg), err)
	}
	st := cursor.EReadCursorACPState(filepath.Join(cursorHome, "acp-sessions", newUUID))
	if st.PermissionMode != proto.ModeBypass {
		t.Fatalf("persisted new session state mode = %q, want %q", st.PermissionMode, proto.ModeBypass)
	}

	// 3. Resuming the existing "default" session without permission_mode preserves "default".
	resRaw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":               workDir,
		"launcher":          "cursor",
		"resume_session_id": "cursor-cli-" + savedUUID,
	})
	if err != nil {
		t.Fatalf("session.start (resume saved): %v", err)
	}
	var resSaved struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(resRaw, &resSaved); err != nil {
		t.Fatal(err)
	}
	if resSaved.Session.SessionID != "cursor-cli-"+savedUUID {
		t.Fatalf("resumed saved session_id = %q, want %q", resSaved.Session.SessionID, "cursor-cli-"+savedUUID)
	}
	if resSaved.Session.PermissionMode != proto.ModeDefault {
		t.Fatalf("resumed saved session mode = %q, want %q", resSaved.Session.PermissionMode, proto.ModeDefault)
	}

	// 4. Resuming the legacy session without state file preserves "default" (never escalates to bypass).
	resLegacyRaw, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":               workDir,
		"launcher":          "cursor",
		"resume_session_id": "cursor-cli-" + legacyUUID,
	})
	if err != nil {
		t.Fatalf("session.start (resume legacy): %v", err)
	}
	var resLegacy struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(resLegacyRaw, &resLegacy); err != nil {
		t.Fatal(err)
	}
	if resLegacy.Session.SessionID != "cursor-cli-"+legacyUUID {
		t.Fatalf("resumed legacy session_id = %q, want %q", resLegacy.Session.SessionID, "cursor-cli-"+legacyUUID)
	}
	if resLegacy.Session.PermissionMode != proto.ModeDefault {
		t.Fatalf("resumed legacy session mode = %q, want %q", resLegacy.Session.PermissionMode, proto.ModeDefault)
	}

	// 5. Updating default permission mode via node.configure applies to subsequent new sessions,
	// while explicit permission_mode still overrides it.
	if _, err := nodeCall(t, n, "node.configure", map[string]any{"cursor_default_permission_mode": "acceptEdits"}); err != nil {
		t.Fatalf("node.configure acceptEdits: %v", err)
	}
	nextUUID := "11111111-2222-3333-4444-555555555554"
	useFakeCursorACP(t, cursorHome, "full", nextUUID, filepath.Join(t.TempDir(), "trace2.jsonl"))
	raw2, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":      workDir,
		"launcher": "cursor",
	})
	if err != nil {
		t.Fatalf("session.start (configured acceptEdits): %v", err)
	}
	var res2 struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(raw2, &res2); err != nil {
		t.Fatal(err)
	}
	if res2.Session.PermissionMode != "acceptEdits" {
		t.Fatalf("configured default mode = %q, want acceptEdits", res2.Session.PermissionMode)
	}

	explicitUUID := "11111111-2222-3333-4444-555555555555"
	useFakeCursorACP(t, cursorHome, "full", explicitUUID, filepath.Join(t.TempDir(), "trace3.jsonl"))
	raw3, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd":             workDir,
		"launcher":        "cursor",
		"permission_mode": proto.ModeDefault,
	})
	if err != nil {
		t.Fatalf("session.start (explicit default): %v", err)
	}
	var res3 struct {
		Session proto.Session `json:"session"`
	}
	if err := json.Unmarshal(raw3, &res3); err != nil {
		t.Fatal(err)
	}
	if res3.Session.PermissionMode != proto.ModeDefault {
		t.Fatalf("explicit mode = %q, want %q", res3.Session.PermissionMode, proto.ModeDefault)
	}
}
