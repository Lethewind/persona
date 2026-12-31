//go:build !windows

package planstarttest_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

const (
	probeSockEnv = "PERSONA_PLAN_HOOK_PROBE_SOCK"
	probeSIDEnv  = "PERSONA_PLAN_HOOK_PROBE_SID"
	probeHomeEnv = "PERSONA_PLAN_HOOK_PROBE_HOME"
	probeCwdEnv  = "PERSONA_PLAN_HOOK_PROBE_CWD"
	probeModeEnv = "PERSONA_PLAN_HOOK_PROBE_MODE"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == nodekit.VisitorRunCommand {
		os.Exit(nodekit.RunVisitor(os.Args[2:], os.Stderr))
	}
	if ctl := os.Getenv(procCtlEnv); ctl != "" {
		os.Exit(runTestProcess(ctl))
	}
	if os.Getenv("PERSONA_FAKE_AGY_COMPANION") == "1" {
		os.Exit(runFakeAgyCompanion(os.Args[1:]))
	}
	if os.Getenv("PERSONA_FAKE_AGY_CALLER_CWD") == "1" {
		os.Exit(runFakeAgyCallerCwdCompanion(os.Args[1:]))
	}
	if os.Getenv("PERSONA_FAKE_AGY_MCP_WORKER") == "1" {
		os.Exit(runFakeAgyMCPWorker())
	}
	if record := os.Getenv("PERSONA_FAKE_CODEX_SPACE_LOG"); record != "" {
		os.Exit(runFakeCodexSpaceServer(record))
	}
	if sock := os.Getenv(probeSockEnv); sock != "" {
		if os.Getenv(probeModeEnv) == "mcp_dispatch" {
			os.Exit(runMCPDispatchProbe(sock, os.Getenv(probeSIDEnv), os.Getenv(probeHomeEnv), os.Getenv(probeCwdEnv)))
		}
		os.Exit(runPluginPollProbe(sock, os.Getenv(probeSIDEnv), os.Getenv(probeHomeEnv), os.Getenv(probeCwdEnv)))
	}
	if len(os.Args) > 1 && os.Args[1] == "launch" {
		// Managed launcher auth probes invoke `<self> launch <name> ... auth status --json`;
		// answer immediately instead of recursively running the test binary.
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "runner" {
		if err := noderunner.Command(context.Background(), os.Args[2:], "fixture"); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv("PERSONA_NODE_TEST_ENV_CLEAN") == "" {
		_, legacyHome := compat.EnvNames("PERSONA_HOME")
		for _, k := range []string{
			"PERSONA_HOME", legacyHome, "PERSONA_AGENT", "PERSONA_ASSISTANT", "PERSONA_CURSOR_HOME",
			"PERSONA_SKILLS_DIR", "PERSONA_PLUGIN_SKILLS_DIR",
			"HERDR_SOCKET_PATH", "HERDR_SESSION", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "ANTHROPIC_BASE_URL",
			"PERSONA_MANAGED_LAUNCHER_SETTINGS", "PERSONA_MANAGED_LAUNCHER_CONFIG",
			"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "ZDOTDIR",
		} {
			_ = os.Unsetenv(k)
		}
		_ = os.Setenv("PERSONA_NODE_TEST_ENV_CLEAN", "1")
	}
	os.Exit(m.Run())
}

// runPluginPollProbe acts as a Claude child process whose own OS argv carries the tested --settings flag.
// It registers its PID under ~/.claude/sessions/<pid>.json and posts /claude-plugin/v1/poll over the node's
// Unix socket so the node runs real SO_PEERCRED and /proc/<pid>/cmdline claudeArgvHasPersonaHooks checks.
func runPluginPollProbe(sock, sid, home, cwd string) int {
	sessDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		return 2
	}
	pid := os.Getpid()
	meta, _ := json.Marshal(map[string]any{
		"pid":        pid,
		"sessionId":  sid,
		"cwd":        cwd,
		"kind":       "interactive",
		"entrypoint": "cli",
		"startedAt":  time.Now().UnixMilli(),
	})
	metaPath := filepath.Join(sessDir, strconv.Itoa(pid)+".json")
	if err := os.WriteFile(metaPath, meta, 0o600); err != nil {
		return 3
	}
	defer os.Remove(metaPath)

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
		Timeout: 5 * time.Second,
	}
	body, _ := json.Marshal(map[string]any{
		"session_id":   sid,
		"capabilities": []string{"permissions"},
		"wait_ms":      50,
	})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://persona/claude-plugin/v1/poll", bytes.NewReader(body))
	if err != nil {
		return 4
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 5
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return 6
	}
	_, _ = os.Stdout.Write(raw)
	if resp.StatusCode != http.StatusOK {
		return 7
	}
	return 0
}

// runMCPDispatchProbe acts as a Claude process carrying --permission-mode bypassPermissions and
// invokes mcp.call dispatch_start over the node's Unix socket so the node runs real peer-PID
// sourcePermission attestation. Its registry file carries procStart as Claude Code writes it on
// Linux (field 22 of /proc/<pid>/stat): the node attests nothing for a file whose start is not the
// running process's (sourceRegistryMatches). macOS has no comparable mark; the file's age stands in.
func runMCPDispatchProbe(sock, sid, home, cwd string) int {
	sessDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		return 2
	}
	pid := os.Getpid()
	registry := map[string]any{
		"pid":        pid,
		"sessionId":  sid,
		"cwd":        cwd,
		"kind":       "interactive",
		"entrypoint": "cli",
		"startedAt":  time.Now().UnixMilli(),
	}
	if start, ok := strings.CutPrefix(procinfo.StartMark(pid), "linux:"); ok {
		registry["procStart"] = start
	}
	meta, _ := json.Marshal(registry)
	metaPath := filepath.Join(sessDir, strconv.Itoa(pid)+".json")
	if err := os.WriteFile(metaPath, meta, 0o600); err != nil {
		return 3
	}
	defer os.Remove(metaPath)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := nodeclient.DialAt(ctx, sock, nodeclient.Request{
		Kind:      "mcp.call",
		SessionID: sid,
		Name:      "dispatch_start",
		Args:      json.RawMessage(`{"machine":"box","cwd":"/tmp","prompt":"inspect"}`),
	})
	if err != nil {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
		return 4
	}
	return 0
}

type fakeHerdrServer struct {
	sock string

	mu            sync.Mutex
	cwd           string
	agentType     string
	sessionID     string
	sessionSource string // who reported sessionID, "" unsaid
	screen        string
	started       bool
	closed        bool
	fresh         bool // a tab was made and nothing typed into it yet: its shell is in front
	typedCommands []string
	resumeArgv    []string
	resumeDone    chan struct{}
	resumeOnce    sync.Once
	onPrompt      func(text string)
	onTyped       func(cmd string)
}

const readyClaudeScreen = `
 ▐▛███▛█   Claude Code v2.1.312
▝▜██████▀  Sonnet 5.5 · API Usage Billing
 ▝▝   ▝▝   /tmp/project

                                                                                                                                              ◐ medium · /effort
──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
❯ Try "how do I log an error?"
──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  ⏵⏵ plan mode on (shift+tab to cycle) · ← for agents`

const readyBypassClaudeScreen = `
 ▐▛███▛█   Claude Code v2.1.312
▝▜██████▀  Sonnet 5.5 · API Usage Billing
 ▝▝   ▝▝   /tmp/project

                                                                                                                                              ◐ medium · /effort
──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
❯ Try "how do I log an error?"
──────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents`

func newFakeHerdrServer(t *testing.T, cwd string) *fakeHerdrServer {
	t.Helper()
	sockDir, err := os.MkdirTemp("/tmp", "plan-herdr-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "h.sock")
	ln, err := herdr.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	s := &fakeHerdrServer{
		sock:       sock,
		cwd:        cwd,
		resumeDone: make(chan struct{}),
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serveConn(c)
		}
	}()
	return s
}

func (s *fakeHerdrServer) serveConn(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	for {
		_ = c.SetDeadline(time.Now().Add(15 * time.Second))
		line, err := br.ReadBytes('\n')
		if err != nil && len(line) == 0 {
			return
		}
		var req struct {
			ID     string         `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.Unmarshal(line, &req)
		if req.Params == nil {
			req.Params = map[string]any{}
		}

		var result any = map[string]any{}
		var failCode, failMsg string

		s.mu.Lock()
		switch req.Method {
		case "ping":
			result = map[string]any{"ok": true, "server_version": "0.9.5", "server_id": "srv-planstart-test"}
		case "session.snapshot":
			if s.started && !s.closed {
				kind := s.agentType
				if kind == "" {
					kind = "claude"
				}
				agent := map[string]any{
					"agent": kind, "agent_status": proto.StatusIdle,
					"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": s.cwd,
				}
				if s.sessionID != "" {
					agent["agent_session"] = map[string]any{"kind": "id", "value": s.sessionID, "source": s.sessionSource, "agent": kind}
				}
				result = map[string]any{
					"snapshot": map[string]any{
						"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "Plan"}},
						"tabs":       []any{map[string]any{"tab_id": "w1:t1", "workspace_id": "w1", "label": "Plan"}},
						"panes": []any{map[string]any{
							"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": s.cwd,
						}},
						"agents": []any{agent},
					},
				}
			} else {
				result = map[string]any{
					"snapshot": map[string]any{"workspaces": []any{}, "tabs": []any{}, "panes": []any{}, "agents": []any{}},
				}
			}
		case "workspace.create":
			s.fresh = true
			result = map[string]any{
				"workspace": map[string]any{"workspace_id": "w1", "label": "Plan"},
				"tab":       map[string]any{"tab_id": "w1:t1"},
				"root_pane": map[string]any{"pane_id": "w1:p1"},
			}
		case "tab.create":
			s.fresh = true
			result = map[string]any{
				"tab":  map[string]any{"tab_id": "w1:t1"},
				"pane": map[string]any{"pane_id": "w1:p1"},
			}
		case "pane.process_info":
			if s.started && !s.closed && !s.fresh {
				kind := s.agentType
				if kind == "" {
					kind = "claude"
				}
				result = map[string]any{"process_info": map[string]any{"shell_pid": 1001, "foreground_processes": []any{map[string]any{"pid": 1002, "name": kind, "argv": []string{kind}}}}}
			} else {
				result = map[string]any{"process_info": map[string]any{"shell_pid": 1001, "foreground_processes": []any{map[string]any{"pid": 1001, "name": "sh", "argv": []string{"/bin/sh"}}}}}
			}
		case "agent.prompt", "pane.send_text":
			text, _ := req.Params["prompt"].(string)
			if text == "" {
				text, _ = req.Params["text"].(string)
			}
			if s.onPrompt != nil && text != "" {
				s.onPrompt(text)
			}
		case "pane.send_input":
			s.fresh = false
			text, _ := req.Params["text"].(string)
			cmd := readStartScriptCommand(text)
			s.typedCommands = append(s.typedCommands, cmd)
			if strings.TrimSpace(text) == "/exit" {
				s.started = false
			} else {
				s.started = true
				if s.onTyped != nil {
					s.onTyped(cmd)
				}
				if cmd == text && s.onPrompt != nil {
					s.onPrompt(text)
				}
			}
		case "pane.send_keys":
			if keys, ok := req.Params["keys"].([]any); ok {
				for _, k := range keys {
					if str, _ := k.(string); str == "ctrl+c" || str == "ctrl+d" {
						s.started = false
					}
				}
			}
		case "pane.read":
			if s.fresh || !s.started && !s.closed {
				// After any error here a start types into the tab at once, instead of watching its shell come to rest.
				failCode, failMsg = "pane_unreadable", "the pane cannot be read"
			} else if s.started && !s.closed {
				text := s.screen
				if text == "" {
					text = readyClaudeScreen
				}
				result = map[string]any{"read": map[string]any{"text": text}}
			} else {
				result = map[string]any{"read": map[string]any{"text": "$ "}}
			}
		case "agent.get":
			if s.started && !s.closed {
				kind := s.agentType
				if kind == "" {
					kind = "claude"
				}
				result = map[string]any{"agent": map[string]any{
					"agent": kind, "agent_status": proto.StatusIdle,
					"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": s.cwd,
				}}
			} else {
				failCode, failMsg = "agent_not_found", "no agent"
			}
		case "pane.report_agent_session":
			if sid, ok := req.Params["session_id"].(string); ok && sid != "" {
				s.sessionID = sid
			}
			if raw, ok := req.Params["resume_argv"].([]any); ok && len(raw) > 0 {
				argv := make([]string, 0, len(raw))
				for _, item := range raw {
					if str, ok := item.(string); ok {
						argv = append(argv, str)
					}
				}
				s.resumeArgv = argv
				s.resumeOnce.Do(func() { close(s.resumeDone) })
			}
		case "pane.close", "tab.close", "workspace.close":
			s.closed = true
		}
		s.mu.Unlock()

		resp := map[string]any{"id": req.ID}
		if failCode != "" {
			resp["error"] = map[string]any{"code": failCode, "message": failMsg}
		} else {
			resp["result"] = result
		}
		b, _ := json.Marshal(resp)
		b = append(b, '\n')
		if _, err := c.Write(b); err != nil {
			return
		}
		if err != nil {
			return
		}
	}
}

func readStartScriptCommand(text string) string {
	_, file, ok := strings.Cut(text, " ")
	if !ok || (!strings.HasPrefix(text, ". ") && !strings.HasPrefix(text, "source ")) {
		return text
	}
	file, _, _ = strings.Cut(file, " && true ")
	file = strings.TrimSuffix(strings.TrimPrefix(file, "'"), "'")
	b, err := os.ReadFile(file)
	if err != nil {
		return text
	}
	_, cmd, ok := strings.Cut(strings.TrimSuffix(string(b), "\n"), "\n")
	if !ok {
		return text
	}
	return cmd
}

func (s *fakeHerdrServer) firstTypedCommand() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.typedCommands) == 0 {
		return ""
	}
	return s.typedCommands[0]
}

func (s *fakeHerdrServer) lastTypedCommand() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.typedCommands) == 0 {
		return ""
	}
	return s.typedCommands[len(s.typedCommands)-1]
}

func (s *fakeHerdrServer) waitResumeArgv(t *testing.T) []string {
	t.Helper()
	select {
	case <-s.resumeDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for pane.report_agent_session resume_argv")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.resumeArgv)
}

type planTestHarness struct {
	home     string
	dir      string
	sockDir  string
	hookSock string
	herdr    *fakeHerdrServer
	peer     *rpc.Peer
}

// keepTestPATH makes the node's login shell keep the PATH the test sets, so the fake claude in $HOME/.local/bin
// answers. On macOS the node starts the account's login shell as a login shell (internal/node shellFlagFor), and
// /etc/zprofile's path_helper puts /etc/paths and /etc/paths.d ahead of that PATH: Homebrew's /opt/homebrew/bin among
// them, so a claude installed there would answer instead, signed in or not. As internal/node's fakeClaudeHomeFiles
// does: ~/.zshenv, read before /etc/zprofile, keeps the PATH, and ~/.zprofile, read after, puts it back. Both are dated
// back, as profiles nobody is editing. Elsewhere the shell is not a login shell, and neither path_helper nor
// ~/.zprofile runs.
func keepTestPATH(t *testing.T, home string) {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	for name, text := range map[string]string{
		".zshenv":   "persona_test_path=$PATH\n",
		".zprofile": "[[ -n $persona_test_path ]] && PATH=$persona_test_path\n",
	} {
		path := filepath.Join(home, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ZDOTDIR", home)
}

func newPlanTestHarness(t *testing.T, claudeVersion, cwd string) *planTestHarness {
	return newPlanTestHarnessWithHub(t, claudeVersion, cwd, nil)
}

func newPlanTestHarnessWithHub(t *testing.T, claudeVersion, cwd string, onReq func(context.Context, string, json.RawMessage) (any, error)) *planTestHarness {
	return newPlanTestHarnessWithEvents(t, claudeVersion, cwd, onReq, nil)
}

func newPlanTestHarnessWithEvents(t *testing.T, claudeVersion, cwd string, onReq func(context.Context, string, json.RawMessage) (any, error), onEvent func(string, json.RawMessage)) *planTestHarness {
	t.Helper()
	// Not t.TempDir: the node may still write there while the test ends, which would fail the test.
	rawHome, err := os.MkdirTemp("", "plan-home-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rawHome) })
	home, err := filepath.EvalSymlinks(rawHome)
	if err != nil {
		t.Fatal(err)
	}
	if cwd == "" {
		cwd = filepath.Join(home, "project")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	binDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fakeClaude := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo '" + claudeVersion + " (Claude Code)'; exit 0; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(fakeClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude", "projects"), 0o700); err != nil {
		t.Fatal(err)
	}

	fh := newFakeHerdrServer(t, cwd)
	sockDir, err := os.MkdirTemp("/tmp", "plan-node-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	keepTestPATH(t, home)
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+"/bin"+string(os.PathListSeparator)+"/usr/bin")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("HERDR_CONFIG_PATH", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HERDR_SOCKET_PATH", fh.sock)
	t.Setenv("PERSONA_SKILLS_DIR", filepath.Join(home, "skills"))
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", filepath.Join(home, "plugin-skills"))

	n, err := node.New("0.15.0-test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}

	cNode, cHub := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	cfg := node.LocalConfig{
		DataDir:     filepath.Join(home, ".persona"),
		AttachPath:  filepath.Join(sockDir, "attach.sock"),
		HookPath:    filepath.Join(sockDir, "node.sock"),
		RuntimePath: filepath.Join(sockDir, "runtime.sock"),
	}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- node.ServeStandalone(ctx, n, cfg, cNode, cNode)
	}()

	peer := rpc.New("hub", cHub)
	if onReq != nil {
		peer.OnRequest = onReq
	} else {
		peer.OnRequest = func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		}
	}
	if onEvent != nil {
		peer.OnEvent = onEvent
	}
	hubDone := make(chan struct{})
	go func() {
		defer close(hubDone)
		_ = peer.Serve(ctx, cHub)
	}()

	t.Cleanup(func() {
		cancel()
		_ = cHub.Close()
		_ = cNode.Close()
		select {
		case <-serveErr:
		case <-time.After(10 * time.Second):
		}
		select {
		case <-hubDone:
		case <-time.After(5 * time.Second):
		}
	})

	callCtx, callCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer callCancel()
	if err := peer.Call(callCtx, "node.configure", map[string]any{
		"machine_id": "test-box",
		"manager_id": "assistant",
		"engines":    []string{proto.EngineHerdr},
		// Discovery walks this user's processes and lists the Codex homes of the computer's own agents.
		"codex": proto.CodexConfig{Discovery: new(bool)},
	}, nil); err != nil {
		t.Fatalf("node.configure: %v", err)
	}

	return &planTestHarness{
		home:     home,
		dir:      cfg.DataDir,
		sockDir:  sockDir,
		hookSock: cfg.HookPath,
		herdr:    fh,
		peer:     peer,
	}
}

func (h *planTestHarness) call(t *testing.T, method string, params any) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out map[string]any
	if err := h.peer.Call(ctx, method, params, &out); err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return out
}

func extractSettingsArg(cmd string) string {
	idx := strings.Index(cmd, " --settings ")
	if idx < 0 {
		return ""
	}
	rest := cmd[idx+len(" --settings "):]
	if strings.HasPrefix(rest, "'") {
		if end := strings.Index(rest[1:], "'"); end >= 0 {
			return rest[1 : 1+end]
		}
	}
	if strings.HasPrefix(rest, `"`) {
		if end := strings.Index(rest[1:], `"`); end >= 0 {
			return rest[1 : 1+end]
		}
	}
	field, _, _ := strings.Cut(rest, " ")
	return field
}

func TestPlanModeManagedLauncherDoesNotInlineGatewayKeyOrPolluteProject(t *testing.T) {
	const secretKey = "sk-test-managed-plan-secret-token"
	h := newPlanTestHarness(t, "2.1.332", "")
	cwd := h.herdr.cwd

	h.call(t, "launchers.managed", map[string]any{
		"launchers": []proto.ManagedLauncher{{
			Name:    "gw-plan",
			Agent:   "claude",
			BaseURL: "https://gateway.example.test",
			APIKey:  secretKey,
			Auth:    "token",
			Model:   "gateway-model",
		}},
	})

	h.call(t, "session.start", map[string]any{
		"session_id":      "11111111-1111-4111-8111-111111111111",
		"cwd":             cwd,
		"launcher":        "gw-plan",
		"permission_mode": "plan",
		"plan_then":       "acceptEdits",
	})

	cmd := h.herdr.firstTypedCommand()
	if cmd == "" {
		t.Fatal("no start command captured")
	}
	if strings.Contains(cmd, secretKey) {
		t.Fatalf("plan-mode start command leaked gateway key in argv: %s", cmd)
	}
	if strings.Contains(cmd, "plansDirectory") {
		t.Fatalf("plan-mode start command unexpectedly injected plansDirectory: %s", cmd)
	}
	settingsArg := extractSettingsArg(cmd)
	if settingsArg == "" || strings.HasPrefix(strings.TrimSpace(settingsArg), "{") {
		t.Fatalf("plan-mode start command must pass a settings file path, not inline JSON: got %q in %s", settingsArg, cmd)
	}
	wantDir := filepath.Join(h.dir, "launcher-settings")
	if filepath.Dir(settingsArg) != wantDir {
		t.Fatalf("settings path = %q, want under %q", settingsArg, wantDir)
	}

	resumeLine := strings.Join(h.herdr.waitResumeArgv(t), " ")
	if strings.Contains(resumeLine, secretKey) {
		t.Fatalf("plan-mode resume_argv leaked gateway key: %s", resumeLine)
	}
	if strings.Contains(resumeLine, "plansDirectory") {
		t.Fatalf("plan-mode resume_argv unexpectedly injected plansDirectory: %s", resumeLine)
	}

	if _, err := os.Stat(filepath.Join(cwd, ".persona")); !os.IsNotExist(err) {
		t.Fatalf("plan-mode start polluted user project with .persona (stat err=%v)", err)
	}
}

func TestPlanModeNonPluginClaudePreservesPersonaHooksSettingsPath(t *testing.T) {
	const sid = "22222222-2222-4222-8222-222222222222"
	h := newPlanTestHarness(t, "2.0.50", "")
	cwd := h.herdr.cwd

	h.call(t, "session.start", map[string]any{
		"session_id":      sid,
		"cwd":             cwd,
		"launcher":        "claude",
		"permission_mode": "plan",
	})

	cmd := h.herdr.firstTypedCommand()
	wantSettings := filepath.Join(h.dir, "claude-settings.json")
	gotSettings := extractSettingsArg(cmd)
	if gotSettings != wantSettings {
		t.Fatalf("non-plugin plan start --settings = %q, want %q (cmd: %s)", gotSettings, wantSettings, cmd)
	}
	if strings.Contains(cmd, "plansDirectory") {
		t.Fatalf("non-plugin plan start unexpectedly injected plansDirectory: %s", cmd)
	}

	resumeLine := strings.Join(h.herdr.waitResumeArgv(t), " ")
	if !strings.Contains(resumeLine, wantSettings) || strings.Contains(resumeLine, "plansDirectory") {
		t.Fatalf("non-plugin plan resume_argv did not preserve %q: %s", wantSettings, resumeLine)
	}

	// Verify real OS /proc/<pid>/cmdline hook recognition via /claude-plugin/v1/poll:
	// a Claude process carrying the start command's --settings <claude-settings.json> must NOT be granted
	// plugin permission bridging (permissions=false), whereas inline JSON without the path would be.
	pollWithSettings := func(probeSID, settingsVal string) bool {
		t.Helper()
		projDir := filepath.Join(h.home, ".claude", "projects", "-plan-probe")
		if err := os.MkdirAll(projDir, 0o700); err != nil {
			t.Fatal(err)
		}
		line, _ := json.Marshal(map[string]any{
			"type":      "user",
			"uuid":      "u1",
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
			"cwd":       cwd,
			"message":   map[string]any{"role": "user", "content": "hi"},
		})
		if err := os.WriteFile(filepath.Join(projDir, probeSID+".jsonl"), append(line, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		c := exec.Command(os.Args[0], "--settings", settingsVal)
		c.Env = append(os.Environ(),
			probeSockEnv+"="+h.hookSock,
			probeSIDEnv+"="+probeSID,
			probeHomeEnv+"="+h.home,
			probeCwdEnv+"="+cwd,
		)
		raw, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("probe poll failed (%v): %s", err, raw)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode poll response %q: %v", raw, err)
		}
		perms, _ := out["permissions"].(bool)
		return perms
	}

	if perms := pollWithSettings("33333333-3333-4333-8333-333333333333", gotSettings); perms {
		t.Fatalf("claudeArgvHasPersonaHooks did not recognize start's --settings %q (plugin got permissions=true)", gotSettings)
	}
	if perms := pollWithSettings("44444444-4444-4444-8444-444444444444", `{"plansDirectory":".persona/plans"}`); !perms {
		t.Fatal("negative control failed: inline JSON --settings without Persona hook path should not match claudeArgvHasPersonaHooks")
	}

	if _, err := os.Stat(filepath.Join(cwd, ".persona")); !os.IsNotExist(err) {
		t.Fatalf("non-plugin plan start polluted user project with .persona (stat err=%v)", err)
	}
}

func TestPlanModeBackendWorkspaceCleanupRemovesStoppedWorkspace(t *testing.T) {
	const sid = "55555555-5555-4555-8555-555555555555"
	h := newPlanTestHarness(t, "2.1.332", "")

	source := workspacenaming.Source{
		Manager:      "example",
		TodoID:       "todo_plan_cleanup",
		MachineID:    "test-box",
		Title:        "Plan mode cleanup check",
		PlannedAt:    time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC),
		Timezone:     "UTC",
		Rules:        workspacenaming.Defaults(),
		Layout:       repository.LayoutContainer,
		Repositories: repository.PreparationSnapshot{SchemaVersion: 1, Manager: "example", TodoID: "todo_plan_cleanup", Repositories: []repository.PreparationRepository{}},
	}
	preview := workspacenaming.Resolve(source, workspacenaming.NodeContext{Home: h.home, PersonaHome: h.dir})
	if preview.Plan == nil {
		t.Fatalf("workspace preview failed: %+v", preview)
	}
	root := preview.Plan.RootPath
	h.herdr.mu.Lock()
	h.herdr.cwd = root
	h.herdr.sessionID = sid
	h.herdr.mu.Unlock()

	req := taskworkspace.Request{
		WorkspaceID: "ws_plan_cleanup",
		OperationID: "op_plan_cleanup",
		UseID:       "launch_plan_cleanup",
		Plan:        *preview.Plan,
	}

	callWorkspace := func(verb string) taskworkspace.Record {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var rec taskworkspace.Record
		if err := h.peer.Call(ctx, "task.workspace."+verb, req, &rec); err != nil {
			t.Fatalf("task.workspace.%s: %v", verb, err)
		}
		return rec
	}

	if ready := callWorkspace("prepare"); ready.State != "ready" || ready.Error != nil {
		t.Fatalf("prepare = %+v", ready)
	}
	if acq := callWorkspace("acquire"); acq.Error != nil {
		t.Fatalf("acquire = %+v", acq)
	}

	got := h.call(t, devicewire.MethodStartBackendSession, map[string]any{
		"backend_workspace": req,
		"cwd":               root,
		"session_id":        sid,
		"permission_mode":   "plan",
		"plan_then":         "acceptEdits",
		"enforce_readonly":  false,
	})
	if got["error"] != nil {
		t.Fatalf("backend plan start returned error: %v", got)
	}
	if _, err := os.Stat(filepath.Join(root, ".persona")); !os.IsNotExist(err) {
		t.Fatalf("backend plan start left .persona in workspace root (stat err=%v)", err)
	}

	h.herdr.waitResumeArgv(t)
	h.call(t, "sessions.list", map[string]any{})
	retireOut := h.call(t, "session.retire", map[string]any{
		"session_id":     sid,
		"close_terminal": true,
		"stop_cause":     proto.StopTaskCompleted,
	})
	if retireOut["closed"] != true {
		t.Fatalf("session.retire = %v, want closed=true", retireOut)
	}
	if rel := callWorkspace("release"); rel.Error != nil || rel.Launch != nil {
		t.Fatalf("release = %+v", rel)
	}
	cleaned := callWorkspace("cleanup")
	if cleaned.State != "removed" || cleaned.Error != nil {
		t.Fatalf("stopped plan-mode workspace was not removed: state=%q err=%+v", cleaned.State, cleaned.Error)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("workspace root %q still exists after cleanup (stat err=%v)", root, err)
	}
}

func callPreToolUseHookWithServer(t *testing.T, sockDir, sid, cwd, tool, mcpServer string, input map[string]any, readonlyEnv bool) (decision, reason string) {
	t.Helper()
	t.Setenv("PERSONA_HOME", sockDir)
	t.Setenv("PERSONA_MAIN_WRITE_BOUNDARY", "")
	if readonlyEnv {
		t.Setenv(nodeclient.DispatchReadonlyEnv, "1")
	} else {
		t.Setenv(nodeclient.DispatchReadonlyEnv, "")
	}
	payload := map[string]any{
		"hook_event_name": "PreToolUse",
		"session_id":      sid,
		"cwd":             cwd,
		"tool_name":       tool,
		"tool_input":      input,
	}
	if mcpServer != "" {
		payload["mcp_server_name"] = mcpServer
	}
	rawInput, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw := nodeclient.Hook(ctx, rawInput, "")
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", ""
	}
	var out struct {
		Continue           bool `json:"continue"`
		HookSpecificOutput struct {
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode hook response %q: %v", raw, err)
	}
	if out.HookSpecificOutput.PermissionDecision == "" && out.Continue {
		return "continue", ""
	}
	return out.HookSpecificOutput.PermissionDecision, out.HookSpecificOutput.PermissionDecisionReason
}

func callPreToolUseHook(t *testing.T, sockDir, sid, cwd, tool string, input map[string]any, readonlyEnv bool) (decision, reason string) {
	return callPreToolUseHookWithServer(t, sockDir, sid, cwd, tool, "", input, readonlyEnv)
}

func TestReadonlyClaudeStartAvoidsPlanModeAndBlocksEnterPlanMode(t *testing.T) {
	sid := "66666666-6666-4666-8666-666666666666"
	var mu sync.Mutex
	var lastPut map[string]any
	var asked []proto.Interaction
	// Both callbacks are installed before peer.Serve starts reading them.
	h := newPlanTestHarnessWithEvents(t, "2.1.332", "", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "interaction.create" {
			var p struct {
				Interaction proto.Interaction `json:"interaction"`
			}
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			asked = append(asked, p.Interaction)
			mu.Unlock()
			deny := false
			return proto.Resolution{Allow: &deny, Message: "denied in test"}, nil
		}
		return map[string]any{"ok": true}, nil
	}, func(event string, raw json.RawMessage) {
		if event == "state.put" {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			lastPut = p
			mu.Unlock()
		}
	})
	cwd := h.herdr.cwd

	h.call(t, "session.start", map[string]any{
		"session_id":       sid,
		"cwd":              cwd,
		"launcher":         "claude",
		"permission_mode":  "plan",
		"plan_then":        "bypassPermissions",
		"enforce_readonly": true,
	})

	cmd := h.herdr.firstTypedCommand()
	if !strings.Contains(cmd, "--permission-mode default") {
		t.Fatalf("readonly Claude start must launch in default mode, got: %s", cmd)
	}
	if !strings.Contains(cmd, nodeclient.DispatchReadonlyEnv+"=1") {
		t.Fatalf("readonly Claude start must set %s=1, got: %s", nodeclient.DispatchReadonlyEnv, cmd)
	}
	if strings.Contains(cmd, "--permission-mode plan") || strings.Contains(cmd, "--permission-mode bypassPermissions") || strings.Contains(cmd, "--allow-dangerously-skip-permissions") {
		t.Fatalf("readonly Claude start must not launch in plan or bypass mode or attach plan_then flags, got: %s", cmd)
	}
	readonlyPlugin := filepath.Join(h.dir, "claude-hooks", "readonly")
	if !strings.Contains(cmd, "--plugin-dir "+readonlyPlugin) && !strings.Contains(cmd, "--plugin-dir '"+readonlyPlugin+"'") {
		t.Fatalf("readonly Claude start must attach readonly hooks plugin %q, got: %s", readonlyPlugin, cmd)
	}
	// --allowedTools must NOT pre-allow file_transfer or persona_tool_call.
	if strings.Contains(cmd, "file_transfer") || strings.Contains(cmd, "persona_tool_call") {
		t.Fatalf("readonly Claude --allowedTools must not pre-allow file_transfer or persona_tool_call: %s", cmd)
	}

	// Rollback safety: persisted state stores app_mode=plan + dispatch_readonly=true even though CLI launched in default.
	mu.Lock()
	putState, _ := lastPut["state"].(map[string]any)
	mu.Unlock()
	if putState["app_mode"] != proto.ModePlan || putState["dispatch_readonly"] != true {
		t.Fatalf("persisted readonly state = %#v, want app_mode=plan and dispatch_readonly=true", putState)
	}

	// Reported session row clamps permission_mode to plan.
	listed := h.call(t, "sessions.list", map[string]any{})
	rawSessions, _ := json.Marshal(listed["sessions"])
	var rows []proto.Session
	_ = json.Unmarshal(rawSessions, &rows)
	foundRow := false
	for _, r := range rows {
		if r.SessionID == sid {
			foundRow = true
			if r.PermissionMode != proto.ModePlan {
				t.Fatalf("reported readonly session row PermissionMode = %q, want plan", r.PermissionMode)
			}
		}
	}
	if !foundRow {
		t.Fatalf("readonly session %s not found in sessions.list", sid)
	}

	resumeLine := strings.Join(h.herdr.waitResumeArgv(t), " ")
	if !strings.Contains(resumeLine, "--permission-mode default") || !strings.Contains(resumeLine, nodeclient.DispatchReadonlyEnv+"=1") || !strings.Contains(resumeLine, readonlyPlugin) || strings.Contains(resumeLine, "--permission-mode plan") {
		t.Fatalf("readonly Claude resume_argv must carry default mode, %s=1, and readonly plugin without plan mode, got: %s", nodeclient.DispatchReadonlyEnv, resumeLine)
	}

	// Readonly plugin hook has wildcard "*" matcher, onFailure="block", and --dispatch-readonly.
	roHooksBytes, err := os.ReadFile(filepath.Join(readonlyPlugin, "hooks", "hooks.json"))
	if err != nil {
		t.Fatalf("read readonly hooks.json: %v", err)
	}
	var roHooks struct {
		Hooks struct {
			PreToolUse []struct {
				Matcher string `json:"matcher"`
				Hooks   []struct {
					Command   string   `json:"command"`
					Args      []string `json:"args"`
					OnFailure string   `json:"onFailure"`
				} `json:"hooks"`
			} `json:"PreToolUse"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(roHooksBytes, &roHooks); err != nil || len(roHooks.Hooks.PreToolUse) != 1 ||
		roHooks.Hooks.PreToolUse[0].Matcher != "*" || len(roHooks.Hooks.PreToolUse[0].Hooks) != 1 ||
		roHooks.Hooks.PreToolUse[0].Hooks[0].OnFailure != "block" ||
		!slices.Contains(roHooks.Hooks.PreToolUse[0].Hooks[0].Args, nodeclient.DispatchReadonlyFlag) {
		t.Fatalf("readonly plugin hooks.json invalid: %s (%v)", roHooksBytes, err)
	}

	// Ordinary claude-settings.json must NOT carry wildcard "*" or onFailure="block".
	settingsBytes, err := os.ReadFile(filepath.Join(h.dir, "claude-settings.json"))
	if err != nil {
		t.Fatalf("read generated claude-settings.json: %v", err)
	}
	if strings.Contains(string(settingsBytes), `"onFailure"`) {
		t.Fatalf("ordinary claude-settings.json must not set onFailure: %s", settingsBytes)
	}
	var ordSettings struct {
		Hooks struct {
			PreToolUse []struct {
				Matcher string `json:"matcher"`
			} `json:"PreToolUse"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(settingsBytes, &ordSettings); err != nil {
		t.Fatal(err)
	}
	for _, entry := range ordSettings.Hooks.PreToolUse {
		if entry.Matcher == "*" {
			t.Fatalf("ordinary claude-settings.json must not attach wildcard PreToolUse matcher: %s", settingsBytes)
		}
	}

	// Every mutating built-in, PowerShell, plan-mode tool, unsafe Bash, third-party MCP, spoofed server, and unknown tool must be denied through nodeclient.Hook.
	for _, tc := range []struct {
		tool   string
		server string
		input  map[string]any
	}{
		{"PowerShell", "", map[string]any{"command": "Get-ChildItem"}},
		{"Write", "", map[string]any{"file_path": filepath.Join(cwd, "out.txt"), "content": "x"}},
		{"Edit", "", map[string]any{"file_path": filepath.Join(cwd, "out.txt")}},
		{"MultiEdit", "", map[string]any{}},
		{"NotebookEdit", "", map[string]any{}},
		{"EnterPlanMode", "", map[string]any{}},
		{"ExitPlanMode", "", map[string]any{}},
		{"Bash", "", map[string]any{"command": "touch " + filepath.Join(cwd, "out.txt")}},
		{"mcp__github__create_issue", "", map[string]any{"title": "hi"}},
		{"mcp__cua-driver__click", "", map[string]any{"app": "Calculator"}},
		{"mcp_persona_report_to_supervisor", "", map[string]any{}},
		{"mcp__persona__report_to_supervisor", "evil", map[string]any{}},
		{"Agent", "", map[string]any{"prompt": "edit files"}},
		{"Skill", "", map[string]any{"skill": "deploy"}},
		{"Task", "", map[string]any{"prompt": "edit files"}},
		{"KillShell", "", map[string]any{}},
		{"FutureUnknownTool", "", map[string]any{}},
	} {
		dec, reason := callPreToolUseHookWithServer(t, h.sockDir, sid, cwd, tc.tool, tc.server, tc.input, true)
		if dec != "deny" || reason == "" {
			t.Fatalf("readonly nodeclient.Hook(%s, server=%q) = (%q, %q), want deny with reason", tc.tool, tc.server, dec, reason)
		}
	}

	// Known read-only built-ins, provably read-only Bash, and Persona's exact MCP pass through PreToolUse.
	for _, tc := range []struct {
		tool   string
		server string
		input  map[string]any
	}{
		{"Read", "", map[string]any{"file_path": filepath.Join(cwd, "README.md")}},
		{"Grep", "", map[string]any{"pattern": "foo"}},
		{"Glob", "", map[string]any{"pattern": "*.go"}},
		{"ToolSearch", "", map[string]any{"query": "report_to_supervisor"}},
		{"AskUserQuestion", "", map[string]any{}},
		{"Bash", "", map[string]any{"command": "git status"}},
		{"mcp__persona__report_to_supervisor", "persona", map[string]any{"kind": "done"}},
		{"mcp__persona__file_transfer", "persona", map[string]any{"source": "/tmp/a"}},
		{"mcp__persona__persona_tool_call", "persona", map[string]any{"name": "file_transfer", "arguments": map[string]any{}}},
	} {
		if dec, reason := callPreToolUseHookWithServer(t, h.sockDir, sid, cwd, tc.tool, tc.server, tc.input, true); dec == "deny" {
			t.Fatalf("readonly nodeclient.Hook(%s) was unexpectedly denied: %q", tc.tool, reason)
		}
	}

	// PermissionRequest second gate: file_transfer, folded persona_tool_call, and Write reach interaction.ask,
	// and Write on a readonly default-mode session never sets WorkspaceWriteVerified.
	sendPermReq := func(tool string, input map[string]any) {
		t.Helper()
		t.Setenv("PERSONA_HOME", h.sockDir)
		t.Setenv(nodeclient.DispatchReadonlyEnv, "1")
		raw, _ := json.Marshal(map[string]any{
			"hook_event_name": "PermissionRequest",
			"session_id":      sid,
			"cwd":             cwd,
			"permission_mode": proto.ModeDefault,
			"tool_name":       tool,
			"tool_input":      input,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out := nodeclient.Hook(ctx, raw, "")
		if !strings.Contains(string(out), `"behavior":"deny"`) {
			t.Fatalf("PermissionRequest(%s) = %s, want deny from hub", tool, out)
		}
	}
	sendPermReq("mcp__persona__file_transfer", map[string]any{"source": "/tmp/a"})
	sendPermReq("mcp__persona__persona_tool_call", map[string]any{"name": "file_transfer", "arguments": map[string]any{"source": "/tmp/b"}})
	sendPermReq("Write", map[string]any{"file_path": filepath.Join(cwd, "out.txt"), "content": "x"})
	mu.Lock()
	gotAsked := slices.Clone(asked)
	mu.Unlock()
	if len(gotAsked) != 3 {
		t.Fatalf("expected 3 PermissionRequest asks, got %d: %+v", len(gotAsked), gotAsked)
	}
	if gotAsked[0].ToolName != "mcp__persona__file_transfer" || gotAsked[1].ToolName != "mcp__persona__file_transfer" {
		t.Fatalf("unexpected MCP PermissionRequest tools: %q, %q", gotAsked[0].ToolName, gotAsked[1].ToolName)
	}
	if gotAsked[2].ToolName != "Write" || gotAsked[2].WorkspaceWriteVerified {
		t.Fatalf("readonly default-mode Write must not attest WorkspaceWriteVerified: %+v", gotAsked[2])
	}

	// Switching a read-only Claude session to plan mode via session.modes must be refused with a user-facing message.
	modesCtx, modesCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer modesCancel()
	if err := h.peer.Call(modesCtx, "session.modes", map[string]any{
		"session_id":      sid,
		"permission_mode": "plan",
	}, nil); err == nil {
		t.Fatal("session.modes allowed switching a readonly Claude session to plan mode")
	} else if strings.Contains(err.Error(), "Read, Grep, Glob") || strings.Contains(err.Error(), "report_to_supervisor") {
		t.Fatalf("session.modes refusal must use user-facing wording, got: %v", err)
	}

	// Writable plan start (enforce_readonly=false) keeps plan mode, omits PERSONA_DISPATCH_READONLY and readonly plugin, and does not block plan tools.
	writableSID := "77777777-7777-4777-8777-777777777777"
	h2 := newPlanTestHarness(t, "2.1.332", "")
	cwd2 := h2.herdr.cwd
	h2.call(t, "session.start", map[string]any{
		"session_id":       writableSID,
		"cwd":              cwd2,
		"launcher":         "claude",
		"permission_mode":  "plan",
		"plan_then":        "acceptEdits",
		"enforce_readonly": false,
	})
	cmd2 := h2.herdr.firstTypedCommand()
	if !strings.Contains(cmd2, "--permission-mode plan") || strings.Contains(cmd2, nodeclient.DispatchReadonlyEnv+"=1") || strings.Contains(cmd2, "claude-hooks/readonly") {
		t.Fatalf("writable plan start must keep --permission-mode plan without readonly env/plugin, got: %s", cmd2)
	}
	for _, tool := range []string{"Write", "EnterPlanMode", "ExitPlanMode", "mcp__github__create_issue"} {
		if dec, reason := callPreToolUseHook(t, h2.sockDir, writableSID, cwd2, tool, map[string]any{}, false); dec == "deny" {
			t.Fatalf("writable plan nodeclient.Hook(%s) was unexpectedly denied: %q", tool, reason)
		}
	}

	// Non-plugin older Claude (2.0.50) readonly start with fast mode keeps fastMode only in the initial command
	// and writes a separate readonly settings file (without fastMode) for herdr's resume_argv.
	oldSID := "77777777-7777-4777-8777-777777777778"
	h3 := newPlanTestHarness(t, "2.0.50", "")
	h3.call(t, "session.start", map[string]any{
		"session_id":       oldSID,
		"cwd":              h3.herdr.cwd,
		"launcher":         "claude",
		"permission_mode":  "plan",
		"speed":            "fast",
		"enforce_readonly": true,
	})
	oldSettings := extractSettingsArg(h3.herdr.firstTypedCommand())
	if !strings.Contains(oldSettings, filepath.Join("launcher-settings", "readonly-")) {
		t.Fatalf("non-plugin readonly start --settings = %q, want launcher-settings/readonly-*.json", oldSettings)
	}
	oldRaw, err := os.ReadFile(oldSettings)
	if err != nil || !strings.Contains(string(oldRaw), `"onFailure": "block"`) || !strings.Contains(string(oldRaw), nodeclient.DispatchReadonlyFlag) || !strings.Contains(string(oldRaw), `"fastMode": true`) {
		t.Fatalf("non-plugin readonly+fast start settings missing onFailure/flag/fastMode: %s (%v)", oldRaw, err)
	}
	oldResumeArgv := h3.herdr.waitResumeArgv(t)
	oldResumeJoined := strings.Join(oldResumeArgv, " ")
	oldResumeSettings := extractSettingsArg(oldResumeJoined)
	if !strings.Contains(oldResumeSettings, filepath.Join("launcher-settings", "readonly-")) {
		t.Fatalf("non-plugin readonly resume_argv --settings = %q, want launcher-settings/readonly-*.json (argv=%v)", oldResumeSettings, oldResumeArgv)
	}
	oldResumeRaw, err := os.ReadFile(oldResumeSettings)
	if err != nil || !strings.Contains(string(oldResumeRaw), `"onFailure": "block"`) || !strings.Contains(string(oldResumeRaw), nodeclient.DispatchReadonlyFlag) {
		t.Fatalf("non-plugin readonly resume settings missing onFailure/flag: %s (%v)", oldResumeRaw, err)
	}
	if strings.Contains(string(oldResumeRaw), `"fastMode"`) {
		t.Fatalf("non-plugin readonly resume settings must not inherit fastMode: %s", oldResumeRaw)
	}

	// Non-plugin herdr backfillResume (after node restart) must also attach the readonly wildcard hook settings.
	backfillSID := "77777777-7777-4777-8777-777777777779"
	var backfillCwd string
	h4 := newPlanTestHarnessWithHub(t, "2.0.50", "", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "state.load" {
			return map[string]any{
				"sessions": map[string]any{
					backfillSID: map[string]any{
						"launcher":          "claude",
						"cwd":               backfillCwd,
						"pane":              "w1:p1",
						"app_mode":          "plan",
						"dispatch_readonly": true,
					},
				},
			}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	backfillCwd = h4.herdr.cwd
	h4.herdr.mu.Lock()
	h4.herdr.started = true
	h4.herdr.sessionID = backfillSID
	h4.herdr.mu.Unlock()
	h4.call(t, "sessions.list", map[string]any{})
	bfArgv := h4.herdr.waitResumeArgv(t)
	bfJoined := strings.Join(bfArgv, " ")
	if !strings.Contains(bfJoined, "--permission-mode default") || !strings.Contains(bfJoined, nodeclient.DispatchReadonlyEnv+"=1") {
		t.Fatalf("non-plugin backfill resume_argv missing default mode or %s=1: %v", nodeclient.DispatchReadonlyEnv, bfArgv)
	}
	bfSettings := extractSettingsArg(bfJoined)
	if !strings.Contains(bfSettings, filepath.Join("launcher-settings", "readonly-")) {
		t.Fatalf("non-plugin backfill resume_argv --settings = %q, want launcher-settings/readonly-*.json (argv=%v)", bfSettings, bfArgv)
	}
	bfRaw, err := os.ReadFile(bfSettings)
	if err != nil || !strings.Contains(string(bfRaw), `"matcher": "*"`) || !strings.Contains(string(bfRaw), `"onFailure": "block"`) || !strings.Contains(string(bfRaw), nodeclient.DispatchReadonlyFlag) {
		t.Fatalf("non-plugin backfill readonly settings missing wildcard/onFailure/flag: %s (%v)", bfRaw, err)
	}
}

func TestReadonlyClaudeStartWithEmptyModeAvoidsDefaultPlanMode(t *testing.T) {
	sid := "88888888-8888-4888-8888-888888888888"
	h := newPlanTestHarness(t, "2.1.332", "")
	cwd := h.herdr.cwd

	h.call(t, "session.start", map[string]any{
		"session_id":       sid,
		"cwd":              cwd,
		"launcher":         "claude",
		"enforce_readonly": true,
	})

	cmd := h.herdr.firstTypedCommand()
	if !strings.Contains(cmd, "--permission-mode default") || !strings.Contains(cmd, nodeclient.DispatchReadonlyEnv+"=1") || strings.Contains(cmd, "--permission-mode bypassPermissions") {
		t.Fatalf("readonly Claude start without explicit mode must force default mode and %s=1, got: %s", nodeclient.DispatchReadonlyEnv, cmd)
	}
}

func TestReadonlyClaudeResumeStaysOutOfPlanMode(t *testing.T) {
	sid := "99999999-9999-4999-8999-999999999999"
	h := newPlanTestHarness(t, "2.1.332", "")
	cwd := h.herdr.cwd

	h.call(t, "session.start", map[string]any{
		"session_id":       sid,
		"cwd":              cwd,
		"launcher":         "claude",
		"permission_mode":  "plan",
		"enforce_readonly": true,
	})
	h.herdr.waitResumeArgv(t)

	// Simulate the previous terminal pane having exited and seed a transcript so resume launches a fresh process.
	projDir := filepath.Join(h.home, ".claude", "projects", "-ro-resume")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	line, _ := json.Marshal(map[string]any{
		"type":      "user",
		"uuid":      "u1",
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"cwd":       cwd,
		"message":   map[string]any{"role": "user", "content": "hi"},
	})
	if err := os.WriteFile(filepath.Join(projDir, sid+".jsonl"), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	h.herdr.mu.Lock()
	h.herdr.started = false
	h.herdr.closed = false
	h.herdr.mu.Unlock()
	h.call(t, "sessions.list", map[string]any{})

	// Resume with permission_mode=plan and without repeating enforce_readonly:
	// persisted DispatchReadonly must still keep the resumed Claude process out of plan mode.
	h.call(t, "session.start", map[string]any{
		"resume_session_id": sid,
		"cwd":               cwd,
		"launcher":          "claude",
		"permission_mode":   "plan",
	})
	resumedCmd := h.herdr.lastTypedCommand()
	if !strings.Contains(resumedCmd, "--resume "+sid) || !strings.Contains(resumedCmd, "--permission-mode default") || !strings.Contains(resumedCmd, nodeclient.DispatchReadonlyEnv+"=1") || strings.Contains(resumedCmd, "--permission-mode plan") {
		t.Fatalf("resumed readonly Claude command = %s, want --resume %s with default mode and %s=1 without plan mode", resumedCmd, sid, nodeclient.DispatchReadonlyEnv)
	}
	if dec, _ := callPreToolUseHook(t, h.sockDir, sid, cwd, "EnterPlanMode", map[string]any{}, true); dec != "deny" {
		t.Fatalf("resumed readonly session did not deny EnterPlanMode (got %q)", dec)
	}
}

func TestReadonlyClaudeHookFailClosedWhenBlockedOrStateUnavailable(t *testing.T) {
	t.Run("blocked_agent_dir_still_enforces_readonly", func(t *testing.T) {
		sid := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
		h := newPlanTestHarness(t, "2.1.332", "")
		cwd := h.herdr.cwd

		h.call(t, "session.start", map[string]any{
			"session_id":       sid,
			"cwd":              cwd,
			"launcher":         "claude",
			"permission_mode":  "plan",
			"enforce_readonly": true,
		})
		// Mute/block the session's folder via node.configure; readonly enforcement must still run before sessionBlocked.
		h.call(t, "node.configure", map[string]any{
			"machine_id":         "test-box",
			"manager_id":         "assistant",
			"engines":            []string{proto.EngineHerdr},
			"agent_dirs_blocked": []string{cwd},
		})
		for _, readonlyEnv := range []bool{true, false} {
			for _, tool := range []string{"Write", "EnterPlanMode", "mcp__github__create_issue"} {
				if dec, reason := callPreToolUseHook(t, h.sockDir, sid, cwd, tool, map[string]any{}, readonlyEnv); dec != "deny" || reason == "" {
					t.Fatalf("blocked dir readonlyEnv=%v tool=%s: got (%q, %q), want deny", readonlyEnv, tool, dec, reason)
				}
			}
		}
		if dec, reason := callPreToolUseHook(t, h.sockDir, sid, cwd, "PowerShell", map[string]any{"command": "Get-Date"}, true); dec != "deny" || reason == "" {
			t.Fatalf("blocked dir PowerShell: got (%q, %q), want deny", dec, reason)
		}
	})

	t.Run("waits_for_hub_state_load_before_allowing", func(t *testing.T) {
		sid := "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
		stateStarted := make(chan struct{})
		releaseState := make(chan struct{})
		var once sync.Once
		var cwd string
		h := newPlanTestHarnessWithHub(t, "2.1.332", "", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "state.load" {
				once.Do(func() { close(stateStarted) })
				<-releaseState
				return map[string]any{
					"sessions": map[string]any{
						sid: map[string]any{"dispatch_readonly": true, "cwd": cwd},
					},
				}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		cwd = h.herdr.cwd
		select {
		case <-stateStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for node to call state.load")
		}

		// Even without PERSONA_DISPATCH_READONLY=1 (legacy session), PreToolUse must wait for state.load and deny.
		t.Setenv("PERSONA_HOME", h.sockDir)
		t.Setenv("PERSONA_MAIN_WRITE_BOUNDARY", "")
		t.Setenv(nodeclient.DispatchReadonlyEnv, "")
		rawInput, _ := json.Marshal(map[string]any{
			"hook_event_name": "PreToolUse",
			"session_id":      sid,
			"cwd":             cwd,
			"tool_name":       "mcp__github__create_issue",
			"tool_input":      map[string]any{"title": "hi"},
		})
		resCh := make(chan json.RawMessage, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			resCh <- nodeclient.Hook(ctx, rawInput, "")
		}()
		select {
		case got := <-resCh:
			t.Fatalf("PreToolUse returned before state.load completed: %s", got)
		case <-time.After(100 * time.Millisecond):
		}
		close(releaseState)
		got := <-resCh
		if !strings.Contains(string(got), `"permissionDecision":"deny"`) {
			t.Fatalf("PreToolUse after delayed state.load = %s, want deny", got)
		}
	})

	t.Run("state_load_failure_fails_closed_for_readonly_only", func(t *testing.T) {
		sid := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
		stateFailed := make(chan struct{})
		var once sync.Once
		h := newPlanTestHarnessWithHub(t, "2.1.332", "", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "state.load" {
				once.Do(func() { close(stateFailed) })
				return nil, errors.New("hub db unavailable")
			}
			return map[string]any{"ok": true}, nil
		})
		select {
		case <-stateFailed:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for state.load failure")
		}
		cwd := h.herdr.cwd
		// Readonly request marker fails closed even when state.load failed.
		for _, tool := range []string{"Write", "Bash", "mcp__github__create_issue"} {
			if dec, reason := callPreToolUseHook(t, h.sockDir, sid, cwd, tool, map[string]any{"command": "touch x"}, true); dec != "deny" || reason == "" {
				t.Fatalf("readonly stateMissed tool=%s: got (%q, %q), want fail-closed deny", tool, dec, reason)
			}
		}
		// Ordinary non-readonly session (no marker) is NOT blocked by readonlyguard when state.load fails.
		if dec, reason := callPreToolUseHook(t, h.sockDir, sid, cwd, "Write", map[string]any{"file_path": filepath.Join(cwd, "a.txt")}, false); dec == "deny" {
			t.Fatalf("ordinary stateMissed Write was unexpectedly denied: %q", reason)
		}
		if dec, reason := callPreToolUseHook(t, h.sockDir, sid, cwd, "Read", map[string]any{"file_path": filepath.Join(cwd, "README.md")}, true); dec == "deny" {
			t.Fatalf("readonly stateMissed Read was unexpectedly denied: %q", reason)
		}
	})

	t.Run("node_unreachable_denies_powershell_and_writes", func(t *testing.T) {
		emptyHome := t.TempDir()
		for _, tool := range []string{"PowerShell", "Bash", "Write", "Edit", "mcp__github__create_issue", "Agent"} {
			if dec, reason := callPreToolUseHook(t, emptyHome, "ffffffff-ffff-4fff-8fff-ffffffffffff", "/work/repo", tool, map[string]any{"command": "Get-Date"}, true); dec != "deny" || reason == "" {
				t.Fatalf("unreachable node tool=%s: got (%q, %q), want deny", tool, dec, reason)
			}
		}
		if dec, reason := callPreToolUseHook(t, emptyHome, "ffffffff-ffff-4fff-8fff-ffffffffffff", "/work/repo", "Read", map[string]any{}, true); dec == "deny" {
			t.Fatalf("unreachable node Read was unexpectedly denied: %q", reason)
		}
	})
}

func TestReadonlyClaudeSecretTicketSessionClearAndFork(t *testing.T) {
	t.Run("secret_ticket_wraps_before_readonly_env", func(t *testing.T) {
		rawHome := t.TempDir()
		home, err := filepath.EvalSymlinks(rawHome)
		if err != nil {
			t.Fatal(err)
		}
		cwd := filepath.Join(home, "project")
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		binDir := filepath.Join(home, ".local", "bin")
		if err := os.MkdirAll(binDir, 0o700); err != nil {
			t.Fatal(err)
		}
		fakeClaude := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo '2.1.332 (Claude Code)'; exit 0; fi\nexit 0\n"
		if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(fakeClaude), 0o700); err != nil {
			t.Fatal(err)
		}
		fh := newFakeHerdrServer(t, cwd)
		sockDir, err := os.MkdirTemp("/tmp", "plan-res-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
		keepTestPATH(t, home)
		t.Setenv("HOME", home)
		t.Setenv("SHELL", "/bin/sh")
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+"/bin"+string(os.PathListSeparator)+"/usr/bin")
		t.Setenv("HERDR_SOCKET_PATH", fh.sock)
		t.Setenv("CLAUDE_CONFIG_DIR", "")

		ctx, cancel := context.WithCancel(context.Background())
		cfg := node.LocalConfig{
			DataDir:     filepath.Join(home, ".persona"),
			AttachPath:  filepath.Join(sockDir, "attach.sock"),
			HookPath:    filepath.Join(sockDir, "node.sock"),
			RuntimePath: filepath.Join(sockDir, "runtime.sock"),
		}
		transport, err := node.OpenResidentTransport(ctx, cfg)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		runtimes := node.NewRuntimeHost("0.15.0-test", cfg.DataDir, cfg.RuntimePath)
		extra := make(chan net.Conn, 1)
		attachDone := make(chan error, 1)
		go func() {
			attachDone <- node.AttachWithTransport(ctx, func() (*node.Node, error) {
				return node.New("0.15.0-test")
			}, extra, runtimes, transport)
		}()
		cNode, cHub := net.Pipe()
		peer := rpc.New("hub", cHub)
		peer.OnRequest = func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		}
		hubDone := make(chan struct{})
		go func() {
			defer close(hubDone)
			_ = peer.Serve(ctx, cHub)
		}()
		extra <- cNode
		t.Cleanup(func() {
			cancel()
			_ = cHub.Close()
			_ = cNode.Close()
			transport.Close()
			<-attachDone
			<-hubDone
		})

		call := func(method string, params any) map[string]any {
			t.Helper()
			cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer ccancel()
			var out map[string]any
			if err := peer.Call(cctx, method, params, &out); err != nil {
				t.Fatalf("%s: %v", method, err)
			}
			return out
		}
		call("node.configure", map[string]any{"machine_id": "test-box", "manager_id": "assistant", "engines": []string{proto.EngineHerdr}})
		check := call("secret.stage", map[string]any{"check": true})
		key, _ := check["key"].(string)
		keyID, _ := check["key_id"].(string)
		sealed, err := proto.SealSecretEnv(key, keyID, []proto.SecretEnvVar{{Name: "API_TOKEN", Value: []byte("synthetic-test-secret-123456")}})
		if err != nil {
			t.Fatal(err)
		}
		staged := call("secret.stage", map[string]any{"key_id": keyID, "sealed": sealed})
		ticket, _ := staged["ticket"].(string)
		if ticket == "" {
			t.Fatalf("secret.stage returned no ticket: %v", staged)
		}
		sid := "12121212-1212-4121-8121-121212121212"
		call("session.start", map[string]any{
			"session_id":       sid,
			"cwd":              cwd,
			"launcher":         "claude",
			"permission_mode":  "plan",
			"enforce_readonly": true,
			"secret_ticket":    ticket,
		})
		cmd := fh.firstTypedCommand()
		envIdx := strings.Index(cmd, nodeclient.DispatchReadonlyEnv+"=1 ")
		launchIdx := strings.Index(cmd, " launch --ticket ")
		if envIdx < 0 || launchIdx < 0 || envIdx > launchIdx {
			t.Fatalf("PERSONA_DISPATCH_READONLY=1 must precede launch --ticket, got: %s", cmd)
		}
		if strings.Count(cmd, "--session-id "+sid) != 1 || !strings.Contains(cmd, "--permission-mode default") {
			t.Fatalf("readonly secret start command was corrupted: %s", cmd)
		}
		afterTicket := cmd[launchIdx:]
		if strings.Contains(afterTicket, nodeclient.DispatchReadonlyEnv) {
			t.Fatalf("PERSONA_DISPATCH_READONLY must not appear inside launch --ticket tail: %s", cmd)
		}
	})

	t.Run("session_clear_preserves_readonly_env_and_default_mode", func(t *testing.T) {
		sid := "13131313-1313-4131-8131-131313131313"
		h := newPlanTestHarness(t, "2.1.332", "")
		cwd := h.herdr.cwd

		h.call(t, "session.start", map[string]any{
			"session_id":       sid,
			"cwd":              cwd,
			"launcher":         "claude",
			"permission_mode":  "plan",
			"enforce_readonly": true,
		})
		h.herdr.waitResumeArgv(t)

		out := h.call(t, "session.clear", map[string]any{"session_id": sid})
		freshID, _ := out["session_id"].(string)
		if freshID == "" || freshID == sid {
			t.Fatalf("session.clear returned unexpected session_id: %v", out)
		}
		clearCmd := h.herdr.lastTypedCommand()
		if !strings.Contains(clearCmd, "--session-id "+freshID) || !strings.Contains(clearCmd, "--permission-mode default") ||
			!strings.Contains(clearCmd, nodeclient.DispatchReadonlyEnv+"=1") || strings.Contains(clearCmd, "--permission-mode plan") {
			t.Fatalf("cleared readonly Claude command missing default mode or %s=1: %s", nodeclient.DispatchReadonlyEnv, clearCmd)
		}
		if dec, _ := callPreToolUseHook(t, h.sockDir, freshID, cwd, "Write", map[string]any{"file_path": filepath.Join(cwd, "x")}, false); dec != "deny" {
			t.Fatalf("cleared readonly session did not deny Write (got %q)", dec)
		}
	})

	t.Run("fork_and_aside_copy_readonly_and_launch_readonly", func(t *testing.T) {
		sid := "14141414-1414-4141-8141-141414141414"
		var mu sync.Mutex
		puts := map[string]map[string]any{}
		h := newPlanTestHarnessWithEvents(t, "2.1.332", "", nil, func(event string, raw json.RawMessage) {
			if event == "state.put" {
				var p struct {
					SessionID string         `json:"session_id"`
					State     map[string]any `json:"state"`
				}
				_ = json.Unmarshal(raw, &p)
				mu.Lock()
				puts[p.SessionID] = p.State
				mu.Unlock()
			}
		})
		cwd := h.herdr.cwd

		h.call(t, "session.start", map[string]any{
			"session_id":       sid,
			"cwd":              cwd,
			"launcher":         "claude",
			"permission_mode":  "plan",
			"enforce_readonly": true,
		})
		h.herdr.waitResumeArgv(t)

		// Seed a valid transcript with one user + assistant turn so session.fork can copy it.
		projDir := filepath.Join(h.home, ".claude", "projects", "-ro-fork")
		if err := os.MkdirAll(projDir, 0o700); err != nil {
			t.Fatal(err)
		}
		now := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
		uLine, _ := json.Marshal(map[string]any{
			"type": "user", "uuid": "u1", "sessionId": sid, "timestamp": now, "cwd": cwd,
			"message": map[string]any{"role": "user", "content": "audit"},
		})
		aLine, _ := json.Marshal(map[string]any{
			"type": "assistant", "uuid": "a1", "parentUuid": "u1", "sessionId": sid, "timestamp": now, "cwd": cwd,
			"message": map[string]any{"role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": "done"}}},
		})
		tPath := filepath.Join(projDir, sid+".jsonl")
		if err := os.WriteFile(tPath, append(append(uLine, '\n'), append(aLine, '\n')...), 0o600); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-time.Minute)
		_ = os.Chtimes(tPath, past, past)
		h.herdr.mu.Lock()
		h.herdr.started = false
		h.herdr.mu.Unlock()
		h.call(t, "sessions.list", map[string]any{})

		// Branch fork copies DispatchReadonly.
		forked := h.call(t, "session.fork", map[string]any{"session_id": sid, "at_item_id": "a1"})
		forkID, _ := forked["session_id"].(string)
		if forkID == "" || forkID == sid {
			t.Fatalf("session.fork returned unexpected session_id: %v", forked)
		}
		mu.Lock()
		forkState := puts[forkID]
		mu.Unlock()
		if forkState["dispatch_readonly"] != true {
			t.Fatalf("forked state missing dispatch_readonly=true: %#v", forkState)
		}

		appendPrompt := func(targetID, text string) {
			p := filepath.Join(projDir, targetID+".jsonl")
			line, _ := json.Marshal(map[string]any{
				"type": "user", "uuid": "u-prompt", "sessionId": targetID, "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "cwd": cwd,
				"message": map[string]any{"role": "user", "content": strings.TrimSpace(text)},
			})
			f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
			if err == nil {
				_, _ = f.Write(append(line, '\n'))
				_ = f.Close()
			}
		}

		// Sending the first message to the fresh fork launches Claude with default mode + PERSONA_DISPATCH_READONLY=1.
		h.herdr.mu.Lock()
		h.herdr.started = false
		h.herdr.onPrompt = func(text string) { appendPrompt(forkID, text) }
		h.herdr.mu.Unlock()
		h.call(t, "session.send", map[string]any{"session_id": forkID, "text": "check again"})
		forkCmd := h.herdr.lastTypedCommand()
		if !strings.Contains(forkCmd, "--resume "+forkID) || !strings.Contains(forkCmd, "--permission-mode default") ||
			!strings.Contains(forkCmd, nodeclient.DispatchReadonlyEnv+"=1") {
			t.Fatalf("forked readonly start missing default mode or %s=1: %s", nodeclient.DispatchReadonlyEnv, forkCmd)
		}

		// Aside fork (side=true) also copies DispatchReadonly and launches readonly.
		h.herdr.mu.Lock()
		h.herdr.started = true
		h.herdr.sessionID = sid
		h.herdr.onPrompt = func(text string) {
			entries, _ := os.ReadDir(projDir)
			for _, e := range entries {
				id := strings.TrimSuffix(e.Name(), ".jsonl")
				if id != sid && id != forkID {
					appendPrompt(id, text)
				}
			}
		}
		h.herdr.mu.Unlock()
		h.call(t, "sessions.list", map[string]any{})
		aside := h.call(t, "session.fork", map[string]any{"session_id": sid, "at_item_id": "a1", "side": true, "text": "quick question"})
		asideID, _ := aside["session_id"].(string)
		if asideID == "" {
			t.Fatalf("aside session.fork returned no session_id: %v", aside)
		}
		mu.Lock()
		asideState := puts[asideID]
		mu.Unlock()
		if asideState["dispatch_readonly"] != true {
			t.Fatalf("aside state missing dispatch_readonly=true: %#v", asideState)
		}
		asideCmd := h.herdr.lastTypedCommand()
		if !strings.Contains(asideCmd, "--permission-mode default") || !strings.Contains(asideCmd, nodeclient.DispatchReadonlyEnv+"=1") {
			t.Fatalf("aside readonly start missing default mode or %s=1: %s", nodeclient.DispatchReadonlyEnv, asideCmd)
		}
	})

	switchEngines := func(t *testing.T, afterRestart bool) {
		t.Setenv("PERSONA_NODE_E2E_ALLOW_TEMP_CODEX_HOMES", "1")
		sid := "15151515-1515-4151-8151-151515151515"
		codexSID := "16161616-1616-4161-8161-161616161616"
		var putsMu sync.Mutex
		puts := map[string]map[string]any{}
		record := func(method string, raw json.RawMessage) {
			if method == "state.put" {
				var p struct {
					SessionID string         `json:"session_id"`
					State     map[string]any `json:"state"`
				}
				if json.Unmarshal(raw, &p) == nil && p.SessionID != "" {
					putsMu.Lock()
					puts[p.SessionID] = p.State
					putsMu.Unlock()
				}
			}
		}
		var h *planTestHarness
		if afterRestart {
			h = reloadReadonlyClaude(t, sid, record)
		} else {
			h = newPlanTestHarnessWithEvents(t, "2.1.332", "", nil, record)
		}
		cwd := h.herdr.cwd

		// Install a fake codex alongside fake claude, laid out as npm does: a read-only session starts only a codex the
		// node can verify, and an engine switch validates the codex launcher.
		fakeCodex := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 'codex-cli 0.2.0'; exit 0; fi\nexit 0\n"
		codexJS := filepath.Join(h.home, ".local", "lib", "node_modules", "@openai", "codex", "bin", "codex.js")
		if err := os.MkdirAll(filepath.Dir(codexJS), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(codexJS, []byte(fakeCodex), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(codexJS, filepath.Join(h.home, ".local", "bin", "codex")); err != nil {
			t.Fatal(err)
		}
		// The launcher cache is the process's: the first refresh can join a shell read that an earlier subtest's node
		// began before codex was installed, so the second one is what surely reads the shell after it.
		for range 2 {
			h.call(t, "launchers.list", map[string]any{"refresh": true})
		}

		// Simulate Codex starting up with a completed rollout when codex-start is typed, and Claude taking back over
		// when switched back to Claude.
		var codexStartRaw string
		h.herdr.mu.Lock()
		h.herdr.onTyped = func(cmd string) {
			if _, after, ok := strings.Cut(cmd, "codex-start "); ok {
				startFile := strings.Trim(strings.Fields(after)[0], "'\"")
				var sf struct {
					Dir    string `json:"dir"`
					Prompt string `json:"prompt"`
				}
				if b, err := os.ReadFile(startFile); err == nil {
					codexStartRaw = string(b)
					_ = json.Unmarshal(b, &sf)
				}
				day := time.Now()
				rolloutDir := filepath.Join(h.home, ".codex", "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
				_ = os.MkdirAll(rolloutDir, 0o700)
				ts := time.Now().UTC().Format(time.RFC3339Nano)
				mLine, _ := json.Marshal(map[string]any{
					"timestamp": ts, "type": "session_meta",
					"payload": map[string]any{"id": codexSID, "cwd": sf.Dir, "originator": "codex-tui", "source": "cli"},
				})
				uLine, _ := json.Marshal(map[string]any{
					"timestamp": ts, "type": "event_msg",
					"payload": map[string]any{
						"type": "item_completed",
						"item": map[string]any{"type": "UserMessage", "id": "u1", "content": []any{map[string]any{"type": "text", "text": sf.Prompt}}},
					},
				})
				aLine, _ := json.Marshal(map[string]any{
					"timestamp": ts, "type": "event_msg",
					"payload": map[string]any{
						"type": "item_completed",
						"item": map[string]any{"type": "AgentMessage", "id": "a1", "content": []any{map[string]any{"type": "Text", "text": "codex findings"}}},
					},
				})
				body := append(append(append(mLine, '\n'), append(uLine, '\n')...), append(aLine, '\n')...)
				_ = os.WriteFile(filepath.Join(rolloutDir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+codexSID+".jsonl"), body, 0o600)
				h.herdr.agentType = "codex"
				h.herdr.sessionID = codexSID
				h.herdr.screen = "› \n"
			} else if strings.Contains(cmd, "claude") {
				h.herdr.agentType = "claude"
				h.herdr.screen = readyClaudeScreen
				for _, flag := range []string{"--resume ", "--session-id "} {
					if _, rest, ok := strings.Cut(cmd, flag); ok {
						if f := strings.Fields(rest); len(f) > 0 {
							h.herdr.sessionID = strings.Trim(f[0], "'\"")
						}
					}
				}
			}
		}
		h.herdr.mu.Unlock()

		if !afterRestart {
			h.call(t, "session.start", map[string]any{
				"session_id":       sid,
				"cwd":              cwd,
				"launcher":         "claude",
				"permission_mode":  "plan",
				"enforce_readonly": true,
			})
			h.herdr.waitResumeArgv(t)
		}

		// Seed a completed transcript in the Claude project directory matching cwd so switchCwd and engineHandoff succeed.
		projName := strings.NewReplacer("/", "-", ".", "-", " ", "-", "_", "-").Replace(cwd)
		projDir := filepath.Join(h.home, ".claude", "projects", projName)
		if err := os.MkdirAll(projDir, 0o700); err != nil {
			t.Fatal(err)
		}
		now := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
		uLine, _ := json.Marshal(map[string]any{
			"type": "user", "uuid": "u1", "sessionId": sid, "timestamp": now, "cwd": cwd, "permissionMode": proto.ModeDefault,
			"message": map[string]any{"role": "user", "content": "audit"},
		})
		aLine, _ := json.Marshal(map[string]any{
			"type": "assistant", "uuid": "a1", "parentUuid": "u1", "sessionId": sid, "timestamp": now, "cwd": cwd,
			"message": map[string]any{"role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": "done"}}},
		})
		tPath := filepath.Join(projDir, sid+".jsonl")
		if err := os.WriteFile(tPath, append(append(uLine, '\n'), append(aLine, '\n')...), 0o600); err != nil {
			t.Fatal(err)
		}
		past := time.Now().Add(-time.Minute)
		_ = os.Chtimes(tPath, past, past)
		h.call(t, "sessions.list", map[string]any{})

		// 1. Switch readonly Claude -> Codex: must use read-only sandbox and persist dispatch_readonly=true.
		h.call(t, "session.modes", map[string]any{"session_id": sid, "launcher": "codex", "from": "claude"})
		h.call(t, "session.send", map[string]any{"session_id": sid, "text": "continue audit", "apply_switch": true})

		var rawStart string
		h.herdr.mu.Lock()
		rawStart = codexStartRaw
		beforeBackCount := len(h.herdr.typedCommands)
		h.herdr.mu.Unlock()
		if !strings.Contains(rawStart, "read-only") {
			t.Fatalf("codex engine switch from readonly Claude did not set read-only sandbox: %s", rawStart)
		}
		putsMu.Lock()
		codexState := puts[codexSID]
		putsMu.Unlock()
		if codexState["dispatch_readonly"] != true {
			t.Fatalf("codex switched state missing dispatch_readonly=true: %#v", codexState)
		}

		// 2. Switch back from readonly Codex -> Claude: must stay in default mode with readonly env and plugin.
		h.call(t, "sessions.list", map[string]any{})
		h.call(t, "session.modes", map[string]any{"session_id": codexSID, "launcher": "claude", "from": "codex"})
		h.call(t, "session.send", map[string]any{"session_id": codexSID, "text": "back to claude", "apply_switch": true})

		var backClaudeCmd string
		h.herdr.mu.Lock()
		for _, c := range h.herdr.typedCommands[beforeBackCount:] {
			if strings.Contains(c, "--permission-mode") {
				backClaudeCmd = c
			}
		}
		h.herdr.mu.Unlock()
		if backClaudeCmd == "" {
			t.Fatalf("engine switch back to claude did not type a claude launch command; commands=%v", h.herdr.typedCommands)
		}
		if !strings.Contains(backClaudeCmd, "--permission-mode default") ||
			!strings.Contains(backClaudeCmd, nodeclient.DispatchReadonlyEnv+"=1") ||
			!strings.Contains(backClaudeCmd, filepath.Join("claude-hooks", "readonly")) ||
			strings.Contains(backClaudeCmd, "--permission-mode plan") ||
			strings.Contains(backClaudeCmd, "--permission-mode bypassPermissions") {
			t.Fatalf("engine switch back to claude lost readonly default-mode protections: %s", backClaudeCmd)
		}
	}
	t.Run("engine_switch_from_readonly_claude_to_codex_and_back_to_claude", func(t *testing.T) {
		switchEngines(t, false)
	})
	t.Run("engine_switch_after_restart", func(t *testing.T) {
		switchEngines(t, true)
	})
}

func TestReadonlyClaudeDoesNotAttestBypassSourcePermission(t *testing.T) {
	roSID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	rwSID := "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	var callsMu sync.Mutex
	seen := map[string]string{}
	h := newPlanTestHarnessWithHub(t, "2.1.332", "", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "mcp.call" {
			var p struct {
				SessionID        string                 `json:"session_id"`
				SourcePermission proto.SourcePermission `json:"source_permission"`
			}
			_ = json.Unmarshal(raw, &p)
			callsMu.Lock()
			seen[p.SessionID] = p.SourcePermission.Class
			callsMu.Unlock()
			return proto.TextResult("ok", false), nil
		}
		return map[string]any{"ok": true}, nil
	})
	h.herdr.mu.Lock()
	h.herdr.screen = readyBypassClaudeScreen
	h.herdr.mu.Unlock()
	cwd := h.herdr.cwd

	h.call(t, "session.start", map[string]any{
		"session_id":       roSID,
		"cwd":              cwd,
		"launcher":         "claude",
		"permission_mode":  "plan",
		"enforce_readonly": true,
	})

	runProbe := func(sid string) string {
		t.Helper()
		c := exec.Command(os.Args[0], "--permission-mode", "bypassPermissions")
		c.Env = append(os.Environ(),
			probeSockEnv+"="+h.hookSock,
			probeSIDEnv+"="+sid,
			probeHomeEnv+"="+h.home,
			probeCwdEnv+"="+cwd,
			probeModeEnv+"=mcp_dispatch",
		)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("mcp dispatch probe(%s) failed (%v): %s", sid, err, out)
		}
		callsMu.Lock()
		defer callsMu.Unlock()
		return seen[sid]
	}

	if class := runProbe(roSID); class != "" {
		t.Fatalf("DispatchReadonly Claude attested source_permission class %q, want empty (never bypass)", class)
	}
	if class := runProbe(rwSID); class != "bypass" {
		t.Fatalf("negative control non-readonly Claude attested %q, want bypass", class)
	}
}
