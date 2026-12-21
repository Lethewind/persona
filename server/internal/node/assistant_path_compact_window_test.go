//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// fakeCLI1M mirrors fakeCLI but reports a 1M context window in result.modelUsage
// so end-to-end tests exercise followWindow on a [1m] Claude model.
const fakeCLI1M = fakeCLIAuthStatus + `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
printf '%s\n' "$CLAUDE_CONFIG_DIR" > "$CLI_FAKE_DIR/cli-profile"
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$CLI_FAKE_DIR/stdin.jsonl"
  case "$line" in
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      echo "{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"$id\"}}" ;;
    *'"type":"user"'*)
      echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"claude-opus-5-5","usage":{"input_tokens":10,"cache_read_input_tokens":310000}}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"ok"}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"message_stop"},"parent_tool_use_id":null}'
      echo '{"type":"result","subtype":"success","result":"ok","modelUsage":{"claude-opus-5-5":{"inputTokens":10,"cacheReadInputTokens":310000,"contextWindow":1000000}}}' ;;
  esac
done
`

func resetPathCompactCaches(t *testing.T, names ...string) {
	t.Helper()
	launcherCache.Lock()
	oldAt, oldList, oldScripts, oldSettings, oldCodex := launcherCache.at, launcherCache.list, launcherCache.scripts, launcherCache.settings, launcherCache.codex
	launcherCache.at = time.Time{}
	launcherCache.list = nil
	launcherCache.scripts = nil
	launcherCache.settings = nil
	launcherCache.codex = nil
	launcherCache.Unlock()

	probeCache.Lock()
	oldProbeAt := make(map[string]time.Time, len(names))
	oldProbeGot := make(map[string]proto.LauncherDetail, len(names))
	hadProbe := make(map[string]bool, len(names))
	for _, name := range names {
		if at, ok := probeCache.at[name]; ok {
			oldProbeAt[name], oldProbeGot[name], hadProbe[name] = at, probeCache.got[name], true
		}
		delete(probeCache.at, name)
		delete(probeCache.got, name)
	}
	probeCache.Unlock()

	t.Cleanup(func() {
		launcherCache.Lock()
		launcherCache.at, launcherCache.list, launcherCache.scripts, launcherCache.settings, launcherCache.codex = oldAt, oldList, oldScripts, oldSettings, oldCodex
		launcherCache.Unlock()

		probeCache.Lock()
		for _, name := range names {
			if hadProbe[name] {
				probeCache.at[name] = oldProbeAt[name]
				probeCache.got[name] = oldProbeGot[name]
			} else {
				delete(probeCache.at, name)
				delete(probeCache.got, name)
			}
		}
		probeCache.Unlock()
	})
}

func writePathLauncher(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(os.Getenv("HOME"), "bin", name)
	if strings.HasPrefix(body, "#!") {
		return fakeexe.WriteMode(t, path, body, 0o700) // <name>.exe on Windows (#32726)
	}
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAssistantPathLauncherCompactWindowPolicy(t *testing.T) {
	fakeClaudeHomeBash(t, "exit 0\n")
	t.Setenv("CODEX_HOME", t.TempDir())
	names := []string{"customcc", "customcc1m", "customcc200", "customccsettings1m", "customccsettings200", "fwdcc", "shellcodex", "claude", "codex", traexAgent}
	resetPathCompactCaches(t, names...)

	home := os.Getenv("HOME")
	settings1M := filepath.Join(home, "own-1m.json")
	writeFile(t, settings1M, `{"env":{"CLAUDE_CODE_AUTO_COMPACT_WINDOW":"1000000","CLAUDE_CODE_MAX_CONTEXT_TOKENS":"1000000"}}`)
	settings200K := filepath.Join(home, "own-200k.json")
	writeFile(t, settings200K, `{"env":{"CLAUDE_CODE_AUTO_COMPACT_WINDOW":"200000","CLAUDE_CODE_MAX_CONTEXT_TOKENS":"1000000"}}`)
	writePathLauncher(t, "customcc", "#!/bin/sh\nexport ANTHROPIC_BASE_URL=https://gw.example.com\nexec claude \"$@\"\n")
	writePathLauncher(t, "customcc1m", "#!/bin/sh\nexport CLAUDE_CODE_AUTO_COMPACT_WINDOW=1000000 CLAUDE_CODE_MAX_CONTEXT_TOKENS=1000000\nexec claude \"$@\"\n")
	writePathLauncher(t, "customcc200", "#!/bin/sh\nexport CLAUDE_CODE_AUTO_COMPACT_WINDOW=200000 CLAUDE_CODE_MAX_CONTEXT_TOKENS=1000000\nexec claude \"$@\"\n")
	writePathLauncher(t, "customccsettings1m", "#!/bin/sh\nexec claude --settings \""+settings1M+"\" \"$@\"\n")
	writePathLauncher(t, "customccsettings200", "#!/bin/sh\nexec claude --settings \""+settings200K+"\" \"$@\"\n")
	helper := writePathLauncher(t, "fwd-helper", "#!/bin/sh\nshift 2\nexport CLAUDE_CONFIG_DIR=\""+filepath.Join(home, ".claude-custom")+"\"\nexec claude \"$@\"\n")
	writePathLauncher(t, "fwdcc", "#!/bin/sh\nexec \""+helper+"\" --scope work \"$@\"\n")
	// In both shells' startup files: which shell the node runs launchers in depends on the machine (pickLoginShell: zsh
	// where it is installed and a ~/.zshrc exists, as here, unless the login shell is bash on macOS; else bash).
	shellFunction := "function shellcodex { command codex \"$@\"; }\n"
	writeFile(t, filepath.Join(home, ".bashrc"), shellFunction)
	writeFile(t, filepath.Join(home, ".zshrc"), shellFunction)

	n := codexTestNode(t)
	n.dir = t.TempDir()
	cwd := t.TempDir()

	for _, tt := range []struct {
		name, launcher         string
		main                   bool
		limit                  int
		wantMainWin            int
		env                    string
		codex, idle, at1m, at2 int
	}{
		{"leader on PATH launcher declaring nothing", "customcc", false, 400_000, 400_000, "CLAUDE_CODE_AUTO_COMPACT_WINDOW=400000", 0, 300_000, 300_000, 150_000},
		{"main on PATH launcher declaring nothing", "customcc", true, 400_000, 400_000, "CLAUDE_CODE_AUTO_COMPACT_WINDOW=400000", 0, 300_000, 300_000, 150_000},
		{"leader on unobservable PATH launcher", "fwdcc", false, 400_000, 0, "", 0, 150_000, 750_000, 150_000},
		{"leader on PATH launcher declaring 1M", "customcc1m", false, 400_000, 400_000, "CLAUDE_CODE_AUTO_COMPACT_WINDOW=400000", 0, 300_000, 300_000, 150_000},
		{"leader on PATH launcher declaring 200K", "customcc200", false, 400_000, 400_000, "", 0, 150_000, 150_000, 150_000},
		{"leader on PATH launcher with 1M --settings", "customccsettings1m", false, 400_000, 400_000, "CLAUDE_CODE_AUTO_COMPACT_WINDOW=400000", 0, 300_000, 300_000, 150_000},
		{"leader on PATH launcher with 200K --settings", "customccsettings200", false, 400_000, 400_000, "", 0, 150_000, 150_000, 150_000},
		{"ordinary conversation on PATH launcher", "customcc", false, 0, 0, "", 0, 150_000, 750_000, 150_000},
		{"ordinary conversation on PATH launcher declaring 1M", "customcc1m", false, 0, 0, "", 0, 750_000, 750_000, 150_000},
		{"leader on plain claude", "claude", false, 400_000, 400_000, "CLAUDE_CODE_AUTO_COMPACT_WINDOW=400000", 0, 300_000, 300_000, 150_000},
		{"leader on unmanaged codex stays untouched", "codex", false, 400_000, 0, "", 0, 150_000, 750_000, 150_000},
		{"leader on shell codex function stays untouched", "shellcodex", false, 400_000, 0, "", 0, 150_000, 750_000, 150_000},
		{"leader on unmanaged traex stays untouched", traexAgent, false, 400_000, 0, "", 0, 150_000, 750_000, 150_000},
		{"leader on external adapter stays untouched", proto.ExternalLauncherName("example", "target"), false, 400_000, 0, "", 0, 150_000, 750_000, 150_000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := n.mainWindowOn(tt.launcher, tt.limit); got != tt.wantMainWin {
				t.Fatalf("mainWindowOn(%q, %d) = %d, want %d", tt.launcher, tt.limit, got, tt.wantMainWin)
			}
			c := n.assistantCompactionPolicy(tt.launcher, cwd, "", modelExecution{IsMain: tt.main, MainCompactWindow: tt.limit})
			if got := strings.Join(c.env(), " "); got != tt.env || c.codexLimit() != tt.codex || c.idle() != tt.idle {
				t.Fatalf("policy %+v: env %q codex %d idle %d, want %q %d %d", c, got, c.codexLimit(), c.idle(), tt.env, tt.codex, tt.idle)
			}
			p1m := &assistantProc{compactIdleAt: c.idle(), declaredWindow: c.declared()}
			p1m.mu.Lock()
			p1m.followWindow(1_000_000)
			got1m := p1m.compactIdleAt
			p1m.mu.Unlock()
			if got1m != tt.at1m {
				t.Fatalf("idle threshold after 1M report: %d, want %d", got1m, tt.at1m)
			}
			p200k := &assistantProc{compactIdleAt: c.idle(), declaredWindow: c.declared()}
			p200k.mu.Lock()
			p200k.followWindow(200_000)
			got200k := p200k.compactIdleAt
			p200k.mu.Unlock()
			if got200k != tt.at2 {
				t.Fatalf("idle threshold after 200K report: %d, want %d", got200k, tt.at2)
			}
		})
	}
}

func TestAssistantPathLauncherCompactWindowRPC(t *testing.T) {
	f := cliTestHome(t, func(t *testing.T, _ string) {
		fakeClaudeHomeBash(t, fakeCLI1M)
	})
	names := []string{"customcc", "customcc1m"}
	resetPathCompactCaches(t, names...)
	writePathLauncher(t, "customcc", "#!/bin/sh\nexport ANTHROPIC_BASE_URL=https://gw.example.com\nexec claude \"$@\"\n")
	writePathLauncher(t, "customcc1m", "#!/bin/sh\nexport CLAUDE_CODE_AUTO_COMPACT_WINDOW=1000000 CLAUDE_CODE_MAX_CONTEXT_TOKENS=1000000\nexec claude \"$@\"\n")

	send := func(method string, p map[string]any) string {
		t.Helper()
		p["text"], p["model_fingerprint"] = "hello", "fp"
		raw, err := nodeCall(t, f.n, method, p)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		var out struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &out)
		return out.SessionID
	}

	readStartSettingsEnv := func(t *testing.T, p *assistantProc) map[string]any {
		t.Helper()
		s, err := readLauncherSettings(settingsArg(p.cmd.Args), p.cwd, os.Getenv("HOME"))
		if err != nil {
			t.Fatalf("read start settings: %v (args=%q)", err, p.cmd.Args)
		}
		env, _ := s["env"].(map[string]any)
		return env
	}

	// Leader conversation on a PATH launcher running a [1m] model.
	leadID := send("assistant.send", map[string]any{
		"launcher":            "customcc",
		"cwd":                 t.TempDir(),
		"model":               "claude-opus-5-5[1m]",
		"is_main":             false,
		"main_compact_window": 400_000,
	})
	f.idle(t, leadID)
	leadProc := f.proc(leadID)
	if leadProc == nil {
		t.Fatal("leader conversation did not start")
	}
	if gotAuto, gotMax := envValue(leadProc.cmd.Env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW"), envValue(leadProc.cmd.Env, "CLAUDE_CODE_MAX_CONTEXT_TOKENS"); gotAuto != "400000" || gotMax != "" {
		t.Fatalf("leader process env: AUTO=%q MAX=%q, want 400000 and empty", gotAuto, gotMax)
	}
	leadSettingsEnv := readStartSettingsEnv(t, leadProc)
	if leadSettingsEnv["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] != "400000" {
		t.Fatalf("leader --settings env AUTO=%v, want 400000", leadSettingsEnv["CLAUDE_CODE_AUTO_COMPACT_WINDOW"])
	}
	if _, hasMax := leadSettingsEnv["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]; hasMax {
		t.Fatalf("leader --settings env unexpectedly set MAX: %v", leadSettingsEnv)
	}
	leadProc.mu.Lock()
	leadIdle, leadDeclared, leadCompactable := leadProc.compactIdleAt, leadProc.declaredWindow, leadProc.idleCompactable()
	leadProc.mu.Unlock()
	if leadDeclared != 400_000 || leadIdle != 300_000 || !leadCompactable {
		t.Fatalf("leader after 1M turn (310k tokens): declared=%d idle=%d compactable=%v, want 400000 300000 true", leadDeclared, leadIdle, leadCompactable)
	}
	if st, _ := f.n.state.get(leadID); st.IsMain || st.MainCompactWindow != 400_000 {
		t.Fatalf("leader state: IsMain=%v MainCompactWindow=%d, want false 400000", st.IsMain, st.MainCompactWindow)
	}
	if got := f.n.sessionAutoCompactThreshold(leadID, "customcc", 1_000_000); got != 400_000 {
		t.Fatalf("leader auto-compact threshold = %d, want 400000", got)
	}

	// Follow-up send with the same window reuses the process.
	send("session.send", map[string]any{"session_id": leadID, "launcher": "customcc", "model": "claude-opus-5-5[1m]", "is_main": false, "main_compact_window": 400_000})
	f.idle(t, leadID)
	if f.proc(leadID) != leadProc {
		t.Fatal("session.send with the same main_compact_window restarted the leader process")
	}

	// Follow-up send without a window restarts on the launcher's own window (750k idle on 1M model).
	send("session.send", map[string]any{"session_id": leadID, "launcher": "customcc", "model": "claude-opus-5-5[1m]", "is_main": false})
	f.idle(t, leadID)
	afterLead := f.proc(leadID)
	if afterLead == leadProc {
		t.Fatal("session.send without main_compact_window did not restart on launcher window")
	}
	afterLead.mu.Lock()
	afterIdle := afterLead.compactIdleAt
	afterLead.mu.Unlock()
	if envValue(afterLead.cmd.Env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW") != "" || afterIdle != 750_000 {
		t.Fatalf("after removing window: AUTO=%q idle=%d, want empty and 750000", envValue(afterLead.cmd.Env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW"), afterIdle)
	}
	if st, _ := f.n.state.get(leadID); st.MainCompactWindow != 0 {
		t.Fatalf("state MainCompactWindow = %d after removing window, want 0", st.MainCompactWindow)
	}

	// Main conversation on a PATH launcher that itself exports 1M: --settings pins 400000 over the wrapper's export.
	mainID := send("assistant.send", map[string]any{
		"launcher":            "customcc1m",
		"cwd":                 t.TempDir(),
		"model":               "claude-opus-5-5[1m]",
		"is_main":             true,
		"main_compact_window": 400_000,
	})
	f.idle(t, mainID)
	mainProc := f.proc(mainID)
	mainSettingsEnv := readStartSettingsEnv(t, mainProc)
	if mainSettingsEnv["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] != "400000" {
		t.Fatalf("main on 1M PATH launcher --settings AUTO=%v, want 400000", mainSettingsEnv["CLAUDE_CODE_AUTO_COMPACT_WINDOW"])
	}
	mainProc.mu.Lock()
	mainIdle, mainDeclared := mainProc.compactIdleAt, mainProc.declaredWindow
	mainProc.mu.Unlock()
	if mainDeclared != 400_000 || mainIdle != 300_000 {
		t.Fatalf("main on 1M PATH launcher: declared=%d idle=%d, want 400000 300000", mainDeclared, mainIdle)
	}

	// Ordinary conversation on the same PATH launcher keeps the model's 1M window (750k idle, no AUTO written).
	ordID := send("assistant.send", map[string]any{
		"launcher": "customcc",
		"cwd":      t.TempDir(),
		"model":    "claude-opus-5-5[1m]",
		"is_main":  false,
	})
	f.idle(t, ordID)
	ordProc := f.proc(ordID)
	ordSettingsEnv := readStartSettingsEnv(t, ordProc)
	if _, hasAuto := ordSettingsEnv["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]; hasAuto || envValue(ordProc.cmd.Env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW") != "" {
		t.Fatalf("ordinary conversation got AUTO written: settings=%v env=%q", ordSettingsEnv, envValue(ordProc.cmd.Env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW"))
	}
	ordProc.mu.Lock()
	ordIdle := ordProc.compactIdleAt
	ordProc.mu.Unlock()
	if ordIdle != 750_000 {
		t.Fatalf("ordinary conversation on 1M model idle=%d, want 750000", ordIdle)
	}

	// Warm spare on PATH launcher carries the window and is adopted by the main conversation's start.
	warmCwd := t.TempDir()
	if _, err := nodeCall(t, f.n, "assistant.warm", map[string]any{
		"launcher":            "customcc",
		"cwd":                 warmCwd,
		"is_main":             true,
		"main_compact_window": 400_000,
	}); err != nil {
		t.Fatalf("assistant.warm: %v", err)
	}
	f.n.mu.Lock()
	spare := f.n.spare
	f.n.mu.Unlock()
	if spare == nil || !spare.model.IsMain || spare.model.MainCompactWindow != 400_000 {
		t.Fatalf("warm spare on PATH launcher = %+v, want IsMain=true MainCompactWindow=400000", spare)
	}
	start := modelExecution{IsMain: true, MainCompactWindow: f.n.mainWindowOn("customcc", 400_000), ConfigDir: spare.model.ConfigDir}
	if f.n.adoptSpare(warmCwd, "customcc", start) != spare {
		t.Fatal("main conversation start did not adopt warm spare on PATH launcher")
	}
	spare.stop()

	// Cold compaction on PATH launcher refreshes MainCompactWindow from assistant.model.
	f.fh.mu.Lock()
	f.fh.model = map[string]any{"launcher": "customcc", "main_compact_window": 400_000, "origin_known": true}
	f.fh.mu.Unlock()
	coldID, coldCwd := newUUID(), t.TempDir()
	coldPath := filepath.Join(coldCwd, coldID+".jsonl")
	writeFile(t, coldPath, `{"type":"user","message":{"role":"user","content":"previous turn"}}`+"\n")
	f.n.setPath(coldID, coldPath)
	f.n.state.put(coldID, sessionState{Launcher: "customcc", Cwd: coldCwd, ConfigDir: "default", OriginKnown: true})
	if err := f.n.assistantCompact(context.Background(), coldID, false); err != nil {
		t.Fatalf("cold assistantCompact on PATH launcher: %v", err)
	}
	coldProc := f.proc(coldID)
	if coldProc == nil {
		t.Fatal("cold compaction on PATH launcher did not start process")
	}
	if got := envValue(coldProc.cmd.Env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW"); got != strconv.Itoa(400_000) || coldProc.declaredWindow != 400_000 {
		t.Fatalf("cold compaction on PATH launcher: AUTO=%q declared=%d, want 400000", got, coldProc.declaredWindow)
	}
}
