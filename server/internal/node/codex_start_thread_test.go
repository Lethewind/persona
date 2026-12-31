//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func testCodexControlSocket(t *testing.T) (home, socket string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Unix control socket fixture")
	}
	// Keep the Unix socket address under sockaddr_un's platform limit.
	home, err := os.MkdirTemp("/tmp", "cxs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	dir := filepath.Join(home, "app-server-control")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return home, filepath.Join(dir, "app-server-control.sock")
}

func codexStartSettingsFixture(t *testing.T) (*Node, *fakeHerdr, string, *remoteFixture, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Unix control socket fixture")
	}
	n, f, _, _ := codexStartHerdr(t, 0)
	home, err := os.MkdirTemp("/tmp", "cxs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	n.home = home
	cwd := mkdir(t, filepath.Join(home, "proj"))
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	t.Setenv("CODEX_HOME", n.codexHome())
	codexOnPath(t, home)
	n.codices = newCodexRegistry()
	n.configureCodex(proto.CodexConfig{})
	socket := filepath.Join(mkdir(t, filepath.Join(n.codexHome(), "app-server-control")), "app-server-control.sock")
	listener := listenCodexControlSocket(t, socket)
	rf := &remoteFixture{home: n.codexHome(), threadModel: "example", threadEffort: "low"}
	rf.models = map[string]any{"data": []any{map[string]any{
		"model": "example", "supportedReasoningEfforts": []any{map[string]any{"reasoningEffort": "low"}},
	}}}
	rf.response = func(method string, p map[string]any) (any, bool) {
		if method != "thread/start" {
			return nil, false
		}
		sandbox := map[any]string{"read-only": "readOnly", "danger-full-access": "dangerFullAccess"}[p["sandbox"]]
		return map[string]any{"thread": map[string]any{"id": remoteRaw}, "model": "example", "reasoningEffort": "low",
			"sandbox": map[string]string{"type": sandbox}, "approvalPolicy": "never", "serviceTier": p["serviceTier"]}, true
	}
	server := &http.Server{Handler: http.HandlerFunc(rf.serve)}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	endpoint := "unix://" + filepath.Join(canonicalCodexHome(n.codexHome(), n.home), "app-server-control", "app-server-control.sock")
	connectFixtureEndpoint(t, n, n.codexHome(), "local", endpoint)
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
			f.setScreen("w1:p2", cxReady)
		}
	})
	f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", remoteRaw, proto.StatusDone, "w1:p2", "w1:t2", "w1", cwd, "")}, nil))
	return n, f, cwd, rf, endpoint
}

func TestCodexStartSettingsWithoutEffortOnSharedDaemon(t *testing.T) {
	for _, tc := range []struct {
		name, key, value string
		flags            []string
		execution        modelExecution
	}{
		{name: "execution model", key: "model", value: "example", execution: modelExecution{Model: "example"}},
		{name: "service tier only", key: "serviceTier", value: "priority", execution: modelExecution{ServiceTier: "priority"}},
		{name: "model flag", key: "model", value: "example", flags: []string{"-m", "example"}},
		{name: "sandbox", key: "sandbox", value: "read-only", flags: []string{"-s", "read-only"}},
		{name: "approval policy", key: "approvalPolicy", value: "never", flags: []string{"-a", "never"}},
		{name: "bypass", key: "sandbox", value: "danger-full-access", flags: []string{"--yolo"}},
		{name: "shared model with prompt fallback", key: "model", value: "example", execution: modelExecution{Model: "example", TaskInstructions: "Keep scope."}},
		{name: "matching instructions", key: "developerInstructions", value: "Keep the task's scope.\nUse one closeout.", flags: []string{"-c", codexTaskConfig("Keep the task's scope.\nUse one closeout.")}, execution: modelExecution{TaskInstructions: "Keep the task's scope.\nUse one closeout."}},
		{name: "JSON instructions", key: "developerInstructions", value: "Keep scope.\nUse one closeout.", flags: []string{"-c", `developer_instructions="Keep scope.\nUse one closeout."`}},
		{name: "literal instructions", key: "developerInstructions", value: "Keep scope.", flags: []string{"-c", "developer_instructions='Keep scope.'"}},
		{name: "long config flag", key: "developerInstructions", value: "Keep scope.", flags: []string{"--config", "developer_instructions='Keep scope.'"}},
		{name: "launcher instructions with prompt fallback", key: "developerInstructions", value: "Launcher policy.", flags: []string{"-c", `developer_instructions="Launcher policy."`}, execution: modelExecution{TaskInstructions: "Keep scope."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _, cwd, rf, endpoint := codexStartSettingsFixture(t)
			e := tc.execution
			e.CodexEffortFallback = proto.CodexFallbackNotify
			prompt := ""
			if tc.name == "shared model with prompt fallback" {
				if err := os.WriteFile(codexhome.ConfigPath(n.codexHome()), []byte("developer_instructions = 'Configured policy.'\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				prompt = nodekit.TaskFallback("Review the change.", e.TaskInstructions)
			}
			s, err := n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", append([]string{"codex"}, tc.flags...), e, prompt, "w1", "", "")
			if err != nil {
				t.Fatal(err)
			}
			starts := rf.sent("thread/start")
			if len(starts) != 1 || starts[0][tc.key] != tc.value || starts[0]["cwd"] != cwd {
				t.Fatalf("thread/start parameters: %v", starts)
			}
			if _, ok := starts[0]["config"]; ok || rf.count("thread/settings/update") != 0 {
				t.Fatal("empty effort was sent")
			}
			turns := rf.sent("turn/start")
			if prompt == "" && len(turns) != 0 {
				t.Fatalf("unexpected first turn: %v", turns)
			}
			if prompt != "" && (len(turns) != 1 || turns[0]["input"].([]any)[0].(map[string]any)["text"] != prompt) {
				t.Fatalf("prompt fallback was not sent intact: %v", turns)
			}
			if s.SessionID != remoteRaw || s.CodexRoute != codexdaemon.RouteAppServer || !slices.Equal(ran, []string{"codex", "--remote", endpoint, "resume", remoteRaw}) {
				t.Fatalf("shared start: session=%+v argv=%q", s, ran)
			}
			if tc.key != "developerInstructions" && starts[0]["developerInstructions"] != nil {
				t.Fatalf("prompt fallback became a developer instruction: %v", starts)
			}
			st, _ := recordtest.Get(n.state, s.SessionID)
			wantChannel := ""
			if tc.name == "matching instructions" {
				wantChannel = "codex"
			}
			if st.TaskInstructionChannel != wantChannel {
				t.Fatalf("task instruction channel = %q, want %q", st.TaskInstructionChannel, wantChannel)
			}
		})
	}
}

func TestCodexStartRemoteSettingsStayOnServer(t *testing.T) {
	n, _, cwd, rf, endpoint := codexStartSettingsFixture(t)
	argv := []string{"codex", "--remote=" + endpoint, "--no-alt-screen", "-s", "read-only", "-a", "never", `--config=developer_instructions="Keep scope."`}
	execution := modelExecution{Model: "example", Effort: "low", ServiceTier: "priority"}
	session, err := n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", argv, execution, "Review this.", "w1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	starts := rf.sent("thread/start")
	if len(starts) != 1 || starts[0]["model"] != "example" || starts[0]["serviceTier"] != "priority" || starts[0]["developerInstructions"] != "Keep scope." ||
		starts[0]["sandbox"] != "read-only" || starts[0]["approvalPolicy"] != "never" {
		t.Fatalf("thread/start parameters: %v", starts)
	}
	config, _ := starts[0]["config"].(map[string]any)
	updates := rf.sent("thread/settings/update")
	if len(config) != 1 || config["model_reasoning_effort"] != "low" || len(updates) != 1 || updates[0]["effort"] != "low" {
		t.Fatalf("thread effort: config=%v updates=%v", config, updates)
	}
	turns := rf.sent("turn/start")
	if len(turns) != 1 || turns[0]["threadId"] != remoteRaw || turns[0]["input"].([]any)[0].(map[string]any)["text"] != "Review this." {
		t.Fatalf("first turn: %v", turns)
	}
	if session.CodexRoute != codexdaemon.RouteAppServer || !slices.Equal(ran, []string{"codex", "--remote", endpoint, "--no-alt-screen", "resume", remoteRaw}) {
		t.Fatalf("prepared session route=%s argv=%q", session.CodexRoute, ran)
	}
}

func TestCodexStartThreadInheritsConfiguredSettings(t *testing.T) {
	for _, tc := range []struct {
		name, effort, instructions string
	}{
		{name: "inherited effort", effort: "low"},
		{name: "prompt fallback", instructions: "Keep scope."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, _, cwd, rf, _ := codexStartSettingsFixture(t)
			config := []byte("model_reasoning_effort = 'low'\ndeveloper_instructions = 'Configured policy.'\n")
			if err := os.WriteFile(codexhome.ConfigPath(n.codexHome()), config, 0o600); err != nil {
				t.Fatal(err)
			}
			e := modelExecution{Effort: tc.effort, TaskInstructions: tc.instructions, CodexEffortFallback: proto.CodexFallbackNotify}
			if _, err := n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", []string{"codex"}, e, "", "w1", "", ""); err != nil {
				t.Fatal(err)
			}
			if rf.count("thread/start") != 0 || !slices.Equal(ran, []string{"codex"}) {
				t.Fatalf("configured start: thread/start=%v argv=%q", rf.sent("thread/start"), ran)
			}
		})
	}
}

func TestCodexStartThreadTracksImmediateFileChange(t *testing.T) {
	n, _, cwd, rf, _ := codexStartSettingsFixture(t)
	rf.mu.Lock()
	rf.response = func(method string, _ map[string]any) (any, bool) {
		return map[string]any{"thread": map[string]any{"id": remoteOther}}, method == "thread/start"
	}
	rf.mu.Unlock()
	prepared, err := n.prepareCodexEffort(t.Context(), n.defaultHost().(host.Launcher), []string{"codex"}, cwd, modelExecution{}, "")
	if err != nil || prepared == nil || prepared.raw != remoteOther {
		t.Fatalf("prepare new thread: %+v, %v", prepared, err)
	}
	t.Cleanup(prepared.discard)
	path := filepath.Join(cwd, "example.go")
	notice, err := json.Marshal(map[string]any{"threadId": remoteOther, "item": map[string]any{
		"type": "fileChange", "id": "edit", "changes": []map[string]string{{"path": path}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	c := prepared.server
	c.message(agentexec.CodexMessage{Method: "item/started", Params: notice})
	c.mu.Lock()
	paths := c.threads[remoteOther].files["edit"]
	c.mu.Unlock()
	if !slices.Equal(paths, []string{path}) {
		t.Fatalf("file change paths = %q, want %q", paths, path)
	}
}

func TestCodexStartPaginatedWithoutEffortMaterializesSettings(t *testing.T) {
	for _, tc := range []struct {
		name           string
		rejectUpdate   bool
		expectFallback bool
	}{
		{name: "writes model settings before TUI resume"},
		{name: "falls back to terminal when settings update fails", rejectUpdate: true, expectFallback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, cwd, rf, endpoint := codexStartSettingsFixture(t)
			path := filepath.Join(n.codexHome(), "rollout-paginated.jsonl")
			rf.mu.Lock()
			rf.response = func(method string, p map[string]any) (any, bool) {
				if method == "thread/read" && p["includeTurns"] == true {
					if err := os.WriteFile(path, []byte("{\"type\":\"session_meta\"}\n"), 0o600); err != nil {
						t.Error(err)
					}
					return &nodekit.CodexError{Code: -32601, Message: "list_turns is not supported yet"}, true
				}
				if method == "thread/settings/update" {
					if !codexstart.RolloutExists(path) {
						t.Error("settings were applied before the rollout was materialized")
					}
					if tc.rejectUpdate {
						return &nodekit.CodexError{Code: -32601, Message: "Method not found"}, true
					}
					return map[string]any{}, true
				}
				if method != "thread/start" {
					return nil, false
				}
				return map[string]any{
					"thread":         map[string]any{"id": remoteRaw, "path": path, "historyMode": "paginated"},
					"model":          "example",
					"sandbox":        map[string]string{"type": "dangerFullAccess"},
					"approvalPolicy": "never",
				}, true
			}
			rf.mu.Unlock()
			if tc.expectFallback {
				f.after(func(c herdrCall) {
					if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
						f.setScreen("w1:p2", cxReady)
					}
				})
			}
			s, err := n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", []string{"codex", "--yolo"}, modelExecution{}, "", "w1", "", "")
			if err != nil {
				t.Fatal(err)
			}
			updates := rf.sent("thread/settings/update")
			if len(updates) != 1 || updates[0]["threadId"] != remoteRaw || updates[0]["model"] != "example" {
				t.Fatalf("thread/settings/update calls = %v, want one model-only update", updates)
			}
			if _, hasEffort := updates[0]["effort"]; hasEffort {
				t.Fatalf("unexpected effort override in settings update: %v", updates[0])
			}
			if tc.expectFallback {
				if rf.count("thread/unsubscribe") != 1 || rf.count("thread/archive") != 1 {
					t.Fatalf("fallback did not discard prepared thread: unsub=%d archive=%d", rf.count("thread/unsubscribe"), rf.count("thread/archive"))
				}
				if !slices.Equal(ran, []string{"codex", "--yolo"}) {
					t.Fatalf("fallback argv = %q, want [codex --yolo]", ran)
				}
				return
			}
			if s.SessionID != remoteRaw || s.CodexRoute != codexdaemon.RouteAppServer || !slices.Equal(ran, []string{"codex", "--remote", endpoint, "resume", remoteRaw}) {
				t.Fatalf("shared start: session=%+v argv=%q", s, ran)
			}
		})
	}
}

func TestCodexStartSettingsFallbackWithoutEffort(t *testing.T) {
	for _, unavailable := range []string{"no registry", "no server", "unsupported method", "ambiguous creation"} {
		t.Run(unavailable, func(t *testing.T) {
			var n *Node
			var f *fakeHerdr
			var cwd string
			if unavailable == "unsupported method" || unavailable == "ambiguous creation" {
				var rf *remoteFixture
				n, f, cwd, rf, _ = codexStartSettingsFixture(t)
				rf.mu.Lock()
				rf.reject, rf.rejectCode = "thread/start", -32601
				if unavailable == "ambiguous creation" {
					rf.rejectCode = -32602
				}
				rf.mu.Unlock()
			} else {
				n, f, cwd, _ = codexStartHerdr(t, 0)
				if unavailable == "no server" {
					codexOnPath(t, n.home)
					t.Setenv("CODEX_HOME", n.codexHome())
					n.codices = newCodexRegistry()
					discovery := false
					n.configureCodex(proto.CodexConfig{Discovery: &discovery})
				}
				f.after(func(c herdrCall) {
					if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
						f.setScreen("w1:p2", cxReady)
					}
				})
			}
			argv := []string{"codex", "-s", "read-only", "-a", "never", "-c", codexTaskConfig("Keep scope.")}
			e := modelExecution{Model: "example", TaskInstructions: "Keep scope.", CodexEffortFallback: proto.CodexFallbackNotify}
			s, err := n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", argv, e, "", "w1", "", "")
			if unavailable == "ambiguous creation" {
				if err == nil || len(f.trace("tab.create")) != 0 {
					t.Fatalf("ambiguous creation reached terminal fallback: %v", err)
				}
				return
			}
			if err != nil || s == nil || !slices.Equal(ran, codexExecutionArgs(argv, e)) {
				t.Fatalf("safe terminal fallback: session=%+v argv=%q err=%v", s, ran, err)
			}
		})
	}
}

func TestCodexDaemonNeedsStart(t *testing.T) {
	_, socket := testCodexControlSocket(t)
	if !codexDaemonNeedsStart(t.Context(), socket) {
		t.Fatal("a missing socket needs a daemon start")
	}
	listener := listenCodexControlSocket(t, socket)
	if codexDaemonNeedsStart(t.Context(), socket) {
		t.Fatal("a listening socket does not need a daemon start")
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if codexDaemonNeedsStart(ctx, socket) {
		t.Fatal("a canceled dial is not a refused connection")
	}
	if err := os.Chmod(socket, 0o666); err != nil {
		t.Fatal(err)
	}
	if codexDaemonNeedsStart(t.Context(), socket) {
		t.Fatal("a non-private socket must not trigger a daemon start")
	}
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	writeFile(t, socket, "not a socket")
	if codexDaemonNeedsStart(t.Context(), socket) {
		t.Fatal("a regular file must not trigger a daemon start")
	}
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(filepath.Dir(socket), "foreign.sock"), socket); err != nil {
		t.Fatal(err)
	}
	if codexDaemonNeedsStart(t.Context(), socket) {
		t.Fatal("an unrecognized dangling alias must not trigger a daemon start")
	}
}

func TestCodexStartEffortDelegatesStaleSocketToDaemonStart(t *testing.T) {
	home, socket := testCodexControlSocket(t)
	listener := listenCodexControlSocket(t, socket)
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(socket)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := testNode(t)
	n.codices = newCodexRegistry()
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	exe := writeExecutable(t, filepath.Join(home, "codex"), `#!/bin/sh
printf '%s\n' "$@" > "$CODEX_HOME/start-args"
exit 1
`)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if remote := n.startEffortRemote(ctx, home, "", exe, nil); remote != nil {
		t.Fatal("a failed daemon start must leave the terminal fallback available")
	}
	args, err := os.ReadFile(filepath.Join(home, "start-args"))
	if err != nil || string(args) != "app-server\ndaemon\nstart\n" {
		t.Fatalf("expected daemon start, got %q (%v)", args, err)
	}
	if after, err := os.Lstat(socket); err != nil || !os.SameFile(before, after) {
		t.Fatalf("the node changed the stale socket instead of delegating it to Codex: %v", err)
	}
}

func TestCodexStartsWithEffortOnSharedDaemon(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix control socket fixture")
	}
	gitDir := mkdir(t, filepath.Join(t.TempDir(), "repo", ".git"))
	extraDir := mkdir(t, filepath.Join(t.TempDir(), "extra root"))
	workspaceWrite := func(roots ...string) map[string]any {
		return map[string]any{"type": "workspaceWrite", "writableRoots": roots}
	}
	fullAccess := map[string]any{"type": "dangerFullAccess"}
	for _, tc := range []struct {
		name, prompt, initialEffort                    string
		legacy, refuse                                 bool
		rejectAfterCreation, ignoreUpdate, wrongReadID bool
		lazy, cannotPersist, paneFails, unsupported    bool
		flags, addDirs                                 []string
		sandbox                                        string
		sandboxReply                                   any
	}{
		{name: "settings update", prompt: "first task", initialEffort: "low"},
		{name: "empty thread", initialEffort: "low"},
		{name: "start config only", prompt: "use the configured effort", initialEffort: "high", legacy: true},
		{name: "neither method", prompt: "work", initialEffort: "low", legacy: true, refuse: true},
		{name: "invalid params after creation", prompt: "work", rejectAfterCreation: true},
		{name: "acknowledged but ignored", prompt: "work", initialEffort: "low", ignoreUpdate: true, refuse: true},
		{name: "effort missing from readback", prompt: "work", ignoreUpdate: true, refuse: true},
		{name: "readback is for another thread", prompt: "work", wrongReadID: true, refuse: true},
		{name: "lazy rollout", prompt: "first task", initialEffort: "high", lazy: true},
		{name: "cannot persist", prompt: "work", initialEffort: "high", lazy: true, cannotPersist: true, refuse: true},
		{name: "resume exits", prompt: "work", initialEffort: "high", lazy: true, paneFails: true},
		{name: "unsupported effort", prompt: "work", unsupported: true},
		{name: "sandbox mismatch", flags: []string{"-s", "read-only"}, sandboxReply: fullAccess, refuse: true},
		{name: "missing approval policy", flags: []string{"-a", "never"}, refuse: true},
		{
			name: "worktree split flag", prompt: "work", initialEffort: "low",
			flags:   []string{"--sandbox", "workspace-write", "--add-dir", gitDir},
			addDirs: []string{gitDir}, sandbox: "workspace-write", sandboxReply: workspaceWrite(gitDir),
		},
		{
			name: "worktree inline flag with inherited sandbox", prompt: "work", initialEffort: "low",
			flags: []string{"--add-dir=" + extraDir}, addDirs: []string{extraDir},
			sandboxReply: workspaceWrite(extraDir),
		},
		{
			name: "worktree multiple roots", prompt: "work", initialEffort: "low",
			flags:   []string{"--add-dir", gitDir, "--sandbox=workspace-write", "--add-dir=" + extraDir},
			addDirs: []string{gitDir, extraDir}, sandbox: "workspace-write", sandboxReply: workspaceWrite(extraDir, gitDir),
		},
		{
			name: "worktree full access without a writable roots reply", prompt: "work", initialEffort: "low",
			flags: []string{"--add-dir", gitDir, "--yolo"}, addDirs: []string{gitDir},
			sandbox: "danger-full-access", sandboxReply: fullAccess,
		},
		{
			name: "worktree app server misses one root", prompt: "work", initialEffort: "low", refuse: true,
			flags:   []string{"--add-dir", gitDir, "--add-dir=" + extraDir, "-s", "workspace-write"},
			addDirs: []string{gitDir, extraDir}, sandbox: "workspace-write", sandboxReply: workspaceWrite(gitDir),
		},
		{
			name: "worktree app server reports broader sandbox", prompt: "work", initialEffort: "low", refuse: true,
			flags: []string{"--sandbox", "workspace-write", "--add-dir", gitDir}, addDirs: []string{gitDir},
			sandbox: "workspace-write", sandboxReply: fullAccess,
		},
		{
			name: "worktree app server does not report a sandbox", prompt: "work", initialEffort: "low", refuse: true,
			flags: []string{"--add-dir", gitDir}, addDirs: []string{gitDir},
		},
		{
			name: "worktree app server reports an invalid sandbox", prompt: "work", initialEffort: "low", refuse: true,
			flags: []string{"--add-dir", gitDir}, addDirs: []string{gitDir}, sandboxReply: "workspace-write",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, _, _ := codexStartHerdr(t, 0)
			// Keep the Unix socket address under sockaddr_un's platform limit.
			home, err := os.MkdirTemp("/tmp", "cxs-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(home) })
			n.home = home
			cwd := mkdir(t, filepath.Join(home, "proj"))
			t.Setenv("HOME", home)
			t.Setenv("ZDOTDIR", home)
			t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
			codexOnPath(t, home)
			n.codices = newCodexRegistry()
			n.configureCodex(proto.CodexConfig{})
			writeFile(t, filepath.Join(n.codexHome(), "config.toml"), "model_reasoning_effort = \"low\"\n")
			dir := filepath.Join(n.codexHome(), "app-server-control")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			socket := filepath.Join(dir, "app-server-control.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(socket, 0600); err != nil {
				t.Fatal(err)
			}
			rf := &remoteFixture{home: n.codexHome()}
			path := filepath.Join(n.codexHome(), "rollout.jsonl")
			if tc.unsupported {
				rf.models = map[string]any{"data": []any{map[string]any{
					"model": "example", "supportedReasoningEfforts": []any{map[string]any{"reasoningEffort": "low"}},
				}}}
			}
			rf.response = func(method string, p map[string]any) (any, bool) {
				if tc.lazy && method == "thread/read" && p["includeTurns"] == true {
					if !tc.cannotPersist {
						if err := os.WriteFile(path, []byte("{\"type\":\"session_meta\"}\n"), 0o600); err != nil {
							t.Error(err)
						}
					}
					return &nodekit.CodexError{Code: -32601, Message: "list_turns is not supported yet"}, true
				}
				if tc.lazy && method == "thread/settings/update" && !codexstart.RolloutExists(path) {
					t.Error("settings were applied before the rollout was materialized")
				}
				if method == "turn/start" {
					rf.mu.Lock()
					effort := rf.threadEffort
					rf.mu.Unlock()
					if effort != "high" {
						t.Errorf("first turn used %q", effort)
					}
				}
				if tc.ignoreUpdate && method == "thread/settings/update" {
					return map[string]any{}, true
				}
				if tc.wrongReadID && method == "thread/read" {
					return map[string]any{"thread": map[string]any{"id": startID, "reasoningEffort": "high"}}, true
				}
				if method != "thread/start" {
					return nil, false
				}
				rf.mu.Lock()
				rf.threads = []string{remoteRaw}
				rf.threadEffort = tc.initialEffort
				rf.mu.Unlock()
				if tc.rejectAfterCreation {
					return &nodekit.CodexError{Code: -32602, Message: "fixture rejected parameters after creation"}, true
				}
				thread := map[string]any{"id": remoteRaw}
				if tc.lazy {
					thread["path"], thread["historyMode"] = path, "paginated"
				}
				reply := map[string]any{"thread": thread, "reasoningEffort": tc.initialEffort, "model": "example"}
				if tc.sandboxReply != nil {
					reply["sandbox"] = tc.sandboxReply
				}
				if slices.Contains(tc.flags, "--yolo") {
					reply["approvalPolicy"] = "never"
				}
				return reply, true
			}
			if tc.legacy {
				rf.reject, rf.rejectCode = "thread/settings/update", -32601
			}
			server := &http.Server{Handler: http.HandlerFunc(rf.serve)}
			go server.Serve(listener)
			t.Cleanup(func() { server.Close() })
			endpoint := "unix://" + filepath.Join(canonicalCodexHome(n.codexHome(), n.home), "app-server-control", "app-server-control.sock")
			remote := connectFixtureEndpoint(t, n, n.codexHome(), "local", endpoint)
			withCodexLaunchers(t, map[string][]string{"codex": append([]string{"codex"}, tc.flags...)})
			f.after(func(c herdrCall) {
				if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
					f.setScreen("w1:p2", cxReady)
					if tc.paneFails {
						f.setScreen("w1:p2", "Error: Failed to resume session from rollout.jsonl: no rollout found\n$ ")
					}
					if rf.count("thread/settings/update") != 1 || rf.count("turn/start") != 0 {
						t.Error("pane opened before configuration or after a premature first turn")
					}
				}
			})
			f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", remoteRaw, proto.StatusDone, "w1:p2", "w1:t2", "w1", cwd, "")}, nil))
			began := time.Now()
			result, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "launcher": "codex", "prompt": tc.prompt, "effort": "high", "model": "example", "codex_effort_fallback": proto.CodexFallbackNotify})
			if len(tc.addDirs) != 0 {
				starts := rf.sent("thread/start")
				if len(starts) != 1 {
					t.Fatalf("worktree did not reach thread/start: %v", err)
				}
				wantRoots := []any{cwd}
				for _, dir := range tc.addDirs {
					wantRoots = append(wantRoots, dir)
				}
				roots, _ := starts[0]["runtimeWorkspaceRoots"].([]any)
				sandbox, _ := starts[0]["sandbox"].(string)
				config, _ := starts[0]["config"].(map[string]any)
				if !slices.Equal(roots, wantRoots) || sandbox != tc.sandbox || config["model_reasoning_effort"] != "high" {
					t.Fatalf("worktree start used wrong roots, sandbox, or effort: %v", starts[0])
				}
				if tc.refuse && rf.count("thread/settings/update") != 0 {
					t.Fatal("updated the thread before confirming its sandbox")
				}
			}
			if tc.unsupported {
				if err == nil || !strings.Contains(err.Error(), `does not support effort "high"`) || rf.count("thread/start") != 0 || len(f.trace("tab.create")) != 0 {
					t.Fatalf("unsupported effort reached startup: %v", err)
				}
				return
			}
			if tc.paneFails {
				if err == nil || !strings.Contains(err.Error(), "Failed to resume session") || time.Since(began) > 10*time.Second {
					t.Fatalf("resume failure was not returned promptly: %v after %s", err, time.Since(began))
				}
				if rf.count("thread/unsubscribe") != 1 || rf.count("thread/archive") != 1 || rf.count("turn/start") != 0 || len(f.trace("tab.close")) != 1 {
					t.Fatalf("failed launch retained its pane, subscription or rollout: %v", err)
				}
				if err := remote.refresh(); err != nil {
					t.Fatal(err)
				}
				remote.mu.Lock()
				_, loaded := remote.threads[remoteRaw]
				remote.mu.Unlock()
				if _, registered := n.codexSource(remoteRaw); loaded || registered {
					t.Fatalf("failed launch retained its thread: loaded=%v registered=%v", loaded, registered)
				}
				return
			}
			if tc.rejectAfterCreation {
				if err == nil || !strings.Contains(err.Error(), "rejected parameters after creation") || rf.count("thread/start") != 1 || rf.count("thread/settings/update") != 0 || rf.count("turn/start") != 0 || len(f.trace("tab.create")) != 0 {
					t.Fatalf("ambiguous creation must stop before retry or delivery: %v", err)
				}
				return
			}
			if tc.refuse {
				if rpcCode(err) != proto.CodeCodexEffortTerminal || rf.count("thread/unsubscribe") != 1 || rf.count("turn/start") != 0 || len(f.trace("tab.create")) != 0 {
					t.Fatalf("unexpected failed preparation: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			s := decodeSessions(t, []any{result["session"]})[0]
			if s.SessionID != remoteRaw || s.CodexRoute != codexdaemon.RouteAppServer || !slices.Contains(s.Efforts, "high") || s.Effort != "high" || s.Capabilities == nil || s.Capabilities.Model == nil || !*s.Capabilities.Model {
				t.Fatalf("returned session %+v", s)
			}
			if !slices.Equal(ran, []string{"codex", "--remote", endpoint, "resume", remoteRaw}) {
				t.Fatalf("pane ran %q", ran)
			}
			starts := rf.sent("thread/start")
			if len(starts) != 1 || starts[0]["config"].(map[string]any)["model_reasoning_effort"] != "high" || starts[0]["model"] != "example" || starts[0]["cwd"] != cwd {
				t.Fatalf("thread start %v", starts)
			}
			if tc.prompt == "" {
				if rf.count("turn/start") != 0 {
					t.Fatal("empty start sent a turn")
				}
				if err := n.sendCodex(context.Background(), s.SessionID, "later", nil); err != nil {
					t.Fatal(err)
				}
			}
			turns := rf.sent("turn/start")
			if len(turns) != 1 || turns[0]["threadId"] != remoteRaw || turns[0]["input"].([]any)[0].(map[string]any)["text"] != firstNonEmpty(tc.prompt, "later") {
				t.Fatalf("first turn %v", turns)
			}
			if !tc.legacy {
				_, err = request(t, n, "session.modes", map[string]any{"session_id": remoteRaw, "model": "second-model", "effort": "low"})
				updates := rf.sent("thread/settings/update")
				if err != nil || len(updates) != 2 || updates[1]["model"] != "second-model" || updates[1]["effort"] != "low" {
					t.Fatalf("phone settings %v: %v", updates, err)
				}
			}
		})
	}
}

func TestCodexEffortFallbackWaitsForTaskCard(t *testing.T) {
	gitDir := mkdir(t, filepath.Join(t.TempDir(), "repo", ".git"))
	extraDir := mkdir(t, filepath.Join(t.TempDir(), "extra root"))
	argv := []string{"codex", "--profile", "custom", "--add-dir", gitDir, "--add-dir=" + extraDir}
	withCodexLaunchers(t, map[string][]string{"cx": argv})
	n, f, cwd, _ := codexStartHerdr(t, 0)
	p := map[string]any{"cwd": cwd, "launcher": "cx", "effort": "high", "prompt": "first", "codex_effort_fallback": proto.CodexFallbackNotify}
	if _, err := request(t, n, "session.start", p); rpcCode(err) != proto.CodeCodexEffortTerminal || len(f.trace("tab.create", "pane.send_input")) != 0 {
		t.Fatalf("start proceeded before notice: %v", err)
	}
	p["codex_effort_fallback"] = proto.CodexFallbackAnnounced
	result, err := request(t, n, "session.start", p)
	if err != nil {
		t.Fatal(err)
	}
	if s := decodeSessions(t, []any{result["session"]})[0]; s.CodexRoute != codexdaemon.RouteTerminal || !slices.Equal(ran, append(argv, "-c", "model_reasoning_effort=high")) {
		t.Fatalf("fallback %s %v", s.CodexRoute, ran)
	}
}

func TestCodexWebStartEffortOnSharedDaemon(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix control socket fixture")
	}
	for _, tc := range []struct {
		name, effort string
		expectShared bool
	}{
		{name: "explicit effort reaches first turn and retains live controls", effort: "high", expectShared: true},
		{name: "unset effort keeps existing launch settings", effort: "", expectShared: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, _, _ := codexStartHerdr(t, 0)
			home, err := os.MkdirTemp("/tmp", "cxs-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(home) })
			n.home = home
			cwd := mkdir(t, filepath.Join(home, "proj"))
			t.Setenv("HOME", home)
			t.Setenv("ZDOTDIR", home)
			codexOnPath(t, home)
			n.codices = newCodexRegistry()
			n.configureCodex(proto.CodexConfig{})
			writeFile(t, filepath.Join(n.codexHome(), "config.toml"), "model_reasoning_effort = \"low\"\n")
			dir := filepath.Join(n.codexHome(), "app-server-control")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			socket := filepath.Join(dir, "app-server-control.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(socket, 0600); err != nil {
				t.Fatal(err)
			}
			rf := &remoteFixture{home: n.codexHome()}
			rf.response = func(method string, p map[string]any) (any, bool) {
				if method == "turn/start" {
					rf.mu.Lock()
					effort := rf.threadEffort
					rf.mu.Unlock()
					if effort != tc.effort {
						t.Errorf("first turn used %q, want %q", effort, tc.effort)
					}
				}
				if method != "thread/start" {
					return nil, false
				}
				rf.mu.Lock()
				rf.threads = []string{remoteRaw}
				rf.threadEffort = "low"
				rf.mu.Unlock()
				return map[string]any{"thread": map[string]any{"id": remoteRaw}, "reasoningEffort": "low", "model": "example"}, true
			}
			server := &http.Server{Handler: http.HandlerFunc(rf.serve)}
			go server.Serve(listener)
			t.Cleanup(func() { server.Close() })
			endpoint := "unix://" + filepath.Join(canonicalCodexHome(n.codexHome(), n.home), "app-server-control", "app-server-control.sock")
			connectFixtureEndpoint(t, n, n.codexHome(), "local", endpoint)
			withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
			if tc.expectShared {
				f.after(func(c herdrCall) {
					if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
						f.setScreen("w1:p2", cxReady)
					}
				})
				f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", remoteRaw, proto.StatusDone, "w1:p2", "w1:t2", "w1", cwd, "")}, nil))
			} else {
				f.after(func(c herdrCall) {
					if c.Method != "pane.send_input" || !strings.Contains(str(c.Params["text"]), "codex-start") {
						return
					}
					day := time.Now()
					rdir := filepath.Join(n.codexHome(), "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
					if err := os.MkdirAll(rdir, 0o700); err != nil {
						return
					}
					now := time.Now().UTC().Format(time.RFC3339Nano)
					resolved, _ := filepath.EvalSymlinks(cwd)
					meta, _ := json.Marshal(map[string]any{"timestamp": now, "type": "session_meta", "payload": map[string]any{"id": startThread, "cwd": resolved, "cli_version": startRolloutVersion}})
					user, _ := json.Marshal(map[string]any{"timestamp": now, "type": "event_msg", "payload": map[string]any{"type": "item_completed",
						"item": map[string]any{"type": "UserMessage", "id": "u1", "content": []any{map[string]any{"type": "text", "text": "web first turn"}}}}})
					_ = os.WriteFile(filepath.Join(rdir, "rollout-2026-11-02T10-00-00-"+startThread+".jsonl"), []byte(string(meta)+"\n"+string(user)+"\n"), 0o600)
				})
			}
			// Web New Agent sends agent_type="codex" with no codex_effort_fallback.
			params := map[string]any{"cwd": cwd, "launcher": "codex", "agent_type": "codex", "prompt": "web first turn"}
			if tc.effort != "" {
				params["effort"] = tc.effort
			}
			result, err := request(t, n, "session.start", params)
			if err != nil {
				t.Fatal(err)
			}
			s := decodeSessions(t, []any{result["session"]})[0]
			if !tc.expectShared {
				if rf.count("thread/start") != 0 || rf.count("thread/settings/update") != 0 {
					t.Fatalf("unset effort unexpectedly prepared app-server thread: starts=%d updates=%d", rf.count("thread/start"), rf.count("thread/settings/update"))
				}
				if !slices.Equal(ran, []string{"codex"}) {
					t.Fatalf("unset effort changed launch argv: got %q, want [codex]", ran)
				}
				return
			}
			if s.SessionID != remoteRaw || s.CodexRoute != codexdaemon.RouteAppServer || s.Effort != "high" || !slices.Contains(s.Efforts, "high") || s.Capabilities == nil || s.Capabilities.Model == nil || !*s.Capabilities.Model {
				t.Fatalf("returned session missing shared route or live controls: %+v", s)
			}
			if !slices.Equal(ran, []string{"codex", "--remote", endpoint, "resume", remoteRaw}) {
				t.Fatalf("pane ran %q", ran)
			}
			turns := rf.sent("turn/start")
			if len(turns) != 1 || turns[0]["threadId"] != remoteRaw || turns[0]["input"].([]any)[0].(map[string]any)["text"] != "web first turn" {
				t.Fatalf("first turn %v", turns)
			}
			// Live controls remain active after launch.
			if _, err := request(t, n, "session.modes", map[string]any{"session_id": remoteRaw, "effort": "low"}); err != nil {
				t.Fatalf("post-launch live effort update failed: %v", err)
			}
			updates := rf.sent("thread/settings/update")
			if len(updates) != 2 || updates[1]["effort"] != "low" {
				t.Fatalf("live updates %v", updates)
			}
		})
	}
}

func TestCodexPreparedBackendLaunchFailureRecoveryAndFailClosed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix control socket fixture")
	}
	setup := func(t *testing.T, wsID string) (*Node, *fakeHerdr, *remoteFixture, taskworkspace.Request, string) {
		t.Helper()
		n, f, _, _ := codexStartHerdr(t, 0)
		home, err := os.MkdirTemp("/tmp", "cxb-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(home) })
		home = resolved(t, home)
		n.home, n.dir = home, filepath.Join(home, ".persona")
		n.shellSettled, n.readyPoll = true, time.Millisecond
		t.Setenv("HOME", home)
		t.Setenv("ZDOTDIR", home)
		t.Setenv("CODEX_HOME", n.codexHome())
		codexOnPath(t, home)
		n.codices = newCodexRegistry()
		n.configureCodex(proto.CodexConfig{})
		writeFile(t, filepath.Join(n.codexHome(), "config.toml"), "model_reasoning_effort = \"low\"\n")
		socket := filepath.Join(mkdir(t, filepath.Join(n.codexHome(), "app-server-control")), "app-server-control.sock")
		listener := listenCodexControlSocket(t, socket)
		rolloutPath := filepath.Join(n.codexHome(), "rollout-backend.jsonl")
		rf := &remoteFixture{home: n.codexHome(), threadModel: "example", threadEffort: "low"}
		rf.response = func(method string, p map[string]any) (any, bool) {
			if method == "thread/read" && p["includeTurns"] == true {
				_ = os.WriteFile(rolloutPath, []byte("{\"type\":\"session_meta\"}\n"), 0o600)
				return &nodekit.CodexError{Code: -32601, Message: "list_turns is not supported yet"}, true
			}
			if method != "thread/start" {
				return nil, false
			}
			rf.mu.Lock()
			rf.threads = []string{remoteRaw}
			rf.threadEffort = "high"
			rf.mu.Unlock()
			reply := map[string]any{
				"thread":          map[string]any{"id": remoteRaw, "path": rolloutPath, "historyMode": "paginated"},
				"reasoningEffort": "high",
				"model":           "example",
			}
			if roots, ok := p["runtimeWorkspaceRoots"]; ok {
				reply["sandbox"] = map[string]any{"type": "workspaceWrite", "writableRoots": roots}
			}
			return reply, true
		}
		server := &http.Server{Handler: http.HandlerFunc(rf.serve)}
		go server.Serve(listener)
		t.Cleanup(func() { server.Close() })
		endpoint := "unix://" + filepath.Join(canonicalCodexHome(n.codexHome(), n.home), "app-server-control", "app-server-control.sock")
		connectFixtureEndpoint(t, n, n.codexHome(), "local", endpoint)
		withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})

		source := localWorkspaceSource(t, n, workspaceRemote(t, "trunk"), "")
		plan := localWorkspacePlan(t, n, source, "")
		req := taskworkspace.Request{
			WorkspaceID:  wsID,
			OperationID:  "op_" + wsID,
			UseID:        "launch_" + wsID,
			Plan:         plan,
			TaskDispatch: true,
		}
		if ready := workspaceCall(t, n, "prepare", req); ready.State != "ready" {
			t.Fatalf("prepare: %s %v", ready.State, ready.Error)
		}
		if acq := workspaceCall(t, n, "acquire", req); acq.Error != nil {
			t.Fatalf("acquire: %v", acq.Error)
		}
		return n, f, rf, req, req.Plan.RootPath
	}

	t.Run("confirmed close records expected ID, discards thread, clears lock, and allows immediate retry", func(t *testing.T) {
		n, f, rf, req, root := setup(t, "ws_cx_prep_ok")
		receiptPath := filepath.Join(n.dir, "task-workspaces", taskworkspace.Hash(req.WorkspaceID), "receipt.json")
		var observedExpectedID string
		attempt := 0
		f.reply("workspace.create", map[string]any{
			"workspace": map[string]any{"workspace_id": "w-prep", "label": "Prep"},
			"tab":       map[string]any{"tab_id": "w-prep:t1"},
			"root_pane": map[string]any{"pane_id": "w-prep:p1"},
		})
		f.after(func(c herdrCall) {
			if c.Method != "pane.send_input" || !strings.Contains(str(c.Params["text"]), "codex-start") {
				return
			}
			attempt++
			if attempt == 1 {
				if raw, err := os.ReadFile(receiptPath); err == nil {
					var journal workspaceJournal
					if json.Unmarshal(raw, &journal) == nil && journal.Launch != nil {
						observedExpectedID = journal.Launch.ExpectedSessionID
					}
				}
				f.setScreen(str(c.Params["pane_id"]), "Error: Failed to resume session from rollout.jsonl: no rollout found\n$ ")
				return
			}
			f.setScreen(str(c.Params["pane_id"]), cxReady)
		})

		_, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
			"backend_workspace": req,
			"cwd":               root,
			"launcher":          "codex",
			"effort":            "high",
			"model":             "example",
			"prompt":            "fix the bug",
			"task_id":           "todo_cx_prep_ok",
			"workspace_label":   "Codex prep ok",
		})
		if err == nil || !strings.Contains(err.Error(), "Failed to resume session") {
			t.Fatalf("want resume failure, got %v", err)
		}
		if observedExpectedID != remoteRaw {
			t.Fatalf("BeforeDispatch recorded ExpectedSessionID = %q, want %q", observedExpectedID, remoteRaw)
		}
		if rf.count("thread/unsubscribe") != 1 || rf.count("thread/archive") != 1 {
			t.Fatalf("prepared thread was not discarded: unsub=%d archive=%d", rf.count("thread/unsubscribe"), rf.count("thread/archive"))
		}
		if insp := workspaceCall(t, n, "inspect", req); insp.Launch != nil {
			t.Fatalf("confirmed close left Launch receipt behind: %+v", insp.Launch)
		}
		if _, lock, pinErr := n.localWorkspace().PinBackendSession(t.Context(), remoteRaw, root, true); pinErr == nil {
			if lock != nil {
				lock.Close()
			}
			t.Fatal("discarded prepared thread was not recorded in session index")
		}

		// Immediate same-use retry succeeds without task_workspace_operation_unknown.
		f.reply("workspace.create", map[string]any{
			"workspace": map[string]any{"workspace_id": "w-prep-2", "label": "Prep 2"},
			"tab":       map[string]any{"tab_id": "w-prep-2:t1"},
			"root_pane": map[string]any{"pane_id": "w-prep-2:p1"},
		})
		f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", remoteRaw, proto.StatusDone, "w-prep-2:p1", "w-prep-2:t1", "w-prep-2", root, "")}, nil))
		retried, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
			"backend_workspace": req,
			"cwd":               root,
			"launcher":          "codex",
			"effort":            "high",
			"model":             "example",
			"prompt":            "fix the bug",
			"task_id":           "todo_cx_prep_ok",
			"workspace_label":   "Codex prep ok",
		})
		if err != nil {
			t.Fatalf("immediate retry failed: %v", err)
		}
		sess, ok := retried["session"].(map[string]any)
		if !ok || sess["session_id"] != remoteRaw {
			t.Fatalf("unexpected retry result: %v", retried)
		}
	})

	t.Run("failed close keeps expected ID and fails closed with operation_unknown", func(t *testing.T) {
		n, f, _, req, root := setup(t, "ws_cx_prep_fc")
		f.reply("workspace.create", map[string]any{
			"workspace": map[string]any{"workspace_id": "w-prep-fc", "label": "Prep FC"},
			"tab":       map[string]any{"tab_id": "w-prep-fc:t1"},
			"root_pane": map[string]any{"pane_id": "w-prep-fc:p1"},
		})
		f.reply("tab.close", herdrFail{Code: "unavailable", Message: "terminal unavailable"})
		f.after(func(c herdrCall) {
			if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
				f.setScreen(str(c.Params["pane_id"]), "Error: Failed to resume session from rollout.jsonl: no rollout found\n$ ")
			}
		})

		first, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
			"backend_workspace": req,
			"cwd":               root,
			"launcher":          "codex",
			"effort":            "high",
			"model":             "example",
			"prompt":            "fix the bug",
			"task_id":           "todo_cx_prep_fc",
			"workspace_label":   "Codex prep fc",
		})
		if err != nil {
			t.Fatalf("unexpected rpc err: %v", err)
		}
		if errObj, _ := first["error"].(map[string]any); errObj["code"] != "operation_unknown" {
			t.Fatalf("want operation_unknown on failed close, got %v", first)
		}
		insp := workspaceCall(t, n, "inspect", req)
		if insp.Launch == nil || insp.Launch.ExpectedSessionID != remoteRaw {
			t.Fatalf("failed close lost ExpectedSessionID receipt: %+v", insp.Launch)
		}
		second, err := request(t, n, devicewire.MethodStartBackendSession, map[string]any{
			"backend_workspace": req,
			"cwd":               root,
			"launcher":          "codex",
			"effort":            "high",
			"model":             "example",
			"prompt":            "fix the bug",
			"task_id":           "todo_cx_prep_fc",
			"workspace_label":   "Codex prep fc",
		})
		if err != nil {
			t.Fatalf("unexpected retry rpc err: %v", err)
		}
		if errObj, _ := second["error"].(map[string]any); errObj["code"] != "operation_unknown" {
			t.Fatalf("retry after failed close did not fail closed: %v", second)
		}
	})

	t.Run("a refused first message says why, and only a session that was put away may be started again", func(t *testing.T) {
		for _, stays := range []bool{false, true} {
			codexstart.SetFirstSendWaitForTest(t, time.Second)
			n, f, rf, req, root := setup(t, "ws_cx_refused_"+map[bool]string{false: "gone", true: "stays"}[stays])
			refuseFirstMessages(t, n, rf, root, remoteRaw, remoteOther)
			f.reply("workspace.create", map[string]any{
				"workspace": map[string]any{"workspace_id": "w-ref", "label": "Refused"},
				"tab":       map[string]any{"tab_id": "w-ref:t1"},
				"root_pane": map[string]any{"pane_id": "w-ref:p1"},
			})
			f.after(func(c herdrCall) {
				if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
					f.setScreen(str(c.Params["pane_id"]), cxReady)
				}
			})
			f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", remoteRaw, proto.StatusDone, "w-ref:p1", "w-ref:t1", "w-ref", root, "")}, nil))
			want := "codex_refused"
			if stays {
				f.reply("tab.close", herdrFail{Code: "unavailable", Message: "terminal unavailable"})
				want = proto.CodeAgentStartStalled
			}
			start := func(alone bool) (map[string]any, error) { // alone: as a manager asks for a worktree that is the task's own
				return request(t, n, devicewire.MethodStartBackendSession, map[string]any{
					"backend_workspace": req, "cwd": root, "launcher": "codex", "effort": "high", "model": "example",
					"prompt": "fix the bug", "task_id": "todo_cx_refused", "workspace_label": "Codex refused", "exclusive_workspace": alone,
				})
			}
			out, err := start(false)
			if rpcCode(err) != want || strings.Contains(fmt.Sprint(err), remoteRaw) != stays {
				t.Fatalf("stays %v: answered %v, %v; want %s", stays, out, err, want)
			}
			if launch := workspaceCall(t, n, "inspect", req).Launch; launch != nil {
				t.Fatalf("stays %v: the workspace takes %+v for the task's session", stays, launch)
			}
			rf.mu.Lock()
			rf.reject = ""
			rf.mu.Unlock()
			if stays { // its message never went in, so the session is no answer to a retry
				if again, err := start(true); rpcCode(err) != proto.CodeWorkspaceSessionActive {
					t.Fatalf("started again beside the session: %v, %v", again, err)
				}
				continue
			}
			f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", remoteOther, proto.StatusDone, "w-ref:p1", "w-ref:t1", "w-ref", root, "")}, nil))
			again, err := start(false)
			if sess, _ := again["session"].(map[string]any); sess["session_id"] != remoteOther {
				t.Fatalf("started again: %v, %v", again, err)
			}
		}
	})

	t.Run("adopted pane never closes or clears launch receipt", func(t *testing.T) {
		n, f, _, req, root := setup(t, "ws_cx_adopted")
		e, lock, err := n.localWorkspace().LockBackendReceipt(req.WorkspaceID, "start", "")
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()

		adopted := &host.Created{SpaceID: "w1", SlotID: "w1:t2", Pane: host.PaneRef{Kind: host.Herdr, ID: "w1:p2"}}
		b := e.Launch(req.UseID, true, false)
		ctx := b.Context(withAdoptedPane(t.Context(), adopted, []string{"/bin/zsh"}))
		f.after(func(c herdrCall) {
			if c.Method == "pane.send_input" && strings.Contains(str(c.Params["text"]), "codex-start") {
				f.setScreen("w1:p2", "Error: Failed to resume session from rollout.jsonl: no rollout found\n$ ")
			}
		})

		_, err = n.startCodex(ctx, n.defaultHost().(host.Launcher), root, "codex", []string{"codex"}, modelExecution{Model: "example", Effort: "high"}, "fix", "w1", "", "")
		if err == nil {
			t.Fatal("expected startCodex failure on adopted pane")
		}
		if len(f.trace("tab.close", "pane.close")) != 0 {
			t.Fatalf("adopted pane was closed: %v", f.trace("tab.close", "pane.close"))
		}
		if e.RecordedLaunch() == nil || e.RecordedLaunch().ExpectedSessionID != remoteRaw {
			t.Fatalf("adopted pane cleared Launch receipt: %+v", e.RecordedLaunch())
		}
	})
}

// A new thread's first message goes over the connection that made the thread, whatever else happens to the shared
// app-server's connections meanwhile, and once.
func TestCodexFirstMessageGoesOverItsOwnConnection(t *testing.T) {
	const wait = 4 * time.Second
	for _, tc := range []struct {
		name          string
		listed, loses bool          // the other connection lists the thread too; its own is lost
		back          time.Duration // after which its own is there again (0: never)
		slow          time.Duration // the terminal takes that long
		over          string        // the connection that takes the message ("": none does)
	}{
		{"another connection lists the thread too", true, false, 0, 0, "local"},
		{"a busy computer, the message is ten seconds late", false, false, 0, 10 * time.Second, "local"},
		{"its connection is lost and back", false, true, wait / 2, 0, "local"},
		{"its connection is lost, another has the thread", true, true, 0, 0, "other"},
		{"its connection is lost, several have the thread", true, true, 0, 0, "none of them"},
		{"its connection stays lost", false, true, 0, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codexstart.SetFirstSendWaitForTest(t, wait)
			n, f, cwd, rf, endpoint := codexStartSettingsFixture(t)
			own := proto.CodexServer{ID: "local", Home: canonicalCodexHome(n.codexHome(), n.home), Endpoint: endpoint}
			connect := func(id string) *codexRemote { // under another name of the home
				alias := filepath.Join(n.home, id)
				if err := os.Symlink(n.codexHome(), alias); err != nil {
					t.Fatal(err)
				}
				return connectFixtureEndpoint(t, n, n.codexHome(), id, codexhome.ControlEndpoint(alias))
			}
			other := connect("other")
			others := []*codexRemote{other}
			if tc.over == "none of them" {
				others = append(others, connect("third"))
			}
			n.codices.mu.Lock()
			made := n.codices.remotes[own.ID]
			n.codices.mu.Unlock()
			var typed time.Time
			f.after(func(c herdrCall) { // the thread is made, its terminal not up yet
				if c.Method != "pane.send_input" || !strings.Contains(str(c.Params["text"]), "codex-start") {
					return
				}
				typed = time.Now()
				if tc.listed || tc.slow > 0 {
					rf.mu.Lock()
					rf.threads = []string{remoteRaw}
					rf.mu.Unlock()
				}
				if tc.slow > 0 {
					f.setScreen("w1:p2", "")
					time.AfterFunc(tc.slow, func() { // the other connection found the thread by itself meanwhile
						if _, _, err := n.codexOwner(remoteRaw); !errors.Is(err, errCodexMultipleOwners) {
							t.Errorf("the thread has one owner after %v: %v", tc.slow, err)
						}
						f.setScreen("w1:p2", cxReady)
					})
				}
				if tc.listed {
					for _, c := range others {
						if err := c.refresh(); err != nil {
							t.Error(err)
						}
					}
					if _, _, err := n.codexOwner(remoteRaw); !errors.Is(err, errCodexMultipleOwners) {
						t.Errorf("the thread has one owner: %v", err)
					}
				}
				if tc.loses {
					made.close()
				}
				if tc.back > 0 {
					time.AfterFunc(tc.back, func() {
						rf.mu.Lock()
						rf.threads = []string{remoteRaw} // not before: the other connection looks now and then
						rf.mu.Unlock()
						n.ensureCodexRemote(t.Context(), own)
					})
				}
			})
			s, err := n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", []string{"codex"}, modelExecution{Model: "example"}, "Review the change.", "w1", "", "")
			took, sent := time.Since(typed), 0
			for _, turn := range rf.sent("turn/start") {
				if turn["input"].([]any)[0].(map[string]any)["text"] == "Review the change." {
					sent++
				}
			}
			if tc.over == "" || tc.over == "none of them" { // with several there is nothing to wait for
				// The thread has no rollout here, so nobody can tell whether it was used: it stays, and is named.
				if rpcCode(err) != proto.CodeAgentStartStalled || !strings.Contains(err.Error(), remoteRaw) || sent != 0 || (took < wait) != (tc.over != "") {
					t.Fatalf("refused with %v after %v; the message went in %d times", err, took, sent)
				}
				return
			}
			if err != nil || s.SessionID != remoteRaw || sent != 1 || took < tc.back+tc.slow {
				t.Fatalf("started = %+v, %v after %v; the message went in %d times", s, err, took, sent)
			}
			other.mu.Lock()
			joined := other.threads[remoteRaw].joined // a connection joins the thread it sends to
			other.mu.Unlock()
			if joined != (tc.over == "other") {
				t.Fatalf("the message went over the other connection: %v", joined)
			}
		})
	}
}

// refuseFirstMessages has Codex make the threads ids, one after the other, and refuse every message to them.
func refuseFirstMessages(t *testing.T, n *Node, rf *remoteFixture, cwd string, ids ...string) {
	home, made, starts := n.codexHome(), rf.response, 0
	rf.mu.Lock()
	defer rf.mu.Unlock()
	rf.reject, rf.rejectCode = "turn/start", -32602
	rf.archive = func(method, thread string) { moveCodexRollout(t, home, thread, method == "thread/archive") }
	rf.response = func(method string, p map[string]any) (any, bool) {
		if method == "thread/turns/list" { // as Codex 0.177.4 says of a thread that never had a message
			return &nodekit.CodexError{Code: -32600, Message: "thread is not materialized yet; thread/turns/list is unavailable before first user message"}, true
		}
		out, ok := made(method, p)
		if method == "thread/start" {
			id, now := ids[starts], time.Now()
			starts++
			writeRollout(t, n.home, id, cwd, now, now)
			out.(map[string]any)["thread"] = map[string]any{"id": id, "path": rolloutPath(home, id)}
		}
		return out, ok
	}
}

// A start whose first message is refused leaves nothing behind that nobody looks after: a thread nobody has used is
// closed and archived, and starting again leaves one session. Whatever else it may be stays, and the refusal names it.
func TestCodexStartRefusedItsFirstMessageLeavesNothing(t *testing.T) {
	const second = "01a19a00-0000-7000-8000-0000000000b2"
	hasTurn := func(_ *testing.T, _ *fakeHerdr, rf *remoteFixture, _ string) {
		before := rf.response
		rf.response = func(method string, p map[string]any) (any, bool) {
			if method == "thread/turns/list" {
				return map[string]any{"data": []any{map[string]any{"id": "turn-0", "status": "completed"}}}, true
			}
			return before(method, p)
		}
	}
	stuck := func(_ *testing.T, f *fakeHerdr, _ *remoteFixture, _ string) {
		f.reply("tab.close", herdrFail{Code: "unavailable", Message: "terminal unavailable"})
	}
	for _, tc := range []struct {
		name   string
		before func(t *testing.T, f *fakeHerdr, rf *remoteFixture, rollout string) // the terminal is up, the message not sent
		code   string
		closes int  // how often the first start asked for its tab to be closed
		gone   bool // the first session is put away by the first start
		healed bool // the second start puts it away
	}{
		{"nobody has used it", nil, "codex_refused", 1, true, true},
		{"somebody wrote in it", func(t *testing.T, _ *fakeHerdr, _ *remoteFixture, rollout string) {
			appendLine(t, rollout, `{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"message","role":"user"}}`)
		}, proto.CodeAgentStartStalled, 0, false, false},
		{"its rollout is cut off", func(t *testing.T, _ *fakeHerdr, _ *remoteFixture, rollout string) {
			appendLine(t, rollout, `{"type":"event_`)
		}, proto.CodeAgentStartStalled, 0, false, false},
		{"Codex lists a turn that its rollout does not have", hasTurn, proto.CodeAgentStartStalled, 0, false, false},
		{"no connection lists it, and it has a turn", hasTurn, proto.CodeAgentStartStalled, 0, false, false},
		{"two connections list it, and it has a turn", hasTurn, proto.CodeAgentStartStalled, 0, false, false},
		{"two connections list it, and nobody has used it", nil, "codex_refused", 1, true, true},
		{"the connection that made it is gone", nil, proto.CodeAgentStartStalled, 0, false, false},
		{"Codex does not say whether it has a turn", func(_ *testing.T, _ *fakeHerdr, rf *remoteFixture, _ string) {
			rf.drop = "thread/turns/list"
		}, proto.CodeAgentStartStalled, 0, false, false},
		{"Codex cannot read its history", func(_ *testing.T, _ *fakeHerdr, rf *remoteFixture, _ string) {
			before := rf.response
			rf.response = func(method string, p map[string]any) (any, bool) {
				if method == "thread/turns/list" { // as Codex 0.153.4 and 0.177.4 say of a history database that is broken
					return &nodekit.CodexError{Code: -32603, Message: "failed to list thread history: thread-store internal error"}, true
				}
				return before(method, p)
			}
		}, proto.CodeAgentStartStalled, 0, false, false},
		{"its tab cannot be closed", stuck, proto.CodeAgentStartStalled, 1, false, true},
		{"its tab cannot be closed, and Codex does not archive it either", stuck, proto.CodeAgentStartStalled, 1, false, false},
		{"its tab cannot be closed, and somebody writes in it later", stuck, proto.CodeAgentStartStalled, 1, false, false},
		{"its tab cannot be closed, and it is being restarted later", stuck, proto.CodeAgentStartStalled, 1, false, false},
		{"Codex does not archive it", func(_ *testing.T, _ *fakeHerdr, rf *remoteFixture, _ string) {
			rf.archive, rf.drop = nil, "thread/archive"
		}, "codex_refused", 1, false, false},
		{"the message may have gone in", func(_ *testing.T, _ *fakeHerdr, rf *remoteFixture, _ string) { rf.reject, rf.hangup = "", "turn/start" }, "", 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codexstart.SetFirstSendWaitForTest(t, time.Second)
			n, f, cwd, rf, _ := codexStartSettingsFixture(t)
			home := n.codexHome()
			refuseFirstMessages(t, n, rf, cwd, remoteRaw, second)
			made := n.codexSharedRemoteIn(home, nil)
			if strings.HasPrefix(tc.name, "two connections") {
				connectRemoteFixture(t, n, home, "again", remoteRaw)
			}
			f.after(func(c herdrCall) {
				if c.Method != "pane.send_input" || !strings.Contains(str(c.Params["text"]), "codex-start") || len(f.trace("tab.create")) != 1 {
					return
				}
				if strings.HasPrefix(tc.name, "no connection") {
					made.mu.Lock()
					delete(made.threads, remoteRaw)
					made.mu.Unlock()
				} else if strings.HasPrefix(tc.name, "the connection") {
					made.close()
				}
				if tc.before != nil {
					rf.mu.Lock()
					defer rf.mu.Unlock()
					tc.before(t, f, rf, rolloutPath(home, remoteRaw))
				}
			})
			start := func() (*proto.Session, error) {
				return n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", []string{"codex"}, modelExecution{Model: "example"}, "Review the change.", "w1", "", "")
			}
			_, err := start()
			if tc.code == "" {
				if code, data := refusalOf(t, err); data["delivered"] != deliveredUnknown {
					t.Fatalf("answered %s %v: %v", code, data, err)
				}
			} else if named := strings.Contains(fmt.Sprint(err), remoteRaw); rpcCode(err) != tc.code || named != (tc.code == proto.CodeAgentStartStalled) {
				t.Fatalf("refused with %s, the session named %v: %v", rpcCode(err), named, err)
			}
			if closes := len(f.trace("tab.close")); archiveIn(t, home, remoteRaw) != tc.gone || closes != tc.closes {
				t.Fatalf("archived %v after %d tries to close its tab", archiveIn(t, home, remoteRaw), closes)
			}
			if strings.HasSuffix(tc.name, "restarted later") { // Clear Context holds it, and starts Codex again in its folder
				defer n.execution().Writes().Take(remoteRaw)()
			} else if strings.HasSuffix(tc.name, "later") {
				appendLine(t, rolloutPath(home, remoteRaw), `{"timestamp":"2026-01-01T00:00:01Z","type":"response_item","payload":{"type":"message","role":"user"}}`)
			}
			f.reply("tab.close", map[string]any{"type": "ok"})
			rf.mu.Lock()
			unanswered := strings.HasSuffix(tc.name, "archive it either")
			if rf.reject, rf.hangup, rf.drop = "", "", ""; unanswered {
				rf.archive, rf.drop = nil, "thread/archive"
			}
			rf.mu.Unlock()
			if tc.code == "" || strings.HasPrefix(tc.name, "the connection") {
				return // its connection is gone, and nobody starts it again by itself
			}
			s, err := start()
			if err != nil || s.SessionID != second || archiveIn(t, home, second) || archiveIn(t, home, remoteRaw) != tc.healed {
				t.Fatalf("started again: %+v, %v; the first session archived %v", s, err, archiveIn(t, home, remoteRaw))
			}
			hidden := func() bool { made.mu.Lock(); defer made.mu.Unlock(); return !made.discardedStarts[remoteRaw].IsZero() }()
			want := tc.closes
			if tc.healed && !tc.gone || unanswered {
				want++
			}
			if closes := len(f.trace("tab.close")); closes != want || len(n.codexAbandoned) != 0 || hidden != (tc.healed || tc.code == "codex_refused" || unanswered) {
				t.Fatalf("%d tries to close a tab, want %d; still to close: %v; the first thread is kept out of the list: %v", closes, want, n.codexAbandoned, hidden)
			}
		})
	}
}
