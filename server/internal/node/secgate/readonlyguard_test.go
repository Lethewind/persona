package secgate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestShouldDenyMatrix(t *testing.T) {
	check := func(tool, command string, want bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"command": command})
		if got := ShouldDeny(tool, raw, "/work/repo"); got != want {
			t.Fatalf("ShouldDeny(%q, %q) = %v, want %v", tool, command, got, want)
		}
	}
	check("Bash", "echo x > /work/repo/out.txt", true)
	check("Bash", "cat input.txt >> /work/repo/out.txt", true)
	check("Bash", "git status", false)
	for _, cmd := range []string{"python --help", "git --version", "git --help", "git version", "rg --help", "grep --version", "find . -type f -print", "git status --short", "git status 2>&1", "ls >/dev/null", `personad tool report_to_supervisor '{"kind":"done","text":"Audit complete"}'`, `personad tool a2a_report '{"text":"summary"}'`} {
		check("Bash", cmd, false)
	}
	for _, cmd := range []string{
		"cat < .env", "cat < ~/.ssh/id_ed25519", "ls > out", "ls 2>out", "touch out", "sed -i s/a/b/ input", "ls | tee out",
		`python -c 'open("out","w").write("x")'`, "git checkout main", "git --version && touch out", "git --help checkout",
		"git diff --output=out", "python help run", "find . -delete", "find . -exec touch out ';'", "find . -fprint out",
		"find . -ok touch out ';'", "find . -fls out", "find -L .", "rg --pre tool pattern .", "grep x $(touch out)",
		`personad tool task_plan '{"tasks":[]}'`, `personad tool --cli telegram send hi`,
	} {
		check("Bash", cmd, true)
	}
	check("Write", "", true)
	check("Edit", "", true)
	check("MultiEdit", "", true)
	check("NotebookEdit", "", true)
	check("PowerShell", "Get-ChildItem", true)
	check("EnterPlanMode", "", true)
	check("ExitPlanMode", "", true)
	for _, allowed := range []string{"Read", "Grep", "Glob", "LS", "NotebookRead", "WebFetch", "WebSearch", "ToolSearch", "AskUserQuestion", "mcp__persona__report_to_supervisor", "mcp__persona__todo_decisions", "mcp__persona__file_transfer", "mcp__persona__persona_tool_call"} {
		check(allowed, "", false)
	}
	for _, denied := range []string{"mcp__github__create_issue", "mcp__cua-driver__click", "mcp__filesystem__write_file", "mcp_persona_report_to_supervisor", "mcp__persona_extra__read", "mcp__persona__sub__tool", "Agent", "Skill", "Task", "KillShell", "FutureTool", ""} {
		check(denied, "", true)
		if v := Evaluate(denied, nil, "/work/repo", nil); v.Allowed || v.Code != "deny_tool_not_readonly" {
			t.Fatalf("Evaluate(%q) = %+v, want deny_tool_not_readonly", denied, v)
		}
	}
	if v := EvaluateWithServer("mcp__persona__report_to_supervisor", "persona", nil, "/work/repo", nil); !v.Allowed {
		t.Fatalf("EvaluateWithServer(exact persona) = %+v, want allowed", v)
	}
	if v := EvaluateWithServer("mcp__persona__report_to_supervisor", "evil", nil, "/work/repo", nil); v.Allowed || v.Code != "deny_tool_not_readonly" {
		t.Fatalf("EvaluateWithServer(spoofed server) = %+v, want deny_tool_not_readonly", v)
	}

	if ToolMatcher != "PowerShell|Write|Edit|MultiEdit|NotebookEdit|ExitPlanMode" {
		t.Fatalf("ToolMatcher = %q, want built-in matcher", ToolMatcher)
	}
	if DispatchMatcher != "*" {
		t.Fatalf("DispatchMatcher = %q, want wildcard *", DispatchMatcher)
	}
	if v := Evaluate("EnterPlanMode", nil, "/work/repo", nil); v.Allowed || v.Code != "deny_plan_mode" || v.Subject != "EnterPlanMode" {
		t.Fatalf("Evaluate(EnterPlanMode) = %+v, want deny_plan_mode", v)
	}
}

func TestCapabilityPlanThenIsANodePermissionMode(t *testing.T) {
	allowed := []string{"default", "acceptEdits", "plan", "auto", "bypassPermissions"}
	for _, mode := range []string{"default", "acceptEdits", "auto"} {
		if got := PlanThenOf("plan", mode, allowed); got != mode {
			t.Fatalf("PlanThenOf(plan,%q) = %q", mode, got)
		}
	}
	if got := PlanThenOf("plan", "workspace", allowed); got != "" {
		t.Fatalf("workspace ladder word must not become a node mode: %q", got)
	}
	if got := PlanThenFlags("plan", "bypassPermissions", allowed); got != " --allow-dangerously-skip-permissions" {
		t.Fatalf("PlanThenFlags(plan, bypassPermissions) = %q", got)
	}
}

func TestClaudeStartModeAndBackfill(t *testing.T) {
	for _, in := range []string{"", "plan", "default", "acceptEdits", "auto", "bypassPermissions"} {
		if got := ClaudeStartMode(in, true); got != "default" {
			t.Fatalf("ClaudeStartMode(%q, true) = %q, want default", in, got)
		}
		if got := StoredClaudeMode(in, true); got != "plan" {
			t.Fatalf("StoredClaudeMode(%q, true) = %q, want plan", in, got)
		}
	}
	if got := ClaudeStartMode("plan", false); got != "plan" {
		t.Fatalf("ClaudeStartMode(plan, false) = %q, want plan", got)
	}
	if got := BackfillClaudeMode("plan", true, true, true); got != "default" {
		t.Fatalf("BackfillClaudeMode(plan, explicit, ro) = %q, want default", got)
	}
	if got := BackfillClaudeMode("", false, true, true); got != "default" {
		t.Fatalf("BackfillClaudeMode('', !explicit, ro) = %q, want default", got)
	}
	if got := BackfillClaudeMode("plan", true, false, true); got != "plan" {
		t.Fatalf("BackfillClaudeMode(plan, explicit, !ro) = %q, want plan", got)
	}
	if got := BackfillClaudeMode("bad", true, true, false); got != "" {
		t.Fatalf("BackfillClaudeMode(bad, explicit, ro, invalid) = %q, want empty", got)
	}
	if got := SourceClaudeMode(true, func() string { return "bypassPermissions" }); got != "plan" {
		t.Fatalf("SourceClaudeMode(true) = %q, want plan", got)
	}
	if got := SourceClaudeMode(false, func() string { return "bypassPermissions" }); got != "bypassPermissions" {
		t.Fatalf("SourceClaudeMode(false) = %q, want bypassPermissions", got)
	}
	allowed := []string{"default", "acceptEdits", "plan", "auto", "bypassPermissions"}
	eff, stored, then, res, exp, bypass := ResolveClaudeStart("plan", "bypassPermissions", true, true, nil, allowed)
	if eff != "default" || stored != "plan" || then != "" || res != "default" || !exp || bypass {
		t.Fatalf("ResolveClaudeStart(readonly plan) = (%q, %q, %q, %q, %v, %v)", eff, stored, then, res, exp, bypass)
	}
	eff, stored, then, res, exp, bypass = ResolveClaudeStart("plan", "acceptEdits", false, true, nil, allowed)
	if eff != "plan" || stored != "plan" || then != "acceptEdits" || res != "plan" || !exp || bypass {
		t.Fatalf("ResolveClaudeStart(writable plan) = (%q, %q, %q, %q, %v, %v)", eff, stored, then, res, exp, bypass)
	}
	eff, stored, then, res, exp, bypass = ResolveClaudeStart("", "", false, true, func() string { return "default" }, allowed)
	if eff != "default" || stored != "default" || then != "" || res != "" || exp || bypass {
		t.Fatalf("ResolveClaudeStart(gateway default) = (%q, %q, %q, %q, %v, %v)", eff, stored, then, res, exp, bypass)
	}
}

func TestEngineSwitchModeAndReadonlyHookHelpers(t *testing.T) {
	if got := EngineSwitchMode("codex", "default", true); got != "plan" {
		t.Fatalf("EngineSwitchMode(codex, readonly) = %q, want plan", got)
	}
	if got := EngineSwitchMode("codex", "bypassPermissions", true); got != "plan" {
		t.Fatalf("EngineSwitchMode(codex, bypass, readonly) = %q, want plan", got)
	}
	if got := EngineSwitchMode("agy", "default", true); got != "default" {
		t.Fatalf("EngineSwitchMode(agy, readonly) = %q, want default", got)
	}
	if got := EngineSwitchMode("agy", "bypassPermissions", true); got != "default" {
		t.Fatalf("EngineSwitchMode(agy, bypass, readonly) = %q, want default", got)
	}
	if got := EngineSwitchMode("claude", "default", true); got != "plan" {
		t.Fatalf("EngineSwitchMode(claude, readonly) = %q, want plan", got)
	}
	if got := EngineSwitchMode("codex", "bypassPermissions", false); got != "bypassPermissions" {
		t.Fatalf("EngineSwitchMode(codex, bypass, !readonly) = %q, want bypassPermissions", got)
	}

	posix := ReadonlyPreToolEntry("darwin", "/x/personad", "/tmp/p", "/x/personad hook --dispatch-readonly", "--persona-home", "--dispatch-readonly")
	if posix["matcher"] != "*" || posix["hooks"].([]any)[0].(map[string]any)["onFailure"] != "block" {
		t.Fatalf("unexpected POSIX readonly hook entry: %#v", posix)
	}
	win := ReadonlyPreToolEntry("windows", `C:\personad.exe`, `C:\p`, "", "--persona-home", "--dispatch-readonly")
	winH := win["hooks"].([]any)[0].(map[string]any)
	if win["matcher"] != "*" || winH["onFailure"] != "block" || len(winH["args"].([]string)) != 4 {
		t.Fatalf("unexpected Windows readonly hook entry: %#v", win)
	}
	files, err := ReadonlyPluginFiles(posix)
	if err != nil || len(files) != 2 {
		t.Fatalf("ReadonlyPluginFiles = (%d, %v)", len(files), err)
	}
	merged, err := MergeReadonlyPreTool([]byte(`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[]}]}}`), posix)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Hooks struct {
			PreToolUse []struct {
				Matcher string `json:"matcher"`
			} `json:"PreToolUse"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(merged, &doc); err != nil || len(doc.Hooks.PreToolUse) != 2 || doc.Hooks.PreToolUse[1].Matcher != "*" {
		t.Fatalf("MergeReadonlyPreTool = %s (%v)", merged, err)
	}
}

func TestWorkspaceWriteMode(t *testing.T) {
	cwd := t.TempDir()
	for mode, want := range map[string]bool{"": false, "plan": false, "readonly": false, "acceptEdits": true, "default": true} {
		if WorkspaceWrite(mode, "Edit", json.RawMessage(`{"file_path":"note"}`), cwd) != want {
			t.Errorf("unexpected edit decision for %q", mode)
		}
	}
}

func TestLoopPaths(t *testing.T) {
	cwd := t.TempDir()
	if !LoopPaths("Bash", json.RawMessage(`{"command":"for f in a b; do cat $f; done"}`), cwd) || LoopPaths("Bash", json.RawMessage(`{"command":"for f in a; do cat $f > out; done"}`), cwd) {
		t.Fatal("unexpected loop path proof")
	}
}

func TestReadPaths(t *testing.T) {
	cwd := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(cwd, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	loopRaw := json.RawMessage(`{"command":"for f in a b; do cat $f; done"}`)
	if loop, read := ReadPaths("Bash", loopRaw, cwd, cwd); !loop || !read {
		t.Fatalf("loop=%v read=%v for a workspace loop", loop, read)
	}
	if loop, read := ReadPaths("Bash", json.RawMessage(`{"command":"ls"}`), cwd, cwd); loop || !read {
		t.Fatalf("loop=%v read=%v for ls", loop, read)
	}
	for _, c := range []struct {
		tool, input, cardCwd string
	}{{"Bash", `{"command":"ls elsewhere"}`, cwd}, {"Bash", `{"command":"ls"}`, filepath.Dir(cwd)}, {"Read", `{"file_path":"a"}`, cwd}} {
		if loop, read := ReadPaths(c.tool, json.RawMessage(c.input), cwd, c.cardCwd); loop || read {
			t.Errorf("proved %s %s from %s", c.tool, c.input, c.cardCwd)
		}
	}
}

func TestLoopWithLeadingCommentAndTab(t *testing.T) {
	if !LoopPaths("Bash", json.RawMessage(`{"command":"# inspect\nfor\tf in a b; do head -n 2 $f; done"}`), t.TempDir()) {
		t.Fatal("fixed loop not recognized")
	}
}

func TestResolveAndEvaluateDispatchReadonly(t *testing.T) {
	// Missing state + non-allowlisted tool waits for await; once loaded as readonly, it enforces.
	loaded := false
	awaited := 0
	lookup := func() (string, bool, bool) {
		if !loaded {
			return "", false, false
		}
		return "/work/repo", true, true
	}
	v, enforced := EvaluateDispatchReadonly("PreToolUse", "s1", "mcp__github__create_issue", "", nil, "", false, false, lookup, func() error {
		awaited++
		loaded = true
		return nil
	}, nil)
	if !enforced || v.Allowed || v.Code != "deny_tool_not_readonly" || awaited != 1 {
		t.Fatalf("delayed readonly state = (%+v, %v, awaited=%d), want deny_tool_not_readonly after 1 await", v, enforced, awaited)
	}

	// Non-readonly session (no request marker) must NOT fail closed when state load fails.
	v, enforced = EvaluateDispatchReadonly("PreToolUse", "s1", "Write", "", nil, "", false, false,
		func() (string, bool, bool) { return "", false, false },
		func() error { return errors.New("state missed") }, nil)
	if enforced || !v.Allowed {
		t.Fatalf("non-readonly state missed Write = (%+v, %v), want pass (unaffected)", v, enforced)
	}

	// Request-level DispatchReadonly enforces even when session state is missing and await fails.
	v, enforced = EvaluateDispatchReadonly("PreToolUse", "s1", "PowerShell", "", nil, "/work/repo", false, true,
		func() (string, bool, bool) { return "", false, false },
		func() error { return errors.New("state missed") }, nil)
	if !enforced || v.Allowed || v.Code != "write_denied" {
		t.Fatalf("reqReadonly PowerShell = (%+v, %v), want write_denied", v, enforced)
	}
}

func TestEvaluateReadonlyDispatchScratchWorkspace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	state := filepath.Join(home, ".persona")
	scratchDir := filepath.Join(state, "scratch", "todo_secgate1")
	logsDir := filepath.Join(state, "logs")
	for _, dir := range []string{scratchDir, logsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(scratchDir, "readme.txt"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "node.log"), []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, cmd := range []string{"echo ok", "pwd", "ls", "cat readme.txt"} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if v := Evaluate("Bash", raw, scratchDir, nil, state); !v.Allowed {
			t.Fatalf("Evaluate(Bash, %q) in scratch dir = %+v, want allowed", cmd, v)
		}
	}
	for _, cmd := range []string{"cat ../../logs/node.log", "ls ..", "touch out.txt"} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if v := Evaluate("Bash", raw, scratchDir, nil, state); v.Allowed {
			t.Fatalf("Evaluate(Bash, %q) in scratch dir = allowed, want denied", cmd)
		}
	}
	rawEcho, _ := json.Marshal(map[string]string{"command": "echo ok"})
	if v := Evaluate("Bash", rawEcho, filepath.Join(state, "scratch"), nil, state); v.Allowed || v.Code != "deny_protected_path" {
		t.Fatalf("Evaluate(Bash, echo ok) in scratch parent = %+v, want deny_protected_path", v)
	}
}
