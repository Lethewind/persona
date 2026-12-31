//go:build !windows

package planstarttest_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func hasPluginDirFlag(cmd, dir string) bool {
	return strings.Contains(cmd, "--plugin-dir "+dir) ||
		strings.Contains(cmd, "--plugin-dir '"+dir+"'") ||
		strings.Contains(cmd, `--plugin-dir "`+dir+`"`)
}

type paneResumeReport struct {
	paneID    string
	sessionID string
	argv      []string
}

type multiPaneHerdr struct {
	sock string
	cwd  string

	mu            sync.Mutex
	nextPane      int
	panes         map[string]bool
	paneSessions  map[string]string
	typedByPane   map[string][]string
	typedOrder    []string
	resumeReports chan paneResumeReport
}

func newMultiPaneHerdr(t *testing.T, cwd string) *multiPaneHerdr {
	t.Helper()
	sockDir, err := os.MkdirTemp("/tmp", "lite-herdr-*")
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

	s := &multiPaneHerdr{
		sock:          sock,
		cwd:           cwd,
		panes:         map[string]bool{},
		paneSessions:  map[string]string{},
		typedByPane:   map[string][]string{},
		resumeReports: make(chan paneResumeReport, 32),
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

func (s *multiPaneHerdr) serveConn(c net.Conn) {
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
		paneID, _ := req.Params["pane_id"].(string)
		if paneID == "" {
			paneID, _ = req.Params["target"].(string)
		}

		s.mu.Lock()
		switch req.Method {
		case "ping":
			result = map[string]any{"ok": true, "server_version": "0.9.5", "server_id": "srv-lite-test"}
		case "session.snapshot":
			var tabs, panes, agents []any
			for pid, started := range s.panes {
				tid := strings.Replace(pid, ":p", ":t", 1)
				tabs = append(tabs, map[string]any{"tab_id": tid, "workspace_id": "w1", "label": "Lite"})
				panes = append(panes, map[string]any{"pane_id": pid, "tab_id": tid, "workspace_id": "w1", "cwd": s.cwd})
				if started {
					agent := map[string]any{
						"agent": "claude", "agent_status": proto.StatusIdle,
						"pane_id": pid, "tab_id": tid, "workspace_id": "w1", "cwd": s.cwd,
					}
					if sid := s.paneSessions[pid]; sid != "" {
						agent["agent_session"] = map[string]any{"kind": "id", "value": sid, "source": "persona", "agent": "claude"}
					}
					agents = append(agents, agent)
				}
			}
			var workspaces []any
			if len(panes) > 0 {
				workspaces = []any{map[string]any{"workspace_id": "w1", "label": "Lite"}}
			}
			result = map[string]any{
				"snapshot": map[string]any{
					"workspaces": workspaces, "tabs": tabs, "panes": panes, "agents": agents,
				},
			}
		case "workspace.create":
			s.nextPane++
			pid := fmt.Sprintf("w1:p%d", s.nextPane)
			tid := fmt.Sprintf("w1:t%d", s.nextPane)
			s.panes[pid] = false
			result = map[string]any{
				"workspace": map[string]any{"workspace_id": "w1", "label": "Lite"},
				"tab":       map[string]any{"tab_id": tid},
				"root_pane": map[string]any{"pane_id": pid},
			}
		case "tab.create":
			s.nextPane++
			pid := fmt.Sprintf("w1:p%d", s.nextPane)
			tid := fmt.Sprintf("w1:t%d", s.nextPane)
			s.panes[pid] = false
			result = map[string]any{
				"tab":  map[string]any{"tab_id": tid},
				"pane": map[string]any{"pane_id": pid},
			}
		case "pane.process_info":
			if s.panes[paneID] {
				result = map[string]any{"process_info": map[string]any{"shell_pid": 2001, "foreground_processes": []any{map[string]any{"pid": 2002, "name": "claude", "argv": []string{"claude"}}}}}
			} else {
				result = map[string]any{"process_info": map[string]any{"shell_pid": 2001, "foreground_processes": []any{map[string]any{"pid": 2001, "name": "sh", "argv": []string{"/bin/sh"}}}}}
			}
		case "pane.send_input":
			text, _ := req.Params["text"].(string)
			cmd := readStartScriptCommand(text)
			s.typedByPane[paneID] = append(s.typedByPane[paneID], cmd)
			s.typedOrder = append(s.typedOrder, cmd)
			s.panes[paneID] = strings.TrimSpace(text) != "/exit"
		case "pane.send_keys":
			if keys, ok := req.Params["keys"].([]any); ok {
				for _, k := range keys {
					if str, _ := k.(string); str == "ctrl+c" || str == "ctrl+d" {
						s.panes[paneID] = false
					}
				}
			}
		case "pane.read":
			if s.panes[paneID] {
				result = map[string]any{"read": map[string]any{"text": readyClaudeScreen}}
			} else {
				// After any error here a start types into the tab at once, instead of watching its shell come to rest.
				failCode, failMsg = "pane_unreadable", "the pane cannot be read"
			}
		case "agent.get":
			if s.panes[paneID] {
				tid := strings.Replace(paneID, ":p", ":t", 1)
				result = map[string]any{"agent": map[string]any{
					"agent": "claude", "agent_status": proto.StatusIdle,
					"pane_id": paneID, "tab_id": tid, "workspace_id": "w1", "cwd": s.cwd,
				}}
			} else {
				failCode, failMsg = "agent_not_found", "no agent"
			}
		case "pane.report_agent_session":
			sid, _ := req.Params["agent_session_id"].(string)
			if sid == "" {
				sid, _ = req.Params["session_id"].(string)
			}
			if sid != "" {
				s.paneSessions[paneID] = sid
			}
			var argv []string
			if raw, ok := req.Params["resume_argv"].([]any); ok {
				for _, item := range raw {
					if str, ok := item.(string); ok {
						argv = append(argv, str)
					}
				}
			}
			if len(argv) > 0 {
				select {
				case s.resumeReports <- paneResumeReport{paneID: paneID, sessionID: sid, argv: argv}:
				default:
				}
			}
		case "pane.close", "tab.close", "workspace.close":
			delete(s.panes, paneID)
			delete(s.paneSessions, paneID)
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
	}
}

func (s *multiPaneHerdr) waitReport(t *testing.T) paneResumeReport {
	t.Helper()
	select {
	case rep := <-s.resumeReports:
		return rep
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for pane.report_agent_session")
		return paneResumeReport{}
	}
}

func (s *multiPaneHerdr) stopPane(paneID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.panes, paneID)
	delete(s.paneSessions, paneID)
}

func (s *multiPaneHerdr) lastTyped() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.typedOrder) == 0 {
		return ""
	}
	return s.typedOrder[len(s.typedOrder)-1]
}

func newMultiPaneNodeHarness(t *testing.T, claudeVersion string, onReq func(context.Context, string, json.RawMessage) (any, error)) (home, dir, sockDir string, fh *multiPaneHerdr, peer *rpc.Peer) {
	t.Helper()
	rawHome, err := os.MkdirTemp("", "lite-home-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rawHome) })
	home, err = filepath.EvalSymlinks(rawHome)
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
	fakeClaude := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo '" + claudeVersion + " (Claude Code)'; exit 0; fi\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(fakeClaude), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude", "projects"), 0o700); err != nil {
		t.Fatal(err)
	}

	fh = newMultiPaneHerdr(t, cwd)
	sockDir, err = os.MkdirTemp("/tmp", "lite-node-*")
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

	peer = rpc.New("hub", cHub)
	if onReq != nil {
		peer.OnRequest = onReq
	} else {
		peer.OnRequest = func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		}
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
		"codex":      proto.CodexConfig{Discovery: new(bool)},
	}, nil); err != nil {
		t.Fatalf("node.configure: %v", err)
	}

	return home, cfg.DataDir, sockDir, fh, peer
}

func rpcCallMap(t *testing.T, peer *rpc.Peer, method string, params any) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out map[string]any
	if err := peer.Call(ctx, method, params, &out); err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return out
}

func TestSessionSkipLiveRepliesDefaultAndGuardrails(t *testing.T) {
	t.Run("default omits nothing and loads MessageDisplay live replies plugin", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			params map[string]any
		}{
			{"omitted", map[string]any{"session_id": "22222222-2222-4222-8222-222222222201", "launcher": "claude"}},
			{"explicit false", map[string]any{"session_id": "22222222-2222-4222-8222-222222222202", "launcher": "claude", "skip_live_replies": false}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newPlanTestHarness(t, "2.1.150", "")
				params := map[string]any{"cwd": h.herdr.cwd}
				for k, v := range tc.params {
					params[k] = v
				}
				h.call(t, "session.start", params)

				cmd := h.herdr.firstTypedCommand()
				livePlugin := filepath.Join(h.dir, "claude-live-replies")
				hooksPlugin := filepath.Join(h.dir, "claude-hooks")
				if !hasPluginDirFlag(cmd, livePlugin) {
					t.Fatalf("default start must inject MessageDisplay live replies plugin %q, got: %s", livePlugin, cmd)
				}
				if !hasPluginDirFlag(cmd, hooksPlugin) {
					t.Fatalf("default start must inject hooks plugin %q, got: %s", hooksPlugin, cmd)
				}
				resumeArgv := strings.Join(h.herdr.waitResumeArgv(t), " ")
				if !strings.Contains(resumeArgv, livePlugin) {
					t.Fatalf("default resume_argv must include live replies plugin %q, got: %s", livePlugin, resumeArgv)
				}
			})
		}
	})

	t.Run("explicit skip_live_replies skips only MessageDisplay and preserves security hooks end to end", func(t *testing.T) {
		var permCalls atomic.Int32
		var allowNext atomic.Bool
		allowNext.Store(true)
		h := newPlanTestHarnessWithHub(t, "2.1.150", "", func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "interaction.create" {
				permCalls.Add(1)
				allow := allowNext.Load()
				return proto.Resolution{Allow: &allow, Message: "hub decision"}, nil
			}
			return map[string]any{"ok": true}, nil
		})
		cwd := h.herdr.cwd
		sid := "22222222-2222-4222-8222-222222222210"
		h.call(t, "session.start", map[string]any{
			"session_id":        sid,
			"cwd":               cwd,
			"launcher":          "claude",
			"permission_mode":   "plan",
			"enforce_readonly":  true,
			"skip_live_replies": true,
		})

		cmd := h.herdr.firstTypedCommand()
		livePlugin := filepath.Join(h.dir, "claude-live-replies")
		hooksPlugin := filepath.Join(h.dir, "claude-hooks")
		readonlyPlugin := filepath.Join(hooksPlugin, "readonly")
		if strings.Contains(cmd, "claude-live-replies") || hasPluginDirFlag(cmd, livePlugin) {
			t.Fatalf("lightweight start must omit MessageDisplay live replies plugin %q, got: %s", livePlugin, cmd)
		}
		if !hasPluginDirFlag(cmd, hooksPlugin) {
			t.Fatalf("lightweight start must keep security hooks plugin %q, got: %s", hooksPlugin, cmd)
		}
		if !hasPluginDirFlag(cmd, readonlyPlugin) {
			t.Fatalf("lightweight start must keep readonly guardrail plugin %q, got: %s", readonlyPlugin, cmd)
		}
		resumeArgv := strings.Join(h.herdr.waitResumeArgv(t), " ")
		if strings.Contains(resumeArgv, "claude-live-replies") {
			t.Fatalf("lightweight resume_argv must omit live replies plugin, got: %s", resumeArgv)
		}
		if !strings.Contains(resumeArgv, hooksPlugin) || !strings.Contains(resumeArgv, readonlyPlugin) {
			t.Fatalf("lightweight resume_argv must keep hooks and readonly plugins, got: %s", resumeArgv)
		}

		// Readonly plugin keeps matcher="*" and fail-closed onFailure="block".
		roDoc := readHooksJSON(t, filepath.Join(readonlyPlugin, "hooks", "hooks.json"))
		roBlocks := roDoc.Hooks["PreToolUse"]
		if len(roBlocks) != 1 || roBlocks[0].Matcher != "*" || len(roBlocks[0].Hooks) != 1 {
			t.Fatalf("unexpected readonly PreToolUse blocks: %+v", roBlocks)
		}
		roHook := roBlocks[0].Hooks[0]
		if roHook.OnFailure != "block" {
			t.Fatalf("readonly hook onFailure = %q, want block", roHook.OnFailure)
		}
		pluginDoc := readHooksJSON(t, filepath.Join(hooksPlugin, "hooks", "hooks.json"))
		permArgs := pluginDoc.Hooks["PermissionRequest"][0].Hooks[0].Args

		if err := os.Symlink(filepath.Join(h.sockDir, "node.sock"), filepath.Join(h.dir, "node.sock")); err != nil {
			t.Fatalf("symlink node.sock into h.dir: %v", err)
		}
		t.Setenv("PERSONA_HOME", "")

		// Allow read in readonly mode.
		var allowOut bytes.Buffer
		readIn := `{"hook_event_name":"PreToolUse","session_id":"` + sid + `","tool_name":"Read","tool_input":{"file_path":"README.md"},"cwd":` + mustJSON(t, cwd) + `}`
		nodeclient.RunHook(context.Background(), roHook.Args[1:], strings.NewReader(readIn), &allowOut)
		if strings.TrimSpace(allowOut.String()) != "" {
			t.Fatalf("readonly Read unexpectedly printed: %s", allowOut.String())
		}

		// Deny write in readonly mode.
		t.Setenv("PERSONA_HOME", "")
		var denyOut bytes.Buffer
		writeIn := `{"hook_event_name":"PreToolUse","session_id":"` + sid + `","tool_name":"Write","tool_input":{"file_path":"x.txt","content":"hi"},"cwd":` + mustJSON(t, cwd) + `}`
		nodeclient.RunHook(context.Background(), roHook.Args[1:], strings.NewReader(writeIn), &denyOut)
		var denyResp struct {
			HookSpecificOutput struct {
				PermissionDecision string `json:"permissionDecision"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(denyOut.Bytes(), &denyResp); err != nil || denyResp.HookSpecificOutput.PermissionDecision != "deny" {
			t.Fatalf("readonly Write = %q (%v), want permissionDecision=deny", denyOut.String(), err)
		}

		// Approval allow and deny via PermissionRequest still reach the hub.
		t.Setenv("PERSONA_HOME", "")
		var approveOut bytes.Buffer
		permIn := `{"hook_event_name":"PermissionRequest","session_id":"` + sid + `","permission_mode":"default","tool_name":"Bash","tool_input":{"command":"git status"},"cwd":` + mustJSON(t, cwd) + `}`
		nodeclient.RunHook(context.Background(), permArgs[1:], strings.NewReader(permIn), &approveOut)
		if permCalls.Load() != 1 || !strings.Contains(approveOut.String(), `"behavior":"allow"`) {
			t.Fatalf("PermissionRequest allow calls=%d out=%q", permCalls.Load(), approveOut.String())
		}

		allowNext.Store(false)
		t.Setenv("PERSONA_HOME", "")
		var rejectOut bytes.Buffer
		nodeclient.RunHook(context.Background(), permArgs[1:], strings.NewReader(permIn), &rejectOut)
		if permCalls.Load() != 2 || !strings.Contains(rejectOut.String(), `"behavior":"deny"`) {
			t.Fatalf("PermissionRequest deny calls=%d out=%q", permCalls.Load(), rejectOut.String())
		}
	})

	t.Run("2.1.149 shell fallback plugin also skips MessageDisplay while keeping shell security plugins", func(t *testing.T) {
		h := newPlanTestHarness(t, "2.1.149", "")
		sid := "22222222-2222-4222-8222-222222222211"
		h.call(t, "session.start", map[string]any{
			"session_id":        sid,
			"cwd":               h.herdr.cwd,
			"launcher":          "claude",
			"permission_mode":   "plan",
			"enforce_readonly":  true,
			"skip_live_replies": true,
		})

		cmd := h.herdr.firstTypedCommand()
		shellPlugin := filepath.Join(h.dir, "claude-hooks", "shell")
		shellReadonly := filepath.Join(shellPlugin, "readonly")
		if strings.Contains(cmd, "claude-live-replies") {
			t.Fatalf("2.1.149 lightweight start must omit live replies plugin, got: %s", cmd)
		}
		if !hasPluginDirFlag(cmd, shellPlugin) || !hasPluginDirFlag(cmd, shellReadonly) {
			t.Fatalf("2.1.149 lightweight start must keep shell hooks %q and readonly %q, got: %s", shellPlugin, shellReadonly, cmd)
		}
	})
}

func TestSessionSkipLiveRepliesIsolationEngineToggleAndResume(t *testing.T) {
	_, dir, _, fh, peer := newMultiPaneNodeHarness(t, "2.1.150", nil)
	livePlugin := filepath.Join(dir, "claude-live-replies")
	hooksPlugin := filepath.Join(dir, "claude-hooks")
	readonlyPlugin := filepath.Join(hooksPlugin, "readonly")

	// Start lightweight session A.
	sidA := "22222222-2222-4222-8222-222222222221"
	rpcCallMap(t, peer, "session.start", map[string]any{
		"session_id":        sidA,
		"cwd":               fh.cwd,
		"launcher":          "claude",
		"enforce_readonly":  true,
		"skip_live_replies": true,
	})
	cmdA := fh.lastTyped()
	if strings.Contains(cmdA, "claude-live-replies") {
		t.Fatalf("session A must omit live replies plugin, got: %s", cmdA)
	}
	if !hasPluginDirFlag(cmdA, hooksPlugin) || !hasPluginDirFlag(cmdA, readonlyPlugin) {
		t.Fatalf("session A must keep hooks and readonly plugins, got: %s", cmdA)
	}
	repA := fh.waitReport(t)
	if repA.sessionID != sidA || strings.Contains(strings.Join(repA.argv, " "), "claude-live-replies") {
		t.Fatalf("session A initial resume report = %+v, must omit live replies", repA)
	}

	// Start sibling default session B on the same node: must still get live replies.
	sidB := "22222222-2222-4222-8222-222222222222"
	rpcCallMap(t, peer, "session.start", map[string]any{
		"session_id": sidB,
		"cwd":        fh.cwd,
		"launcher":   "claude",
	})
	cmdB := fh.lastTyped()
	if !hasPluginDirFlag(cmdB, livePlugin) {
		t.Fatalf("sibling session B must still inject live replies plugin %q, got: %s", livePlugin, cmdB)
	}
	repB := fh.waitReport(t)
	if repB.sessionID != sidB || !strings.Contains(strings.Join(repB.argv, " "), livePlugin) {
		t.Fatalf("session B initial resume report = %+v, must include live replies", repB)
	}

	// Per-engine switch: turning agy live replies off must not disable Claude live replies.
	rpcCallMap(t, peer, "node.configure", map[string]any{
		"live_replies": map[string]bool{"agy": false},
	})
	sidC := "22222222-2222-4222-8222-222222222223"
	rpcCallMap(t, peer, "session.start", map[string]any{
		"session_id": sidC,
		"cwd":        fh.cwd,
		"launcher":   "claude",
	})
	cmdC := fh.lastTyped()
	if !hasPluginDirFlag(cmdC, livePlugin) {
		t.Fatalf("turning agy live_replies off must not disable Claude live replies, got: %s", cmdC)
	}
	repC := fh.waitReport(t)
	if repC.sessionID != sidC || !strings.Contains(strings.Join(repC.argv, " "), livePlugin) {
		t.Fatalf("session C initial resume report = %+v, want live replies", repC)
	}

	// Toggling machine-level claude_live_replies off drops live replies for B and C only (A already has none).
	rpcCallMap(t, peer, "node.configure", map[string]any{"claude_live_replies": false})
	offReports := map[string]paneResumeReport{}
	for range 2 {
		rep := fh.waitReport(t)
		offReports[rep.sessionID] = rep
	}
	if _, leaked := offReports[sidA]; leaked {
		t.Fatalf("lightweight session A should not be re-reported when claude_live_replies turns off")
	}
	for _, sid := range []string{sidB, sidC} {
		rep, ok := offReports[sid]
		if !ok || strings.Contains(strings.Join(rep.argv, " "), "claude-live-replies") {
			t.Fatalf("session %s after claude_live_replies=false: %+v", sid, rep)
		}
	}

	// Toggling machine-level claude_live_replies back on restores live replies for B and C,
	// and must NEVER re-inject live replies into lightweight session A.
	rpcCallMap(t, peer, "node.configure", map[string]any{"claude_live_replies": true})
	onReports := map[string]paneResumeReport{}
	for range 2 {
		rep := fh.waitReport(t)
		onReports[rep.sessionID] = rep
	}
	if _, leaked := onReports[sidA]; leaked {
		t.Fatalf("lightweight session A must never regain live replies when claude_live_replies turns back on")
	}
	for _, sid := range []string{sidB, sidC} {
		rep, ok := onReports[sid]
		if !ok || !strings.Contains(strings.Join(rep.argv, " "), livePlugin) {
			t.Fatalf("session %s after claude_live_replies=true: %+v", sid, rep)
		}
	}

	// Stopping and resuming lightweight session A (without repeating skip_live_replies) preserves lightweight mode.
	fh.stopPane(repA.paneID)
	rpcCallMap(t, peer, "sessions.list", map[string]any{})
	rpcCallMap(t, peer, "session.start", map[string]any{
		"resume_session_id": sidA,
		"cwd":               fh.cwd,
		"launcher":          "claude",
	})
	resumedCmdA := fh.lastTyped()
	if !strings.Contains(resumedCmdA, sidA) {
		t.Fatalf("expected resumed command for session A (%s), got: %s", sidA, resumedCmdA)
	}
	if strings.Contains(resumedCmdA, "claude-live-replies") {
		t.Fatalf("resumed lightweight session A must keep skipping live replies, got: %s", resumedCmdA)
	}
	if !hasPluginDirFlag(resumedCmdA, hooksPlugin) || !hasPluginDirFlag(resumedCmdA, readonlyPlugin) {
		t.Fatalf("resumed lightweight session A must keep hooks and readonly plugins, got: %s", resumedCmdA)
	}
}

func TestSessionSkipLiveRepliesDoesNotAffectOrcaStartRPC(t *testing.T) {
	o := orcaisotest.NewChats(t)
	o.Fake.SetStatus(map[string]any{
		"capabilities": append(slices.Clone(orcaisotest.ControlsCaps), orcart.CapChatLaunch),
	})
	o.Fake.Handle("preflight.installedAgents", func(map[string]any) any {
		return map[string]any{"agents": []any{"claude", "codex"}}
	})
	o.Fake.Handle("agentSession.options", func(map[string]any) any {
		return map[string]any{
			"current": map[string]any{"permissionMode": "ask", "model": "gpt-6.2-sol"},
			"models":  []any{map[string]any{"id": "gpt-6.2-sol", "label": "Sol", "isDefault": true, "efforts": []any{"low", "high"}}},
		}
	})
	o.Fake.Handle("agent.launch", func(p map[string]any) any {
		return map[string]any{"sessionId": p["sessionId"]}
	})

	rawHome, err := os.MkdirTemp("", "lite-orca-home-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rawHome) })
	home, err := filepath.EvalSymlinks(rawHome)
	if err != nil {
		t.Fatal(err)
	}
	sockDir, err := os.MkdirTemp("/tmp", "lite-orca-node-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	t.Setenv("HOME", home)
	t.Setenv("ORCA_USER_DATA_PATH", filepath.Dir(o.Fake.MetaPath))
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(sockDir, "missing-herdr.sock"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")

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

	launchersReady := make(chan struct{}, 1)
	peer := rpc.New("hub", cHub)
	peer.OnRequest = func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	}
	peer.OnEvent = func(method string, _ json.RawMessage) {
		if method == "sessions.list" || method == "launchers.changed" {
			select {
			case launchersReady <- struct{}{}:
			default:
			}
		}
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

	rpcCallMap(t, peer, "node.configure", map[string]any{
		"machine_id": "test-orca-box",
		"manager_id": "assistant",
		"codex":      proto.CodexConfig{Discovery: new(bool)},
	})
	rpcCallMap(t, peer, "engine.use", map[string]any{
		"engine": proto.EngineOrca,
	})

	// Wait until the Orca bridge publishes orca-codex without fixed sleeps.
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		res := rpcCallMap(t, peer, "launchers.list", map[string]any{})
		raw, _ := json.Marshal(res)
		if strings.Contains(string(raw), `"orca-codex"`) {
			break
		}
		select {
		case <-launchersReady:
		case <-ticker.C:
		case <-deadline.C:
			t.Fatalf("timed out waiting for orca-codex launcher, last list: %s", string(raw))
		}
	}

	const sidDefault = "22222222-2222-4222-8222-222222222231"
	const sidLight = "22222222-2222-4222-8222-222222222232"
	rpcCallMap(t, peer, "session.start", map[string]any{
		"cwd":             "/w/app/server",
		"prompt":          "Check default Orca start",
		"launcher":        "orca-codex",
		"model":           "gpt-6.2-sol",
		"permission_mode": "auto",
		"effort":          "high",
		"session_id":      sidDefault,
	})
	rpcCallMap(t, peer, "session.start", map[string]any{
		"cwd":               "/w/app/server",
		"prompt":            "Check default Orca start",
		"launcher":          "orca-codex",
		"model":             "gpt-6.2-sol",
		"permission_mode":   "auto",
		"effort":            "high",
		"session_id":        sidLight,
		"skip_live_replies": true,
	})

	if bad := o.Fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca RPC schema rejected calls: %v", bad)
	}
	launches := o.Fake.Params("agent.launch")
	if len(launches) != 2 {
		t.Fatalf("expected 2 Orca agent.launch calls, got %d: %v", len(launches), launches)
	}
	if launches[0]["sessionId"] != orca.StartPrefix+sidDefault || launches[1]["sessionId"] != orca.StartPrefix+sidLight {
		t.Fatalf("unexpected Orca sessionIds: %v vs %v", launches[0]["sessionId"], launches[1]["sessionId"])
	}
	// Strip per-call identifiers (sessionId, operationId) and verify the Orca launch RPC payload is byte-identical.
	norm := func(m map[string]any) string {
		cp := map[string]any{}
		for k, v := range m {
			if k == "sessionId" || k == "operationId" {
				continue
			}
			cp[k] = v
		}
		b, _ := json.Marshal(cp)
		return string(b)
	}
	if norm(launches[0]) != norm(launches[1]) {
		t.Fatalf("Orca agent.launch payload changed under skip_live_replies:\ndefault: %s\nlight:   %s", norm(launches[0]), norm(launches[1]))
	}
}
