//go:build !node_shard || node_runtime

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCustomCwdRuntimeAssistantCommandGateAndBypass(t *testing.T) {
	oldCtx := larkContextFromCLI
	larkContextFromCLI = func(context.Context, *Node, proto.AssistantLark, larkCall) larkCardContext {
		return larkCardContext{}
	}
	t.Cleanup(func() { larkContextFromCLI = oldCtx })

	for _, tc := range []struct {
		name     string
		launcher string
		hello    func() map[string]any
		sid      string
	}{
		{
			name:     "antigravity runtime",
			launcher: agyAgent,
			hello: func() map[string]any {
				h := agyCompanionHello()
				h["caps"].(map[string]any)["assistant_environment"] = true
				return h
			},
			sid: "agy-11111111-2222-4333-8444-666666666666",
		},
		{
			name:     "generic assistant runtime",
			launcher: "dsh",
			hello: func() map[string]any {
				h := assistantRuntimeHello()
				h["caps"].(map[string]any)["assistant_environment"] = true
				return h
			},
			sid: "session-custom-cwd-1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			t.Cleanup(func() { n.gates().close() })
			assistantHub(hub)
			_ = prepareRuntimeAssistantEnvironment(t, n, false)
			n.mu.Lock()
			n.editPolicy(func(c *proto.AssistantLark) {
				c.Gates[0].Rules = []proto.LarkRule{
					{Method: "GET", Path: "/**", Action: "allow"},
					{Method: "DELETE", Path: "/forbidden", Action: "deny"},
				}
			})
			n.mu.Unlock()

			customCwd := filepath.Join(t.TempDir(), "custom-workdir")
			if err := os.MkdirAll(customCwd, 0o700); err != nil {
				t.Fatal(err)
			}
			if identity.IsAssistantDir(customCwd) {
				t.Fatalf("customCwd %q must not match IsAssistantDir", customCwd)
			}

			host := dialRuntime(t, n, tc.hello())
			host.mu.Lock()
			host.answer = func(method string, _ json.RawMessage) (any, error) {
				switch method {
				case "session.start":
					return map[string]any{"session": proto.Session{
						SessionID:      tc.sid,
						Cwd:            customCwd,
						Status:         proto.StatusIdle,
						PermissionMode: proto.ModeBypass,
					}}, nil
				case "session.fork":
					return map[string]any{
						"session_id": tc.sid + "-fork",
						"session": proto.Session{
							SessionID:      tc.sid + "-fork",
							Cwd:            customCwd,
							Status:         proto.StatusIdle,
							PermissionMode: proto.ModeBypass,
						},
					}, nil
				}
				return map[string]bool{"ok": true}, nil
			}
			host.mu.Unlock()

			if _, err := nodeCall(t, n, "assistant.send", map[string]any{
				"launcher":        tc.launcher,
				"cwd":             customCwd,
				"text":            "Run scheduled check",
				"permission_mode": proto.ModeBypass,
				"task_execution":  true,
			}); err != nil {
				t.Fatalf("assistant.send failed: %v", err)
			}

			st, ok := n.state.get(tc.sid)
			if !ok || !st.RuntimeAssistant {
				t.Fatalf("state for %s = (%+v, %v), want RuntimeAssistant=true", tc.sid, st, ok)
			}
			if !n.isAssistantSession(tc.sid) {
				t.Fatalf("isAssistantSession(%q) = false, want true", tc.sid)
			}
			if !n.runtimeAssistant(tc.sid) {
				t.Fatalf("runtimeAssistant(%q) = false, want true", tc.sid)
			}

			// Persisted RuntimeAssistant survives partial put and state.load merge.
			n.state.put(tc.sid, sessionState{Launcher: tc.launcher, Cwd: customCwd, AppMode: proto.ModeBypass})
			if stAfter, _ := n.state.get(tc.sid); !stAfter.RuntimeAssistant {
				t.Fatalf("stateFile.put cleared RuntimeAssistant: %+v", stAfter)
			}
			reloaded := newState()
			reloaded.put(tc.sid, sessionState{Launcher: tc.launcher, Cwd: customCwd})
			reloaded.merge(map[string]sessionState{tc.sid: {Launcher: tc.launcher, Cwd: customCwd, RuntimeAssistant: true}})
			if stMerged, _ := reloaded.get(tc.sid); !stMerged.RuntimeAssistant {
				t.Fatalf("stateFile.merge dropped RuntimeAssistant: %+v", stMerged)
			}

			ask := func(t *testing.T, sid, command string) (proto.Resolution, []proto.Interaction) {
				t.Helper()
				hub.mu.Lock()
				hub.asked = nil
				hub.mu.Unlock()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				ix := map[string]any{
					"kind":            proto.IxPermission,
					"session_id":      sid,
					"cwd":             customCwd,
					"tool_name":       "Bash",
					"tool_use_id":     t.Name(),
					"permission_mode": proto.ModeBypass,
					"tool_input":      map[string]string{"command": command},
				}
				var res proto.Resolution
				if err := host.peer.Call(ctx, "interaction.create", map[string]any{"interaction": ix}, &res); err != nil {
					t.Fatal(err)
				}
				hub.mu.Lock()
				asked := append([]proto.Interaction(nil), hub.asked...)
				hub.mu.Unlock()
				return res, asked
			}

			t.Run("read-only bash auto-allows without approval card in bypass mode", func(t *testing.T) {
				res, asked := ask(t, tc.sid, "git status --short")
				if len(asked) != 0 {
					t.Fatalf("got %d approval cards for read-only command, want 0 (res=%+v)", len(asked), res)
				}
				if res.Allow == nil || !*res.Allow {
					t.Fatalf("resolution = %+v, want allow", res)
				}
			})

			// Full access auto-allows ordinary writes (#25228), but an owner-identity message send is the
			// absolute per-use red line and still raises its confirmation card (#28424).
			t.Run("owner message send still asks in bypass mode", func(t *testing.T) {
				res, asked := ask(t, tc.sid, `ex POST /conversations/example/messages '{"text":"hello"}'`)
				if len(asked) != 1 {
					t.Fatalf("got %d approval cards for owner send (res=%+v), want exactly one confirmation", len(asked), res)
				}
				if !asked[0].OutwardWrite {
					t.Fatalf("owner send card must be marked outward write: %+v", asked[0])
				}
			})

			t.Run("denied gate rule is still blocked", func(t *testing.T) {
				res, asked := ask(t, tc.sid, `ex DELETE /forbidden`)
				if len(asked) != 0 {
					t.Fatalf("got %d approval cards for denied rule, want 0", len(asked))
				}
				if res.Allow == nil || *res.Allow || res.Reason != "gate_rule" {
					t.Fatalf("resolution = %+v, want deny with reason gate_rule", res)
				}
			})

			t.Run("runtime child inherits parent assistant identity for command gate", func(t *testing.T) {
				childSID := tc.sid + "@child-1"
				res, asked := ask(t, childSID, "ls -la")
				if len(asked) != 0 || res.Allow == nil || !*res.Allow {
					t.Fatalf("child read-only bash = (%+v, cards=%d), want auto-allow without card", res, len(asked))
				}
			})

			t.Run("forked custom-cwd runtime assistant preserves RuntimeAssistant identity", func(t *testing.T) {
				row, owner, ok := n.runtimes.rowOf(tc.sid)
				if !ok || owner == nil {
					t.Fatalf("missing runtime row for %s", tc.sid)
				}
				forkID, err := n.forkOnRuntime(context.Background(), owner, row, "")
				if err != nil {
					t.Fatalf("forkOnRuntime failed: %v", err)
				}
				forkState, ok := n.state.get(forkID)
				if !ok || !forkState.RuntimeAssistant {
					t.Fatalf("forked state = (%+v, %v), want RuntimeAssistant=true", forkState, ok)
				}
				if !n.isAssistantSession(forkID) || !n.runtimeAssistant(forkID) {
					t.Fatalf("forked session %q lost assistant identity", forkID)
				}
			})
		})
	}
}

func TestCustomCwdRuntimeAssistantMCPIdentity(t *testing.T) {
	n, hub := runtimeNode(t)
	calls := assistantHub(hub)

	customCwd := filepath.Join(t.TempDir(), "custom-workdir")
	if identity.IsAssistantDir(customCwd) {
		t.Fatalf("customCwd %q must not match IsAssistantDir", customCwd)
	}

	const asstSID = "agy-custom-cwd-mcp-1"
	n.state.put(asstSID, sessionState{
		Launcher:         agyAgent,
		Cwd:              customCwd,
		Origin:           "user",
		OriginKnown:      true,
		RuntimeAssistant: true,
	})

	h := n.runtimes.add(nil)
	h.ready = true
	h.hello.Runtime = agyRuntimeID
	h.hello.Agent = agyAgent
	h.hello.Caps.Assistant = true
	h.pid = 100
	n.runtimes.setSessions(h, []proto.Session{
		{SessionID: asstSID, Agent: agyAgent, Cwd: customCwd, Status: proto.StatusIdle},
	})

	parents := map[int]int{300: 200, 200: 100, 100: 1}
	parent := func(pid int) (int, error) {
		if p, ok := parents[pid]; ok {
			return p, nil
		}
		return 0, os.ErrNotExist
	}

	// Process tree path (runtime -> worker -> MCP server).
	gotID, gotRT, ok := n.mcpAssistantOf(300, nil, parent, asstSID)
	if !ok || gotRT != h || gotID != asstSID {
		t.Fatalf("mcpAssistantOf(runtime tree) = (%q, %v, %v), want (%q, h, true)", gotID, gotRT, ok, asstSID)
	}

	// Verified runtime worker force-binding path (even if caller supplies a different session_id).
	h.mu.Lock()
	h.assistantPIDs = map[string]int{asstSID: 200}
	h.mu.Unlock()
	gotID, gotRT, ok = n.mcpAssistantOf(300, nil, parent, "agy-other-session")
	if !ok || gotRT != h || gotID != asstSID {
		t.Fatalf("mcpAssistantOf(worker lineage) = (%q, %v, %v), want (%q, h, true)", gotID, gotRT, ok, asstSID)
	}

	// Fallback path where OS peer PID is unavailable (errNoPeer).
	gotID, gotRT, ok = n.mcpAssistantOf(0, errNoPeer, parent, asstSID)
	if !ok || gotRT != h || gotID != asstSID {
		t.Fatalf("mcpAssistantOf(errNoPeer) = (%q, %v, %v), want (%q, h, true)", gotID, gotRT, ok, asstSID)
	}

	// Runtime socket mcp.call also preserves assistant=true for custom-cwd runtime assistants.
	host := dialRuntime(t, n, agyCompanionHello())
	const liveSID = "agy-custom-cwd-sock-1"
	n.state.put(liveSID, sessionState{
		Launcher:         agyAgent,
		Cwd:              customCwd,
		Origin:           "user",
		OriginKnown:      true,
		RuntimeAssistant: true,
	})
	if err := host.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{
		{SessionID: liveSID, Agent: agyAgent, Cwd: customCwd, Status: proto.StatusIdle},
	}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "live custom-cwd session listed", func() bool {
		_, _, ok := n.runtimes.rowOf(liveSID)
		return ok
	})
	var res proto.ToolResult
	if err := host.peer.Call(context.Background(), "mcp.call", map[string]any{
		"session_id": liveSID,
		"assistant":  true,
		"name":       "ask_user",
		"args":       map[string]any{},
	}, &res); err != nil || res.IsError {
		t.Fatalf("runtime socket mcp.call failed: res=%+v err=%v", res, err)
	}
	calls.mu.Lock()
	defer calls.mu.Unlock()
	if len(calls.calls) != 1 {
		t.Fatalf("hub received %d mcp.call requests, want 1", len(calls.calls))
	}
	var forwarded map[string]any
	if err := json.Unmarshal(calls.calls[0], &forwarded); err != nil {
		t.Fatal(err)
	}
	if forwarded["assistant"] != true || forwarded["session_id"] != liveSID {
		t.Fatalf("forwarded mcp.call = %s, want assistant=true session_id=%s", calls.calls[0], liveSID)
	}
}

func TestRuntimeAssistantIdentitySecurityBoundaries(t *testing.T) {
	oldCtx := larkContextFromCLI
	larkContextFromCLI = func(context.Context, *Node, proto.AssistantLark, larkCall) larkCardContext {
		return larkCardContext{}
	}
	t.Cleanup(func() { larkContextFromCLI = oldCtx })

	n, hub := runtimeNode(t)
	t.Cleanup(func() { n.gates().close() })
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	_ = prepareRuntimeAssistantEnvironment(t, n, false)
	n.mu.Lock()
	n.editPolicy(func(c *proto.AssistantLark) {
		c.Gates[0].Rules = []proto.LarkRule{
			{Method: "GET", Path: "/**", Action: "allow"},
			{Method: "DELETE", Path: "/forbidden", Action: "deny"},
		}
	})
	n.mu.Unlock()

	customCwd := filepath.Join(t.TempDir(), "custom-workdir")
	if err := os.MkdirAll(customCwd, 0o700); err != nil {
		t.Fatal(err)
	}

	hello := agyCompanionHello()
	hello["caps"].(map[string]any)["assistant_environment"] = true
	fr := dialRuntime(t, n, hello)
	var conn *runtimeConn
	waitFor(t, "agy runtime ready", func() bool {
		conn = n.runtimeOf(agyAgent)
		return conn != nil && conn.ready
	})
	conn.mu.Lock()
	conn.pid = 100
	conn.mu.Unlock()

	const (
		regularAgentSID = "agy-regular-agent-1"
		livePaneSID     = "agy-live-pane-1"
		statePaneSID    = "agy-state-pane-1"
		taskOnlySID     = "agy-task-only-1"
		extGuestSID     = "agy-ext-guest-1"
		rtGuestSID      = "agy-rt-guest-1"
		inboxSID        = "agy-inbox-custom-1"
	)

	n.state.put(regularAgentSID, sessionState{Launcher: agyAgent, Cwd: customCwd})
	n.state.put(livePaneSID, sessionState{Launcher: agyAgent, Cwd: customCwd, RuntimeAssistant: true})
	n.mu.Lock()
	n.agents[livePaneSID] = host.Agent{PaneID: "w1:p1", Cwd: customCwd}
	n.mu.Unlock()
	n.state.put(statePaneSID, sessionState{Launcher: agyAgent, Cwd: customCwd, Pane: "w1:p2", RuntimeAssistant: true})
	n.state.put(taskOnlySID, sessionState{Launcher: agyAgent, Cwd: customCwd, TaskExecution: true})
	n.state.put(extGuestSID, sessionState{Launcher: agyAgent, Cwd: customCwd, Guest: []string{"agent_read"}})
	n.state.put(rtGuestSID, sessionState{Launcher: agyAgent, Cwd: customCwd, Guest: []string{"agent_read"}, RuntimeAssistant: true})
	n.state.put(inboxSID, sessionState{Launcher: agyAgent, Cwd: customCwd, AppMode: proto.ModeDefault, Origin: originInbox, OriginKnown: true, RuntimeAssistant: true})
	n.noteModes(regularAgentSID, proto.ModeBypass, "")
	n.noteModes(rtGuestSID, proto.ModeBypass, "")
	n.noteModes(inboxSID, proto.ModeDefault, "")

	if err := fr.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{
		{SessionID: regularAgentSID, Agent: agyAgent, Cwd: customCwd, Status: proto.StatusIdle, PermissionMode: proto.ModeBypass},
		{SessionID: livePaneSID, Agent: agyAgent, Cwd: customCwd, Status: proto.StatusIdle, PermissionMode: proto.ModeBypass},
		{SessionID: statePaneSID, Agent: agyAgent, Cwd: customCwd, Status: proto.StatusIdle, PermissionMode: proto.ModeBypass},
		{SessionID: taskOnlySID, Agent: agyAgent, Cwd: customCwd, Status: proto.StatusIdle, PermissionMode: proto.ModeBypass},
		{SessionID: extGuestSID, Agent: agyAgent, Cwd: customCwd, Status: proto.StatusIdle, PermissionMode: proto.ModeBypass},
		{SessionID: rtGuestSID, Agent: agyAgent, Cwd: customCwd, Status: proto.StatusIdle, PermissionMode: proto.ModeBypass},
		{SessionID: inboxSID, Agent: agyAgent, Cwd: customCwd, Status: proto.StatusIdle, PermissionMode: proto.ModeDefault},
	}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "all security fixture sessions listed", func() bool {
		for _, id := range []string{regularAgentSID, livePaneSID, statePaneSID, taskOnlySID, extGuestSID, rtGuestSID, inboxSID} {
			if _, _, ok := n.runtimes.rowOf(id); !ok {
				return false
			}
		}
		return true
	})

	parents := map[int]int{300: 200, 200: 100, 100: 1}
	parent := func(pid int) (int, error) {
		if p, ok := parents[pid]; ok {
			return p, nil
		}
		return 0, os.ErrNotExist
	}

	for _, tc := range []struct {
		name string
		sid  string
	}{
		{"regular coding agent", regularAgentSID},
		{"interactive terminal live PaneID", livePaneSID},
		{"persisted terminal Pane", statePaneSID},
		{"non-assistant TaskExecution only", taskOnlySID},
		{"non-runtime extension guest", extGuestSID},
	} {
		t.Run(tc.name+" must not elevate to assistant", func(t *testing.T) {
			if n.isAssistantSession(tc.sid) {
				t.Fatalf("isAssistantSession(%q) = true, want false", tc.sid)
			}
			if n.runtimeAssistant(tc.sid) {
				t.Fatalf("runtimeAssistant(%q) = true, want false", tc.sid)
			}
			if gotID, gotRT, ok := n.mcpAssistantOf(300, nil, parent, tc.sid); ok || gotID != "" || gotRT != nil {
				t.Fatalf("mcpAssistantOf(%q) = (%q, %v, %v), want denied", tc.sid, gotID, gotRT, ok)
			}
			if gotID, gotRT, ok := n.mcpAssistantOf(0, errNoPeer, parent, tc.sid); ok || gotID != "" || gotRT != nil {
				t.Fatalf("mcpAssistantOf(errNoPeer, %q) = (%q, %v, %v), want denied", tc.sid, gotID, gotRT, ok)
			}
		})
	}

	askBash := func(t *testing.T, sid, mode, command string) (proto.Resolution, []proto.Interaction) {
		t.Helper()
		hub.mu.Lock()
		hub.asked = nil
		hub.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var res proto.Resolution
		if err := fr.peer.Call(ctx, "interaction.create", map[string]any{
			"interaction": map[string]any{
				"kind":            proto.IxPermission,
				"session_id":      sid,
				"cwd":             customCwd,
				"tool_name":       "Bash",
				"tool_use_id":     t.Name(),
				"permission_mode": mode,
				"tool_input":      map[string]string{"command": command},
			},
		}, &res); err != nil {
			t.Fatal(err)
		}
		hub.mu.Lock()
		asked := append([]proto.Interaction(nil), hub.asked...)
		hub.mu.Unlock()
		return res, asked
	}

	t.Run("regular agent bash in bypass mode still requires approval card", func(t *testing.T) {
		_, asked := askBash(t, regularAgentSID, proto.ModeBypass, "git status")
		if len(asked) != 1 {
			t.Fatalf("regular agent got %d approval cards, want 1", len(asked))
		}
	})

	t.Run("runtime guest enforces gate deny rules, never auto-allows bash or gate reads, and denies non-guest MCP tools", func(t *testing.T) {
		for _, cmd := range []string{"ex DELETE /forbidden", "cat /proc/1/environ"} {
			res, asked := askBash(t, rtGuestSID, proto.ModeBypass, cmd)
			if len(asked) != 0 {
				t.Fatalf("runtime guest denied command %q got %d approval cards, want 0 (res=%+v)", cmd, len(asked), res)
			}
			if res.Allow == nil || *res.Allow || res.Reason != "gate_rule" {
				t.Fatalf("runtime guest denied command %q resolution = %+v, want hard deny gate_rule", cmd, res)
			}
		}
		for _, cmd := range []string{"git status", "ex GET /me", `ex POST /conversations/example/messages '{"text":"hi"}'`} {
			_, asked := askBash(t, rtGuestSID, proto.ModeBypass, cmd)
			if len(asked) != 1 {
				t.Fatalf("runtime guest command %q got %d approval cards, want 1", cmd, len(asked))
			}
		}
		var denied proto.ToolResult
		if err := fr.peer.Call(context.Background(), "mcp.call", map[string]any{
			"session_id": rtGuestSID,
			"assistant":  true,
			"name":       "todo_create",
			"args":       map[string]any{},
		}, &denied); err != nil || !denied.IsError {
			t.Fatalf("runtime guest calling non-guest tool todo_create = (%+v, %v), want error", denied, err)
		}
	})

	t.Run("custom-cwd inbox runtime session keeps secret-read deny and refuses bypass escalation", func(t *testing.T) {
		secretFile := filepath.Join(n.dir, "hub.json")
		if err := os.MkdirAll(n.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(secretFile, []byte(`{"token":"example"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var secretRes proto.Resolution
		if err := fr.peer.Call(ctx, "interaction.create", map[string]any{
			"interaction": map[string]any{
				"kind":        proto.IxPermission,
				"session_id":  inboxSID,
				"cwd":         customCwd,
				"tool_name":   "Read",
				"tool_use_id": "inbox-secret-read",
				"tool_input":  map[string]string{"file_path": secretFile},
			},
		}, &secretRes); err != nil {
			t.Fatal(err)
		}
		if secretRes.Allow == nil || *secretRes.Allow || secretRes.Reason != "inbox_secret_deny" {
			t.Fatalf("inbox secret read resolution = %+v, want deny inbox_secret_deny", secretRes)
		}

		// Stale request permission_mode=bypassPermissions must not auto-allow inbox bash.
		_, asked := askBash(t, inboxSID, proto.ModeBypass, "git status")
		if len(asked) != 1 {
			t.Fatalf("inbox bash with bypass request mode got %d cards, want 1", len(asked))
		}

		// Outbound write on inbox is denied without opening a card.
		outRes, outAsked := askBash(t, inboxSID, proto.ModeDefault, `ex POST /conversations/example/messages '{"text":"hi"}'`)
		if len(outAsked) != 0 || outRes.Allow == nil || *outRes.Allow || !strings.Contains(outRes.Message, "Inbox") {
			t.Fatalf("inbox outbound write = (%+v, cards=%d), want Inbox refusal without card", outRes, len(outAsked))
		}
	})
}
