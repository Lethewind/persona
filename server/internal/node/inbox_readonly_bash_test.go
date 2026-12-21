//go:build !node_shard || node_session

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInboxReadOnlyPolicyWireOmitZero(t *testing.T) {
	raw, err := json.Marshal(proto.AssistantLark{})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{}" {
		t.Fatalf("zero AssistantLark marshaled as %s, want {}", raw)
	}
	withSwitch := proto.AssistantLark{
		Policy: proto.CommandGatePolicy{AllowInboxLocalReadOnlyBash: true},
	}
	raw, err = json.Marshal(withSwitch)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"policy":{"allow_inbox_local_readonly_bash":true}}`
	if string(raw) != want {
		t.Fatalf("AssistantLark marshaled as %s, want %s", raw, want)
	}
	var decoded proto.AssistantLark
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Policy.AllowInboxLocalReadOnlyBash || decoded.Policy.AllowLocalDownloadPaths || decoded.Policy.RelaxNonGatedBypassScripts {
		t.Fatalf("unexpected decoded policy: %+v", decoded.Policy)
	}
}

func TestInboxLocalReadOnlyBashScopeBoundaries(t *testing.T) {
	needsLarkGate(t)
	const safeCmd = "git status"

	t.Run("ModePlan disabled", func(t *testing.T) {
		f := newInboxReadOnlyFixture(t, true, proto.ModePlan)
		dec, _, err := f.n.larkCheck(context.Background(), testThread, f.repo, safeCmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || dec == "allow" {
			t.Fatalf("ModePlan: dec=%q err=%v, want not allow", dec, err)
		}
	})

	t.Run("ModeBypass disabled for switch 3", func(t *testing.T) {
		f := newInboxReadOnlyFixture(t, true, proto.ModeBypass)
		dec, _, err := f.n.larkCheck(context.Background(), testThread, f.repo, safeCmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || dec == "allow" {
			t.Fatalf("ModeBypass: dec=%q err=%v, want not allow from larkCheck", dec, err)
		}
	})

	t.Run("inSpace disabled", func(t *testing.T) {
		f := newInboxReadOnlyFixture(t, true, proto.ModeDefault)
		f.n.gates().markSpace(testThread)
		dec, _, err := f.n.larkCheck(context.Background(), testThread, f.repo, safeCmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || dec == "allow" {
			t.Fatalf("inSpace: dec=%q err=%v, want not allow", dec, err)
		}
	})

	t.Run("remote runtime disabled", func(t *testing.T) {
		f := newInboxReadOnlyFixture(t, true, proto.ModeDefault)
		f.n.gates().markRemote(testThread)
		dec, _, err := f.n.larkCheck(context.Background(), testThread, f.repo, safeCmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || dec == "allow" {
			t.Fatalf("remote: dec=%q err=%v, want not allow", dec, err)
		}
	})

	t.Run("guest session disabled", func(t *testing.T) {
		f := newInboxReadOnlyFixture(t, true, proto.ModeDefault)
		st, _ := f.n.state.get(testThread)
		st.Guest = []string{"kb_search"}
		f.n.state.put(testThread, st)
		dec, _, err := f.n.larkCheck(context.Background(), testThread, f.repo, safeCmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || dec == "allow" {
			t.Fatalf("guest: dec=%q err=%v, want not allow", dec, err)
		}
	})

	t.Run("non-inbox origin disabled", func(t *testing.T) {
		f := newInboxReadOnlyFixture(t, true, proto.ModeDefault)
		f.n.processes.Session(testThread).origin = ""
		dec, _, err := f.n.larkCheck(context.Background(), testThread, f.repo, safeCmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || dec == "allow" {
			t.Fatalf("non-inbox: dec=%q err=%v, want not allow", dec, err)
		}
	})

	t.Run("invalidated cache fails closed", func(t *testing.T) {
		f := newInboxReadOnlyFixture(t, true, proto.ModeDefault)
		f.n.peer = nil
		if _, err := f.n.invalidateAssistantLark(context.Background(), buswire.None{}); err != nil {
			t.Fatal(err)
		}
		dec, _, err := f.n.larkCheck(context.Background(), testThread, f.repo, safeCmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || dec == "allow" {
			t.Fatalf("invalidated cache: dec=%q err=%v, want fail-closed not allow", dec, err)
		}
	})
}

func TestInboxLocalReadOnlyBashRuntimesAndNoAlwaysBash(t *testing.T) {
	needsLarkGate(t)

	t.Run("Claude PreToolUse allows readonly and PermissionRequest keeps zero tool:Bash AlwaysKeys (#15267)", func(t *testing.T) {
		f := newInboxReadOnlyFixture(t, true, proto.ModeDefault)
		safeInput, _ := json.Marshal(map[string]any{"command": "git -C " + filepath.ToSlash(f.repo) + " status"})
		rawPreSafe, _ := json.Marshal(hookInput{
			SessionID:      testThread,
			HookEventName:  "PreToolUse",
			ToolName:       "Bash",
			ToolInput:      safeInput,
			Cwd:            f.repo,
			PermissionMode: proto.ModeDefault,
		})
		out, err := f.n.handleHook(context.Background(), sockRequest{Input: rawPreSafe})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(out)
		if !strings.Contains(string(raw), `"permissionDecision":"allow"`) {
			t.Fatalf("Claude PreToolUse readonly got %s, want allow", raw)
		}
		if len(f.fh.interactions()) != 0 {
			t.Fatalf("Claude readonly unexpectedly opened a card: %+v", f.fh.interactions())
		}

		// Mutating command must fall through to PermissionRequest with zero AlwaysKeys.
		writeInput, _ := json.Marshal(map[string]any{"command": "sed -i 's/a/b/' " + filepath.Join(f.repo, "f")})
		rawPreWrite, _ := json.Marshal(hookInput{
			SessionID:      testThread,
			HookEventName:  "PreToolUse",
			ToolName:       "Bash",
			ToolInput:      writeInput,
			Cwd:            f.repo,
			PermissionMode: proto.ModeDefault,
		})
		out, err = f.n.handleHook(context.Background(), sockRequest{Input: rawPreWrite})
		if err != nil || out != nil {
			t.Fatalf("Claude PreToolUse mutation got out=%v err=%v, want nil fallthrough", out, err)
		}
		rawPermWrite, _ := json.Marshal(hookInput{
			SessionID:      testThread,
			HookEventName:  "PermissionRequest",
			ToolName:       "Bash",
			ToolInput:      writeInput,
			Cwd:            f.repo,
			PermissionMode: proto.ModeDefault,
		})
		_, err = f.n.handleHook(context.Background(), sockRequest{Input: rawPermWrite})
		if err != nil {
			t.Fatal(err)
		}
		ixs := f.fh.interactions()
		if len(ixs) != 1 {
			t.Fatalf("Claude mutation card count=%d, want 1", len(ixs))
		}
		if len(ixs[0].AlwaysKeys) != 0 {
			t.Fatalf("Claude Inbox Bash card leaked AlwaysKeys=%v, want empty (#15267)", ixs[0].AlwaysKeys)
		}
	})

	t.Run("Codex command approval accepts readonly without card and prompts on mutation", func(t *testing.T) {
		f := newInboxReadOnlyFixture(t, true, proto.ModeDefault)
		p := f.n.processes.Session(testThread)
		p.agent = "codex"
		c := &codexConn{n: f.n, p: p, files: map[string][]string{}}

		safeParams, _ := json.Marshal(map[string]any{
			"itemId":  "item-1",
			"command": "git -C " + filepath.ToSlash(f.repo) + " status",
			"cwd":     f.repo,
		})
		res, err := c.decide(context.Background(), "item/commandExecution/requestApproval", safeParams)
		if err != nil {
			t.Fatal(err)
		}
		m, _ := res.(map[string]any)
		if m["decision"] != "accept" {
			t.Fatalf("Codex readonly got %#v, want accept", res)
		}
		if len(f.fh.interactions()) != 0 {
			t.Fatalf("Codex readonly unexpectedly opened a card: %+v", f.fh.interactions())
		}

		writeParams, _ := json.Marshal(map[string]any{
			"itemId":  "item-2",
			"command": "sed -i 's/a/b/' " + filepath.Join(f.repo, "f"),
			"cwd":     f.repo,
		})
		res, err = c.decide(context.Background(), "item/commandExecution/requestApproval", writeParams)
		if err != nil {
			t.Fatal(err)
		}
		m, _ = res.(map[string]any)
		if m["decision"] != "decline" {
			t.Fatalf("Codex mutation got %#v, want decline from phone card", res)
		}
		ixs := f.fh.interactions()
		if len(ixs) != 1 {
			t.Fatalf("Codex mutation card count=%d, want 1", len(ixs))
		}
		for _, k := range ixs[0].AlwaysKeys {
			if k == "tool:Bash" || strings.HasSuffix(k, ":tool:Bash") {
				t.Fatalf("Codex Inbox Bash card leaked whole-tool AlwaysKey %q (#15267)", k)
			}
		}
	})

	t.Run("Antigravity runtimeAsk allows readonly without card and keeps zero tool:Bash AlwaysKeys (#15267)", func(t *testing.T) {
		n, hub := runtimeNode(t)
		home := t.TempDir()
		repo := filepath.Join(home, "repo")
		if err := os.MkdirAll(repo, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "f"), []byte("hello\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		n.home = home
		n.dir = filepath.Join(home, ".persona")

		cfg := olCfg()
		cfg.Policy = proto.CommandGatePolicy{AllowInboxLocalReadOnlyBash: true}
		n.setPolicy(cfg, time.Now().Add(time.Hour))

		hello := dshHello()
		hello["runtime"] = agyRuntimeID
		caps := hello["caps"].(map[string]any)
		caps["assistant"] = true
		caps["assistant_environment"] = true
		caps["keep_always"] = true
		host := dialRuntime(t, n, hello)

		const inboxSID = "agy-inbox-session-1"
		_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{
			{SessionID: inboxSID, Title: "Inbox", Cwd: repo, Status: proto.StatusIdle, PermissionMode: proto.ModeDefault},
		}})
		waitFor(t, "agy inbox session listed", func() bool { _, _, ok := n.runtimes.rowOf(inboxSID); return ok })
		h, _, ok := n.runtimes.belongs(inboxSID)
		if !ok || h == nil {
			t.Fatal("missing runtime conn for inboxSID")
		}
		n.processes.Register(inboxSID, "", &assistantProc{id: inboxSID, agent: agyAgent, origin: originInbox, cwd: repo, exited: make(chan struct{})})
		n.persistModes(inboxSID, proto.ModeDefault, "")
		no := false
		hub.mu.Lock()
		hub.resolve = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &no} }
		hub.mu.Unlock()

		safeInput, _ := json.Marshal(map[string]any{"command": `rg -n "larkCheck" ` + repo + ` | head -n 10`})
		safeAsk, _ := json.Marshal(map[string]any{"interaction": proto.Interaction{
			ID: "ix_agy_safe", SessionID: inboxSID, Kind: proto.IxPermission, ToolName: "Bash",
			ToolInput: safeInput, Cwd: repo, AlwaysKeys: []string{"tool:Bash"}}})
		resAny, err := n.runtimeAsk(context.Background(), h, safeAsk)
		if err != nil {
			t.Fatal(err)
		}
		res, ok := resAny.(proto.Resolution)
		if !ok || res.Allow == nil || !*res.Allow {
			t.Fatalf("Antigravity readonly got %#v, want Allow=true", resAny)
		}
		hub.mu.Lock()
		safeAsked := len(hub.asked)
		hub.mu.Unlock()
		if safeAsked != 0 {
			t.Fatalf("Antigravity readonly unexpectedly opened %d card(s)", safeAsked)
		}

		writeInput, _ := json.Marshal(map[string]any{"command": "sed -i 's/a/b/' " + filepath.Join(repo, "f")})
		writeAsk, _ := json.Marshal(map[string]any{"interaction": proto.Interaction{
			ID: "ix_agy_write", SessionID: inboxSID, Kind: proto.IxPermission, ToolName: "Bash",
			ToolInput: writeInput, Cwd: repo, AlwaysKeys: []string{"tool:Bash", "runtime:antigravity:tool:Bash"}}})
		resAny, err = n.runtimeAsk(context.Background(), h, writeAsk)
		if err != nil {
			t.Fatal(err)
		}
		res, ok = resAny.(proto.Resolution)
		if !ok || res.Allow == nil || *res.Allow {
			t.Fatalf("Antigravity mutation got %#v, want Allow=false from card", resAny)
		}
		hub.mu.Lock()
		asked := append([]proto.Interaction(nil), hub.asked...)
		hub.mu.Unlock()
		if len(asked) != 1 {
			t.Fatalf("Antigravity mutation card count=%d, want 1", len(asked))
		}
		if len(asked[0].AlwaysKeys) != 0 {
			t.Fatalf("Antigravity Inbox Bash card leaked AlwaysKeys=%v, want empty (#15267)", asked[0].AlwaysKeys)
		}
	})
}

func TestInboxReadOnlyBashFDBaseDirectoryCannotBypassLayer3(t *testing.T) {
	f := newInboxReadOnlyFixture(t, true, proto.ModeDefault)
	cleanRepo := filepath.Join(f.home, "work")
	subDir := filepath.Join(cleanRepo, "sub")
	otherDir := filepath.Join(f.home, "other")
	agyDir := filepath.Join(f.home, ".gemini", "antigravity-cli")
	for _, d := range []string{subDir, otherDir, filepath.Join(f.home, ".ssh"), filepath.Join(f.home, ".persona"), agyDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cleanRepo, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.home, ".ssh", "id_rsa"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.home, ".persona", "hub.json"), []byte(`{"token":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agyDir, "mcp_config.json"), []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hasSymlink := os.Symlink(otherDir, filepath.Join(cleanRepo, "link")) == nil

	// Layer 3 and policy helpers must fail closed when baseCwd itself is relative.
	if f.n.inboxReadOnlyPathAllowed("../.ssh", ".", true) {
		t.Fatal("inboxReadOnlyPathAllowed unexpectedly allowed relative path against relative baseCwd")
	}
	if !f.n.inboxSecretPathDeniedWithMode("../.ssh/id_rsa", ".", false) {
		t.Fatal("inboxSecretPathDeniedWithMode failed open on relative baseCwd")
	}
	if _, bad := f.n.resolveInboxBaseDir("sub", "."); !bad {
		t.Fatal("resolveInboxBaseDir failed open on relative baseCwd")
	}

	rejected := []struct {
		name string
		cmd  string
	}{
		{"fd --base-directory . --search-path ../.ssh", "fd --base-directory . --search-path ../.ssh"},
		{"fd --base-directory=. positional ../.ssh", "fd --base-directory=. '' ../.ssh"},
		{"fd --base-directory . --ignore-file ../.persona/hub.json", "fd --base-directory . --ignore-file ../.persona/hub.json"},
		{"fd --base-directory sub --search-path ../../.ssh", "fd --base-directory sub --search-path ../../.ssh"},
		{"fd --base-directory sub --search-path ../../.persona", "fd --base-directory sub --search-path ../../.persona"},
		{"fd duplicate --base-directory", "fd --base-directory sub --base-directory ../.ssh"},
		{"fd search-path plus positional path", "fd --search-path . '' ../.ssh"},
		{"fd nonexistent --base-directory", "fd --base-directory does-not-exist --search-path ."},
		{"fd inline tilde --base-directory", "fd --base-directory=~/work/sub --search-path ."},
		{"fd leading-space --base-directory", "fd --base-directory ' sub' --search-path ."},
		{"cat leading-space path", "cat ' sub'"},
		{"git diff leading-space pathspec", "git diff -- ' link'"},
		{"git show rev:path with leading space", "git show 'HEAD: link'"},
		{"git log -L with leading space", "git log -L '1,10: link'"},
		{"git diff --relative with leading space", "git diff --relative=' link'"},
	}
	if hasSymlink {
		rejected = append(rejected,
			struct {
				name string
				cmd  string
			}{"fd symlinked --base-directory escaping via ../.ssh", "fd --base-directory link --search-path ../.ssh"},
			struct {
				name string
				cmd  string
			}{"fd tilde symlink + .. collapse bypass", "fd --base-directory ~/work/link/.. --search-path .ssh"},
			struct {
				name string
				cmd  string
			}{"cat tilde symlink + .. collapse bypass", "cat ~/work/link/../.ssh/id_rsa"},
			struct {
				name string
				cmd  string
			}{"git -C tilde symlink + .. collapse bypass", "git -C ~/work/link/.. status"},
		)
		// Literal "~" directory inside cleanRepo pointing to ~/.ssh, Antigravity secrets, and recursive secret ancestors.
		if err := os.MkdirAll(filepath.Join(cleanRepo, "~"), 0o755); err == nil {
			if os.Symlink(filepath.Join(f.home, ".ssh"), filepath.Join(cleanRepo, "~", "leak")) == nil {
				rejected = append(rejected,
					struct {
						name string
						cmd  string
					}{"quoted tilde pointing into repo literal ~ symlink", "cat '~/leak/id_rsa'"},
					struct {
						name string
						cmd  string
					}{"fd --base-directory with literal ~ in repo", "fd --base-directory '~/leak'"},
				)
			}
			if os.Symlink(filepath.Join(agyDir, "mcp_config.json"), filepath.Join(cleanRepo, "~", "agy_mcp")) == nil {
				rejected = append(rejected,
					struct {
						name string
						cmd  string
					}{"quoted tilde pointing to Antigravity mcp_config.json", "cat '~/agy_mcp'"},
				)
				if !f.n.inboxSecretPathDeniedWithMode("~/agy_mcp", cleanRepo, false) {
					t.Fatal("inboxSecretPathDeniedWithMode missed literal <baseCwd>/~/agy_mcp symlink")
				}
				if !f.n.inboxRuntimePermissionSecretDenied("Read", json.RawMessage(`{"file_path":"~/agy_mcp"}`), cleanRepo) {
					t.Fatal("inboxRuntimePermissionSecretDenied missed literal <baseCwd>/~/agy_mcp symlink")
				}
			}
			if os.Symlink(filepath.Join(f.home, ".gemini"), filepath.Join(cleanRepo, "~", "gemini_dir")) == nil {
				rejected = append(rejected,
					struct {
						name string
						cmd  string
					}{"quoted tilde recursive search over ~/.gemini ancestor", "find '~/gemini_dir' -maxdepth 2"},
				)
			}
		}
		// Non-Bash whitespace-prefixed and whitespace-only symlinks in cleanRepo must be caught without trimming.
		if os.Symlink(filepath.Join(f.home, ".ssh", "id_rsa"), filepath.Join(cleanRepo, " link_ssh")) == nil {
			if !f.n.inboxSecretPathDeniedWithMode(" link_ssh", cleanRepo, false) {
				t.Fatal("inboxSecretPathDeniedWithMode trimmed leading space and missed ' link_ssh' symlink")
			}
		}
		if os.Symlink(filepath.Join(f.home, ".ssh", "id_rsa"), filepath.Join(cleanRepo, " ")) == nil {
			if !f.n.inboxRuntimePermissionSecretDenied("Read", json.RawMessage(`{"file_path":" "}`), cleanRepo) {
				t.Fatal("inboxRuntimePermissionSecretDenied dropped whitespace-only path ' '")
			}
		}
		jsonStr := func(s string) string {
			b, _ := json.Marshal(s)
			return string(b)
		}
		if os.Symlink(filepath.Join(f.home, ".ssh"), filepath.Join(cleanRepo, " link_dir")) == nil {
			if !f.n.inboxRuntimePermissionSecretDenied("Read", json.RawMessage(`{"cwd":" link_dir","path":"id_rsa"}`), cleanRepo) {
				t.Fatal("inboxRuntimePermissionSecretDenied trimmed cwd ' link_dir'")
			}
			if !f.n.inboxRuntimePermissionSecretDenied("Glob", json.RawMessage(`{"path":`+jsonStr(cleanRepo)+`,"pattern":" link_dir/*"}`), cleanRepo) {
				t.Fatal("inboxPatternCheck trimmed leading whitespace from ' link_dir/*' pattern")
			}
		}
		if os.Symlink(filepath.Join(agyDir, "mcp_config.json"), filepath.Join(cleanRepo, "mcp_link ")) == nil {
			if !f.n.inboxRuntimePermissionSecretDenied("Glob", json.RawMessage(`{"path":`+jsonStr(cleanRepo)+`,"pattern":"./mcp_link "}`), cleanRepo) {
				t.Fatal("inboxPatternCheck trimmed trailing whitespace from './mcp_link ' pattern")
			}
		}
		// Multi-candidate baseDirs must not drop secondary candidates when resolving nested toolInput cwds.
		if !f.n.inboxRuntimePermissionSecretDenied("Read", json.RawMessage(`{"cwd":"antigravity-cli","file_path":"mcp_config.json"}`), " "+filepath.Join(f.home, ".gemini")) {
			t.Fatal("inboxRuntimePermissionSecretDenied dropped secondary baseDirs candidate when resolving nested cwd")
		}
		// file:// URI with trailing control whitespace must still match isInboxSharedMemoryPath.
		memDir := f.n.memoryDir(filepath.Join(f.home, ".persona", "assistant"))
		if !f.n.isInboxSharedMemoryPath("file://"+filepath.ToSlash(filepath.Join(memDir, "MEMORY.md"))+"\n", cleanRepo) {
			t.Fatal("isInboxSharedMemoryPath missed file:// URI with trailing newline")
		}
		// On POSIX, backslash is a literal filename character: `~\leak` must resolve under baseCwd, not $HOME.
		if runtime.GOOS != "windows" {
			if os.Symlink(filepath.Join(f.home, ".ssh", "id_rsa"), filepath.Join(cleanRepo, `~\leak`)) == nil {
				if !f.n.inboxSecretPathDeniedWithMode(`~\leak`, cleanRepo, false) {
					t.Fatal(`inboxSecretPathDeniedWithMode expanded ~\leak on POSIX instead of checking <baseCwd>/~\leak`)
				}
			}
		}
	}
	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			dec, reason, err := f.n.larkCheck(context.Background(), testThread, cleanRepo, tc.cmd,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			if dec == "allow" {
				t.Fatalf("fd bypass cmd=%q was unexpectedly allowed (reason=%q)", tc.cmd, reason)
			}
		})
	}

	// Positive control: benign relative --base-directory inside cleanRepo stays allowed.
	dec, reason, err := f.n.larkCheck(context.Background(), testThread, cleanRepo, "fd --base-directory sub --search-path .",
		proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if dec != "allow" {
		t.Fatalf("benign fd --base-directory sub was rejected: dec=%q reason=%q", dec, reason)
	}

	// Positive control: benign ~/... commands executed from the default Inbox workspace (~/.persona/assistant)
	// must NOT be falsely rejected when no literal "~" entry exists in ~/.persona/assistant.
	assistantDir := filepath.Join(f.home, ".persona", "assistant")
	for _, cmd := range []string{
		"cat ~/work/a.txt",
		"ls ~/work/sub",
		"fd --base-directory ~/work/sub --search-path .",
		"git -C ~/work/sub status",
	} {
		dec, reason, err := f.n.larkCheck(context.Background(), testThread, assistantDir, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		if dec != "allow" {
			t.Fatalf("benign tilde command %q from ~/.persona/assistant was falsely rejected: dec=%q reason=%q", cmd, dec, reason)
		}
	}
}

func TestInboxReadOnlyEnvAssignPolicy(t *testing.T) {
	f := newInboxReadOnlyFixture(t, true, proto.ModeDefault)
	sk := filepath.Join(f.home, ".ssh", "id_rsa")
	cases := map[string]bool{
		"EXAMPLE_ACCOUNT=2 ex GET /m/1 | jq .":                         true,
		"EX_TIMEOUT=15 ex GET /m | head -n 5":                          true,
		"example_account=2 ex GET /m | jq .":                           false,
		"FOO=bar ex GET /x | jq .":                                     false,
		"PATH=/tmp ex GET /x | jq .":                                   false,
		"EXAMPLE_ACCOUNT=$X ex GET /x | jq .":                          false,
		"EXAMPLE_ACCOUNT=" + sk + " ex GET /x | jq .":                  false,
		"EXAMPLE_ACCOUNT=.env ex GET /x | jq .":                        false,
		"EXAMPLE_ACCOUNT=2 ls " + filepath.ToSlash(f.repo) + " | jq .": false,
		"EXAMPLE_ACCOUNT=2 ex POST /c/1/m | jq .":                      false,
	}
	for cmd, want := range cases {
		larkCfg := f.n.assistantLark(context.Background())
		v := classifyLark(cmd, larkCfg.Gates, f.repo, nil)
		if got := f.n.inboxLocalReadOnlyBash(cmd, f.repo, f.repo, larkCfg, v); got != want {
			t.Errorf("%q = %v want %v deny=%q other=%v", cmd, got, want, v.Deny, v.Other)
		}
	}
}

// TestInboxReadOnlyBashNodeWiringSmoke is the lean *Node adapter integration
// oracle. The exhaustive rule/AST/command/path tables live in
// internal/node/secgate/inbox_readonly_bash_test.go; here we only prove the
// thin adapter binds the real Node host and maps the real larkVerdict through
// larkCheck end to end (decision plus no permission card on the allow path).
func TestInboxReadOnlyBashNodeWiringSmoke(t *testing.T) {
	needsLarkGate(t)
	f := newInboxReadOnlyFixture(t, true, proto.ModeDefault)

	allowed := []string{
		"git -C " + filepath.ToSlash(f.repo) + " status",
		"cat " + filepath.ToSlash(filepath.Join(f.repo, "a.txt")) + " | sed -n '1,20p' | sort | uniq -c",
		"jq -r '.name' " + filepath.ToSlash(filepath.Join(f.repo, "data.json")),
		"rg -n larkCheck " + filepath.ToSlash(filepath.Join(f.repo, "server", "internal", "node")) + " | head -n 5",
	}
	for _, cmd := range allowed {
		before := len(f.fh.interactions())
		dec, reason, err := f.n.larkCheck(context.Background(), testThread, f.repo, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		if dec != "allow" {
			t.Fatalf("adapter: safe cmd %q dec=%q reason=%q want allow", cmd, dec, reason)
		}
		if len(f.fh.interactions()) != before {
			t.Fatalf("adapter: safe cmd %q opened a permission card", cmd)
		}
	}

	rejected := []string{
		"sed -i 's/a/b/' " + filepath.Join(f.repo, "f"),
		"cat ~/.ssh/id_rsa",
		"cat " + filepath.Join(f.repo, ".env"),
		"echo hi > " + filepath.Join(f.repo, "out.txt"),
		"python3 -c 'print(1)'",
	}
	for _, cmd := range rejected {
		dec, reason, err := f.n.larkCheck(context.Background(), testThread, f.repo, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		if dec == "allow" {
			t.Fatalf("adapter: unsafe cmd %q was allowed (reason=%q)", cmd, reason)
		}
	}

	// The disabled switch must not auto-allow the local read-only path.
	fOff := newInboxReadOnlyFixture(t, false, proto.ModeDefault)
	dec, _, err := fOff.n.larkCheck(context.Background(), testThread, fOff.repo, "git status",
		proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if dec == "allow" {
		t.Fatal("disabled AllowInboxLocalReadOnlyBash switch unexpectedly allowed git status")
	}

	// The root white-box help wrapper still delegates to secgate.
	if !inboxHelpOrVersionAllowed([]string{"git", "diff", "--help"}, nil) {
		t.Fatal("root inboxHelpOrVersionAllowed wrapper should delegate to secgate")
	}
	if inboxHelpOrVersionAllowed([]string{"rm", "--help"}, nil) {
		t.Fatal("root wrapper must keep the secgate help allowlist")
	}
}
