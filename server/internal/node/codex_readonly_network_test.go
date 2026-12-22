//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

var codexCapabilityCases = []struct {
	mode          string
	level         codexCapability
	readOnly      bool
	approval      string
	threadSandbox string
	turnType      string
	network       bool
	wantRoots     bool
}{
	{"readonly", codexCapReadOnly, true, "never", "read-only", "readOnly", true, false},
	{"read-only", codexCapReadOnly, true, "never", "read-only", "readOnly", true, false},
	{proto.ModePlan, codexCapReadOnly, true, "never", "read-only", "readOnly", true, false},
	{"workspace", codexCapWorkspace, false, "on-request", "workspace-write", "workspaceWrite", false, true},
	{"auto", codexCapWorkspace, false, "on-request", "workspace-write", "workspaceWrite", false, true},
	{proto.ModeDefault, codexCapWorkspace, false, "untrusted", "workspace-write", "workspaceWrite", true, true},
	{"acceptEdits", codexCapWorkspace, false, "untrusted", "workspace-write", "workspaceWrite", true, true},
	{"full", codexCapFull, false, "never", "danger-full-access", "dangerFullAccess", false, false},
	{proto.ModeBypass, codexCapFull, false, "never", "danger-full-access", "dangerFullAccess", false, false},
}

func TestCodexCapabilityMappingCoversUnifiedAndLegacyModes(t *testing.T) {
	memDir := filepath.Join(t.TempDir(), "memory")
	for _, tc := range codexCapabilityCases {
		t.Run(tc.mode, func(t *testing.T) {
			level, ok := codexCapabilityOfMode(tc.mode)
			if !ok || level != tc.level {
				t.Fatalf("codexCapabilityOfMode(%q) = (%q, %v), want (%q, true)", tc.mode, level.Name(), ok, tc.level.Name())
			}
			if got := codexModeIsReadOnly(tc.mode); got != tc.readOnly {
				t.Fatalf("codexModeIsReadOnly(%q) = %v, want %v", tc.mode, got, tc.readOnly)
			}
			approval, sandbox := codexPolicy(tc.mode)
			if approval != tc.approval || sandbox != tc.threadSandbox {
				t.Fatalf("codexPolicy(%q) = (%q, %q), want (%q, %q)", tc.mode, approval, sandbox, tc.approval, tc.threadSandbox)
			}
			policy := codexSandboxPolicy(tc.mode, memDir)
			if policy["type"] != tc.turnType {
				t.Fatalf("sandboxPolicy type = %v, want %q", policy["type"], tc.turnType)
			}
			if tc.turnType != "dangerFullAccess" && policy["networkAccess"] != tc.network {
				t.Fatalf("sandboxPolicy networkAccess = %v, want %v", policy["networkAccess"], tc.network)
			}
			roots, hasRoots := policy["writableRoots"]
			if tc.wantRoots {
				if !hasRoots || !reflect.DeepEqual(roots, []string{memDir}) {
					t.Fatalf("sandboxPolicy writableRoots = %v (present=%v), want [%s]", roots, hasRoots, memDir)
				}
			} else if hasRoots {
				t.Fatalf("sandboxPolicy unexpectedly carried writableRoots: %v", roots)
			}
		})
	}

	if _, ok := codexCapabilityOfMode("unknown-mode"); ok || codexModeIsReadOnly("unknown-mode") {
		t.Fatal("unknown mode matched a capability")
	}

	wantCLI := []string{
		"-c", `sandbox_mode="read-only"`,
		"-c", `default_permissions="persona_readonly_network"`,
		"-c", `permissions.persona_readonly_network.extends=":read-only"`,
		"-c", `permissions.persona_readonly_network.network.enabled=true`,
		"--ask-for-approval", "never",
	}
	if got := codexCapabilitySpecFor(codexCapReadOnly).cliReadOnlyArgs(); !slices.Equal(got, wantCLI) {
		t.Fatalf("cliReadOnlyArgs() = %q, want %q", got, wantCLI)
	}

	n := codexTestNode(t)
	for _, mode := range []string{"readonly", "read-only", proto.ModePlan} {
		got, err := n.codexReadonlyArgs("codex", []string{"codex"}, mode)
		if err != nil || !slices.Equal(got, append([]string{"codex"}, wantCLI...)) {
			t.Fatalf("codexReadonlyArgs(%q) = (%q, %v)", mode, got, err)
		}
	}
	for _, mode := range []string{"workspace", "full", proto.ModeDefault} {
		got, err := n.codexReadonlyArgs("codex", []string{"codex"}, mode)
		if err != nil || !slices.Equal(got, []string{"codex"}) {
			t.Fatalf("codexReadonlyArgs(%q) mutated non-readonly args: (%q, %v)", mode, got, err)
		}
	}
}

func TestCodexReadOnlyThreadPayloadAndReporting(t *testing.T) {
	checkTurn := func(t *testing.T, f *fakeAppServer, mode, memDir string) {
		t.Helper()
		var turn map[string]any
		if err := json.Unmarshal(f.sent("turn/start")[0].Params, &turn); err != nil {
			t.Fatal(err)
		}
		approval, _ := codexPolicy(mode)
		got, _ := json.Marshal(turn["sandboxPolicy"])
		want, _ := json.Marshal(codexSandboxPolicy(mode, memDir))
		if turn["approvalPolicy"] != approval || string(got) != string(want) {
			t.Fatalf("turn=%v want %s %s", turn, approval, want)
		}
	}
	for _, tc := range codexCapabilityCases {
		t.Run(tc.mode, func(t *testing.T) {
			for _, method := range []string{"thread/start", "thread/resume"} {
				resume := method == "thread/resume"
				n := codexTestNode(t)
				fh := withFakeHub(t, n)
				cwd := t.TempDir()
				n.noteModes(testThread, tc.mode, "")
				p, c, f := newFakeCodex(t, n, cwd)
				p.id = testThread
				p.model.Strict, p.model.Source.Role, p.model.Source.Routine = true, "routine", "job"
				p.codexRoutine = p.model.codexRoutineScope(tc.mode)
				c.memDir = filepath.Join(cwd, "memory")
				f.results[method] = map[string]any{"thread": map[string]any{"id": testThread}}
				if err := c.start(context.Background(), testThread, cwd, resume); err != nil {
					t.Fatal(err)
				}
				var start struct {
					ApprovalPolicy, Sandbox string
					Config                  map[string]any
				}
				if err := json.Unmarshal(f.sent(method)[0].Params, &start); err != nil {
					t.Fatal(err)
				}
				if (start.Config["mcp_servers.persona.tools.schedule_state_set.approval_mode"] == "approve") != tc.readOnly {
					t.Fatal("wrong scheduled result policy")
				}
				if start.ApprovalPolicy != tc.approval || start.Sandbox != tc.threadSandbox {
					t.Fatalf("%s: got %+v, want approval=%q sandbox=%q", method, start, tc.approval, tc.threadSandbox)
				}
				if err := c.deliver(context.Background(), "", "research the topic", nil); err != nil {
					t.Fatal(err)
				}
				checkTurn(t, f, tc.mode, c.memDir)
				if p.needsRestartFor("workspace") != tc.readOnly || p.needsRestartFor("readonly") == tc.readOnly {
					t.Fatal("incorrect restart decision at routine boundary")
				}
				if tc.readOnly && !resume {
					// Loopback reporting to Persona MCP succeeds unasked without raising a card.
					res := f.request(1, "mcpServer/elicitation/request", map[string]any{
						"threadId":        testThread,
						"turnId":          "turn-1",
						"serverName":      "persona",
						"mode":            "form",
						"message":         "Report progress?",
						"requestedSchema": map[string]any{"type": "object"},
						"_meta": map[string]any{
							"codex_approval_kind": "mcp_tool_call",
							"tool_params":         map[string]any{"kind": "progress"},
						},
					})
					if res["action"] != "accept" || len(fh.interactions()) != 0 {
						t.Fatalf("persona MCP report in %s mode: reply=%v cards=%d", tc.mode, res, len(fh.interactions()))
					}
					// File edits under memDir are NOT auto-accepted in read-only mode.
					deny := false
					fh.mu.Lock()
					fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &deny} }
					fh.mu.Unlock()
					memFile := filepath.Join(c.memDir, "MEMORY.md")
					f.push(map[string]any{
						"method": "item/started",
						"params": map[string]any{
							"threadId": testThread,
							"item": map[string]any{
								"type":    "fileChange",
								"id":      "fc-ro",
								"changes": []any{map[string]any{"path": memFile}},
							},
						},
					})
					waitFor(t, "read-only fileChange recorded", func() bool {
						c.mu.Lock()
						defer c.mu.Unlock()
						return len(c.files["fc-ro"]) == 1
					})
					fcRes := f.request(2, "item/fileChange/requestApproval", map[string]any{
						"threadId": testThread,
						"turnId":   "turn-1",
						"itemId":   "fc-ro",
					})
					if fcRes["decision"] != "decline" || len(fh.interactions()) != 1 {
						t.Fatalf("read-only fileChange auto-accepted or skipped guard: reply=%v cards=%d", fcRes, len(fh.interactions()))
					}
				}
				next := "readonly"
				if tc.readOnly {
					next = "workspace"
				}
				n.noteModes(testThread, next, "")
				if err := c.deliver(t.Context(), "", "next", nil); err != errAssistantOriginBusy || len(f.sent("turn/start")) != 1 || len(f.sent("turn/steer")) != 0 {
					t.Fatalf("stale routine server received a message: %v", err)
				}
			}
		})
	}

	t.Run("aside inherits permission modes", func(t *testing.T) {
		for _, mode := range []string{proto.ModeBypass, proto.ModeDefault, proto.ModePlan} {
			t.Run(mode, func(t *testing.T) {
				n := codexTestNode(t)
				withFakeHub(t, n)
				cwd := t.TempDir()
				p, c, f := newFakeCodex(t, n, cwd)
				p.origin = originAside
				n.state.put(p.id, sessionState{Origin: originAside, OriginKnown: true, AppMode: mode, AppModeExplicit: true})
				f.results["thread/start"] = map[string]any{"thread": map[string]any{"id": testThread}}
				if err := c.start(context.Background(), p.id, cwd, false); err != nil {
					t.Fatal(err)
				}
				var start struct{ ApprovalPolicy, Sandbox string }
				if err := json.Unmarshal(f.sent("thread/start")[0].Params, &start); err != nil {
					t.Fatal(err)
				}
				approval, sandbox := codexPolicy(mode)
				if start.ApprovalPolicy != approval || start.Sandbox != sandbox {
					t.Fatalf("thread start %+v want %s/%s", start, approval, sandbox)
				}
				// The normal startup path persists these settings under the new thread id before its first turn.
				n.state.put(c.p.id, sessionState{Origin: originAside, OriginKnown: true, AppMode: mode, AppModeExplicit: true})
				if err := c.deliver(context.Background(), "", "side question", nil); err != nil {
					t.Fatal(err)
				}
				checkTurn(t, f, mode, c.memDir)
			})
		}
	})
}

func TestCodexRemoteReadOnlyTurnAppliesNetworkedReadOnlySandbox(t *testing.T) {
	for _, mode := range []string{proto.ModePlan, "readonly", "read-only"} {
		t.Run(mode, func(t *testing.T) {
			n, _, f, _, id := codexRemoteAskFixture(t)
			n.state.put(id, sessionState{AppMode: mode})
			if err := n.sendCodex(t.Context(), id, "inspect the docs", nil); err != nil {
				t.Fatal(err)
			}
			turns := f.sent("turn/start")
			if len(turns) != 1 {
				t.Fatalf("turn/start count = %d, want 1", len(turns))
			}
			sb, ok := turns[0]["sandboxPolicy"].(map[string]any)
			if turns[0]["approvalPolicy"] != "never" || !ok || sb["type"] != "readOnly" || sb["networkAccess"] != true {
				t.Fatalf("remote readonly turn/start = %v", turns[0])
			}
			if _, hasRoots := sb["writableRoots"]; hasRoots {
				t.Fatalf("remote readonly turn/start carried writableRoots: %v", sb)
			}
		})
	}

	t.Run("non-readonly remote session keeps default turn parameters", func(t *testing.T) {
		n, _, f, _, id := codexRemoteAskFixture(t)
		n.state.put(id, sessionState{AppMode: proto.ModeDefault})
		if err := n.sendCodex(t.Context(), id, "regular turn", nil); err != nil {
			t.Fatal(err)
		}
		turns := f.sent("turn/start")
		if len(turns) != 1 {
			t.Fatalf("turn/start count = %d, want 1", len(turns))
		}
		if _, hasPolicy := turns[0]["sandboxPolicy"]; hasPolicy {
			t.Fatalf("non-readonly turn unexpectedly overrode sandboxPolicy: %v", turns[0])
		}
		if _, hasApproval := turns[0]["approvalPolicy"]; hasApproval {
			t.Fatalf("non-readonly turn unexpectedly overrode approvalPolicy: %v", turns[0])
		}
	})

	t.Run("plan revision keeps networked readonly sandbox", func(t *testing.T) {
		n, hub, f, c, id := codexRemoteAskFixture(t)
		n.state.put(id, sessionState{AppMode: proto.ModePlan, PlanThen: proto.ModeDefault})
		no := false
		answers := make(chan proto.Resolution, 1)
		t.Cleanup(func() { close(answers) })
		hub.mu.Lock()
		hub.answer = func(proto.Interaction) proto.Resolution { return <-answers }
		hub.mu.Unlock()
		f.mu.Lock()
		f.response = func(method string, p map[string]any) (any, bool) {
			if method == "thread/read" && p["includeTurns"] == true {
				return codexRemotePlanRead("idle", "planning"), true
			}
			return nil, false
		}
		f.mu.Unlock()
		codexRemotePendingPlan(t, c, hub)
		answers <- proto.Resolution{Approve: &no, Feedback: "Dig deeper before proposing edits."}
		waitFor(t, "plan revision turn", func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return f.count("turn/start") == 1 && !c.threads[remoteRaw].startingPersonaTurn
		})
		turn := f.sent("turn/start")[0]
		sb, ok := turn["sandboxPolicy"].(map[string]any)
		if turn["approvalPolicy"] != "never" || !ok || sb["type"] != "readOnly" || sb["networkAccess"] != true {
			t.Fatalf("plan revision turn lost networked readonly sandbox: %v", turn)
		}
	})
}

func TestNodeAnnouncesCodexReadOnlyNetworkCapability(t *testing.T) {
	caps := (&Node{}).capabilities()
	if !slices.Contains(caps, nodeproto.CodexReadOnlyNetwork) {
		t.Fatalf("node capabilities lack %q: %v", nodeproto.CodexReadOnlyNetwork, caps)
	}
	if proto.FeatureCodexReadOnlyNetwork != nodeproto.CodexReadOnlyNetwork {
		t.Fatalf("proto feature %q != node capability %q", proto.FeatureCodexReadOnlyNetwork, nodeproto.CodexReadOnlyNetwork)
	}
	if !slices.Contains(proto.Features, proto.FeatureCodexReadOnlyNetwork) {
		t.Fatalf("proto.Features lacks %q", proto.FeatureCodexReadOnlyNetwork)
	}
	raw, err := json.Marshal(proto.NodeInfo{
		Protocol:     nodeproto.Version,
		ProtocolMin:  nodeproto.MinManagerVersion,
		Capabilities: caps,
	})
	if err != nil {
		t.Fatal(err)
	}
	var decoded proto.NodeInfo
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(decoded.Capabilities, nodeproto.CodexReadOnlyNetwork) {
		t.Fatalf("round-tripped NodeInfo lost %q: %+v", nodeproto.CodexReadOnlyNetwork, decoded.Capabilities)
	}
}

func TestCodexReadOnlyTerminalAndPreparedTurnOneEnableNetwork(t *testing.T) {
	t.Run("prepared shared-daemon start merges effort with readonly network profile and enables network on turn 1", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows read-only tools require a standalone Codex process")
		}
		n, _, cwd, rf, endpoint := codexStartSettingsFixture(t)
		rf.mu.Lock()
		rf.response = func(method string, p map[string]any) (any, bool) {
			if method != "thread/start" {
				return nil, false
			}
			if !codexStartHasReadOnlyNetworkConfig(p) {
				return map[string]any{
					"thread": map[string]any{"id": remoteRaw}, "model": "example", "reasoningEffort": "low",
					"sandbox": map[string]any{"type": "workspaceWrite"}, "approvalPolicy": "never",
				}, true
			}
			return map[string]any{
				"thread":          map[string]any{"id": remoteRaw},
				"model":           "example",
				"reasoningEffort": "low",
				"sandbox":         map[string]any{"type": "readOnly", "networkAccess": true},
				"approvalPolicy":  "never",
			}, true
		}
		rf.mu.Unlock()

		argv, err := n.codexReadonlyArgs("codex", []string{"codex"}, proto.ModePlan)
		if err != nil {
			t.Fatal(err)
		}
		e := modelExecution{Model: "example", Effort: "low", CodexEffortFallback: proto.CodexFallbackNotify}
		s, err := n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", argv, e, "Research three sources.", "w1", "", proto.ModePlan)
		if err != nil {
			t.Fatal(err)
		}
		if s.SessionID != remoteRaw || s.CodexRoute != codexRouteAppServer || !slices.Equal(ran, []string{"codex", "--remote", endpoint, "resume", remoteRaw}) {
			t.Fatalf("prepared readonly start fell back or misrouted: session=%+v argv=%q", s, ran)
		}
		starts := rf.sent("thread/start")
		if len(starts) != 1 {
			t.Fatalf("thread/start count = %d, want 1", len(starts))
		}
		if starts[0]["sandbox"] != nil || starts[0]["approvalPolicy"] != "never" {
			t.Fatalf("thread/start sandbox/approval = (%v, %v), want (nil, never)", starts[0]["sandbox"], starts[0]["approvalPolicy"])
		}
		cfg, _ := starts[0]["config"].(map[string]any)
		perms, _ := cfg["permissions"].(map[string]any)
		prof, _ := perms[codexReadOnlyNetworkProfile].(map[string]any)
		netCfg, _ := prof["network"].(map[string]any)
		if cfg["model_reasoning_effort"] != "low" || cfg["sandbox_mode"] != "read-only" ||
			cfg["default_permissions"] != codexReadOnlyNetworkProfile ||
			prof["extends"] != ":read-only" || netCfg["enabled"] != true {
			t.Fatalf("thread/start config lost effort or readonly network profile: %v", cfg)
		}
		turns := rf.sent("turn/start")
		if len(turns) != 1 {
			t.Fatalf("turn 1 turn/start count = %d, want 1", len(turns))
		}
		sb, ok := turns[0]["sandboxPolicy"].(map[string]any)
		if turns[0]["approvalPolicy"] != "never" || !ok || sb["type"] != "readOnly" || sb["networkAccess"] != true {
			t.Fatalf("turn 1 sandboxPolicy = %v", turns[0])
		}
		if _, hasRoots := sb["writableRoots"]; hasRoots {
			t.Fatalf("turn 1 leaked writableRoots: %v", sb)
		}
		if st, _ := n.state.get(s.SessionID); st.AppMode != proto.ModePlan {
			t.Fatalf("persisted AppMode = %q, want %q", st.AppMode, proto.ModePlan)
		}
	})

	t.Run("codexStartParams and codexStartPreservesWriteAccess stay fail-closed", func(t *testing.T) {
		roArgv := append([]string{"codex"}, codexCapabilitySpecFor(codexCapReadOnly).cliReadOnlyArgs()...)
		params, _ := codexStartParams(roArgv, "/workspace", modelExecution{})
		if params == nil || !codexStartHasReadOnlyNetworkConfig(params) || params["sandbox"] != nil || params["approvalPolicy"] != "never" {
			t.Fatalf("codexStartParams(roArgv) = %v", params)
		}
		if !shouldPrepareCodexThread(roArgv, "/workspace", modelExecution{}, false) {
			t.Fatal("shouldPrepareCodexThread returned false for readonly network args")
		}
		if !codexStartPreservesWriteAccess(params, json.RawMessage(`{"type":"readOnly","networkAccess":true}`)) {
			t.Fatal("readOnly+networkAccess=true was rejected")
		}
		if !codexStartPreservesWriteAccess(params, json.RawMessage(`{"type":"readOnly","networkAccess":false}`)) {
			t.Fatal("older app-server readOnly reply was rejected (turn/start still enforces networkAccess=true)")
		}
		for _, bad := range []string{`{"type":"workspaceWrite"}`, `{"type":"dangerFullAccess"}`} {
			if codexStartPreservesWriteAccess(params, json.RawMessage(bad)) {
				t.Fatalf("writable reply %s passed readonly verification", bad)
			}
		}
		for _, badArgv := range [][]string{
			{"codex", "-c", codexReadOnlySandboxConfig},
			{"codex", "-c", `sandbox_mode="danger-full-access"`},
			append(slices.Clone(roArgv), "--sandbox", "read-only"),
		} {
			if got, _ := codexStartParams(badArgv, "/workspace", modelExecution{}); got != nil {
				t.Fatalf("codexStartParams unexpectedly accepted %q: %v", badArgv, got)
			}
		}
	})

	t.Run("terminal fallback classifies readonly network profile as read-only over writable config.toml", func(t *testing.T) {
		home := t.TempDir()
		codexHome := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexHome, 0o700); err != nil {
			t.Fatal(err)
		}
		cfg := "profile = \"fast\"\nsandbox_mode = \"workspace-write\"\n[profiles.fast]\nsandbox_mode = \"danger-full-access\"\n"
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		argv := append([]string{"codex"}, codexCapabilitySpecFor(codexCapReadOnly).cliReadOnlyArgs()...)
		reason := codexSandboxModeReason(argv, []string{"CODEX_HOME=" + codexHome}, home)
		if reason == nil || reason.Key != "node-doctor.sandbox_codex_own" || reason.Args["mode"] != "read-only" {
			t.Fatalf("codexSandboxModeReason = %+v, want read-only", reason)
		}
	})
}
