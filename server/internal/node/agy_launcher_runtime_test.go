//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// Feed the real discovery parser into the node's normal launcher and assistant paths: installing the plain CLI
// must not turn it into an explicit shell override of its assistant-capable companion (#9181).
func TestAgyCommandOnPathUsesConnectedAssistantRuntime(t *testing.T) {
	for _, override := range []string{"", "function", "alias", "helper"} {
		t.Run("override="+override, func(t *testing.T) {
			parts := []string{"", "", "", "", "", "", "", "/opt/agent/bin/agy", "", ""}
			switch override {
			case "function":
				parts[8] = "agy\n"
			case "alias":
				parts[1] = "agy\x1f/opt/custom/bin/agy\x1f\x1e"
			case "helper":
				parts[0] = "agy https://gateway.example.com custom-model\n"
			}
			ls, _, _, _ := mergeLaunchers(launcherBegin + strings.Join(parts, "\x1d") + launcherEnd)
			withShellLaunchers(t) // owns and restores the global discovery cache
			launcherCache.Lock()
			launcherCache.list = ls
			launcherCache.Unlock()
			n, hub := runtimeNode(t)
			assistantHub(hub)
			if n.runtimeOf("agy") != nil {
				t.Fatal("no connected runtime: keep the terminal fallback")
			}
			hello := assistantRuntimeHello()
			hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
			hello["launchers"] = []map[string]any{{"name": "agy", "agent": "agy", "models": []map[string]any{{"id": "runtime-model"}}}}
			host := dialRuntime(t, n, hello)
			host.answer = func(method string, _ json.RawMessage) (any, error) {
				if method == "session.start" {
					return map[string]any{"session": map[string]any{"session_id": "agy-assistant-test", "cwd": n.home, "status": "idle"}}, nil
				}
				return map[string]any{"ok": true}, nil
			}
			raw, err := nodeCall(t, n, "launchers.list", map[string]any{})
			if err != nil {
				t.Fatal(err)
			}
			var listed struct{ Launchers []proto.Launcher }
			if err := json.Unmarshal(raw, &listed); err != nil {
				t.Fatal(err)
			}
			var picks []proto.Launcher
			for _, l := range listed.Launchers {
				if l.Name == "agy" {
					picks = append(picks, l)
				}
			}
			if len(picks) != 1 {
				t.Fatalf("ambiguous AGY launcher: %+v", picks)
			}
			models, err := nodeCall(t, n, "launchers.models", map[string]any{"name": "agy", "host": "agy"})
			if err != nil || !strings.Contains(string(models), `"id":"runtime-model"`) {
				t.Fatalf("explicit companion model catalog: %s %v", models, err)
			}
			if override != "" {
				if picks[0].Assistant || n.runtimeOf("agy") != nil || n.assistantRuntime("agy") != nil {
					t.Fatal("the runtime took an explicit shell override")
				}
				return
			}
			if !picks[0].Assistant || picks[0].Source != "agy" {
				t.Fatalf("plain CLI shadowed the assistant runtime: %+v", picks[0])
			}
			if agent, err := n.assistantAgent(context.Background(), "agy"); err != nil || agent != assistantOnRuntime {
				t.Fatalf("assistant agent: %s %v", agent, err)
			}
			models, err = nodeCall(t, n, "launchers.models", map[string]any{"name": "agy", "purpose": "assistant"})
			if err != nil || !strings.Contains(string(models), `"id":"runtime-model"`) {
				t.Fatalf("runtime model catalog: %s %v", models, err)
			}
			if _, err := nodeCall(t, n, "assistant.send", map[string]any{"launcher": "agy",
				"cwd": filepath.Join(n.home, ".persona", "assistant"), "text": "test task", "model": "runtime-model"}); err != nil {
				t.Fatal(err)
			}
			if len(host.got("session.start")) != 1 || len(host.got("session.send")) != 1 {
				t.Fatal("assistant task did not use the runtime protocol")
			}
			var start map[string]any
			_ = json.Unmarshal(host.got("session.start")[0], &start)
			if start["assistant"] != true || start["model"] != "runtime-model" {
				t.Fatalf("assistant settings changed: %+v", start)
			}
			_ = host.conn.Close()
			waitFor(t, "terminal fallback after disconnect", func() bool { return n.runtimeOf("agy") == nil })
			if n.assistantRuntime("agy") != nil {
				t.Fatal("disconnected runtime remained an assistant launcher")
			}
			raw, err = nodeCall(t, n, "launchers.list", map[string]any{})
			listed.Launchers = nil
			if err != nil || json.Unmarshal(raw, &listed) != nil {
				t.Fatalf("disconnected launcher list: %s %v", raw, err)
			}
			if l := byName(listed.Launchers)["agy"]; l.Name == "" || l.Assistant || l.Source != "zshrc" {
				t.Fatalf("terminal fallback was lost: %+v", l)
			}
		})
	}
}

func TestAgyStartRoutesHerdrAndCompanion(t *testing.T) {
	for _, tc := range []struct {
		name, startHost, model, effort string
		companion                      bool
	}{
		{name: "explicit herdr with companion", startHost: proto.EngineHerdr, model: "example-low", effort: "low", companion: true},
		// A New Agent start with the default host keeps its pane (#10237); a task the assistant starts names the
		// companion instead (host agy, below and TestAgyCompanionHostAwayIsRefused; assistant/start_host.go, #13447).
		{name: "default herdr with companion", model: "example-medium", effort: "medium", companion: true},
		{name: "herdr without companion", startHost: proto.EngineHerdr, model: "example-high", effort: "high"},
		{name: "extra high", startHost: proto.EngineHerdr, model: "example-xhigh", effort: "xhigh"},
		{name: "max", startHost: proto.EngineHerdr, model: "example-max", effort: "max"},
		{name: "native defaults", startHost: proto.EngineHerdr, companion: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			catalog, calls := fakeAgyModels(t, home)
			writeFile(t, catalog, "local-model\tLocal Model\n")
			f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
			f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
			f.after(func(c herdrCall) {
				if c.Method == "pane.send_input" && strings.Contains(c.String(), "HERDR_AGENT=agy") {
					f.reply("session.snapshot", snapshot(nil, nil, []any{
						agentOf(agyAgent, "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", home, agyAgent),
					}, nil))
					f.setScreen("w1:p2", agyIdleScreen) // agy's input box is up: its first message may go in (agytrust.go)
				}
			})
			var companion *fakeRuntime
			if tc.companion {
				n.logger = log.New(io.Discard, "", 0)
				path := filepath.Join(filepath.Dir(f.sock), "runtime.sock")
				ctx, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)
				if _, err := listenNodeTestRuntime(ctx, n, path); err != nil {
					t.Fatal(err)
				}
				hello := assistantRuntimeHello()
				hello["runtime"], hello["agent"], hello["launcher"] = agyAgent, agyAgent, agyAgent
				hello["launchers"] = []map[string]any{{"name": agyAgent, "agent": agyAgent, "models": []proto.AgentModel{{ID: "companion-model"}}}}
				companion = dialRuntime(t, n, hello)
				companion.mu.Lock()
				companion.answer = func(method string, _ json.RawMessage) (any, error) {
					if method == "session.start" {
						return map[string]any{"session": proto.Session{SessionID: "agy-companion", Cwd: home, Status: proto.StatusIdle}}, nil
					}
					return map[string]any{"ok": true}, nil
				}
				companion.mu.Unlock()
			}

			models, err := nodeCall(t, n, "launchers.models", map[string]any{"name": agyAgent, "host": tc.startHost})
			if err != nil || !strings.Contains(string(models), "\"id\":\"local-model\"") {
				t.Fatalf("herdr catalog = %s, %v", models, err)
			}
			res, err := nodeCall(t, n, "session.start", map[string]any{
				"cwd": home, "launcher": agyAgent, "host": tc.startHost, "workspace_id": "w1",
				"model": tc.model, "effort": tc.effort, "async": true,
			})
			var started struct{ Session proto.Session }
			if err != nil || json.Unmarshal(res, &started) != nil || started.Session.PaneID != "w1:p2" {
				t.Fatalf("herdr session = %s, %v", res, err)
			}
			command := "HERDR_AGENT=agy agy"
			if tc.model != "" {
				command += " --model " + tc.model + " --effort " + tc.effort
			}
			command += " --dangerously-skip-permissions" // a start naming no mode runs in Allow all (agyStartMode)
			want := call("pane.send_input", map[string]any{"pane_id": "w1:p2", "keys": []string{"Enter"}, "text": inAgentEnv(n.dir, command, shellQuote)})
			var matching []string
			for _, c := range f.trace("pane.send_input") {
				if strings.Contains(c, "HERDR_AGENT=") {
					matching = append(matching, c)
				}
			}
			if len(matching) != 1 || matching[0] != want {
				t.Fatalf("pane input = %v, want %s", matching, want)
			}
			if st, _ := n.state.get(started.Session.SessionID); st.Model != tc.model || st.ModelEffort != tc.effort {
				t.Fatalf("recorded model and effort = %q, %q", st.Model, st.ModelEffort)
			}
			if companion == nil {
				return
			}
			if len(companion.got("session.start")) != 0 {
				t.Fatal("herdr start was sent to the companion")
			}
			models, err = nodeCall(t, n, "launchers.models", map[string]any{"name": agyAgent, "host": agyAgent})
			if err != nil || !strings.Contains(string(models), "\"id\":\"companion-model\"") {
				t.Fatalf("terminal-less catalog = %s, %v", models, err)
			}
			res, err = nodeCall(t, n, "session.start", map[string]any{
				"cwd": home, "launcher": agyAgent, "host": agyAgent, "model": "companion-model", "effort": "high", "defer_mcp": true,
			})
			if err != nil || !strings.Contains(string(res), "agy-companion") {
				t.Fatalf("terminal-less session = %s, %v", res, err)
			}
			var args runtimeStartParams
			starts := companion.got("session.start")
			if len(starts) != 1 || json.Unmarshal(starts[0], &args) != nil || args.Model != "companion-model" || args.Effort != "high" || !args.DeferMCP {
				t.Fatalf("companion start = %s", starts)
			}
			if got, err := os.ReadFile(calls); err != nil || string(got) != "models\n" {
				t.Fatalf("agy calls = %q, %v", got, err)
			}
			if len(f.trace("tab.create")) != 1 {
				t.Fatal("companion start created a pane")
			}
		})
	}
}

// A start naming the companion (host agy) while none is connected is refused with agy_companion_offline before any
// pane opens, not the generic unknown host; the same start without the host opens its pane, as a task the hub sent to
// the companion by itself does then (#13447). A companion that connects takes it, and once it leaves it is away again.
func TestAgyCompanionHostAwayIsRefused(t *testing.T) {
	n, f, home := herdrNode(t)
	catalog, _ := fakeAgyModels(t, home)
	writeFile(t, catalog, "local-model\tLocal Model\n")
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_input" && strings.Contains(c.String(), "HERDR_AGENT=agy") {
			f.reply("session.snapshot", snapshot(nil, nil, []any{
				agentOf(agyAgent, "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", home, agyAgent),
			}, nil))
			f.setScreen("w1:p2", agyIdleScreen)
		}
	})
	start := func(host string) (json.RawMessage, error) {
		p := map[string]any{"cwd": home, "launcher": agyAgent, "workspace_id": "w1", "async": true}
		if host != "" {
			p["host"] = host
		}
		return nodeCall(t, n, "session.start", p)
	}
	if _, err := start(proto.HostAgy); refusalCode(err) != proto.CodeAgyCompanionOffline {
		t.Fatalf("terminal-less start with no companion: %v, want %s", err, proto.CodeAgyCompanionOffline)
	}
	if len(f.trace("tab.create")) != 0 || len(f.trace("pane.send_input")) != 0 {
		t.Fatal("a refused terminal-less start reached herdr")
	}
	res, err := start("")
	var started struct{ Session proto.Session }
	if err != nil || json.Unmarshal(res, &started) != nil || started.Session.PaneID != "w1:p2" {
		t.Fatalf("the same start in the default host = %s, %v", res, err)
	}

	n.logger = log.New(io.Discard, "", 0)
	path := filepath.Join(filepath.Dir(f.sock), "runtime.sock")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if _, err := listenNodeTestRuntime(ctx, n, path); err != nil {
		t.Fatal(err)
	}
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = agyAgent, agyAgent, agyAgent
	hello["launchers"] = []map[string]any{{"name": agyAgent, "agent": agyAgent}}
	companion := dialRuntime(t, n, hello)
	companion.mu.Lock()
	companion.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: "agy-companion", Cwd: home, Status: proto.StatusIdle}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	companion.mu.Unlock()
	if res, err := start(proto.HostAgy); err != nil || !strings.Contains(string(res), "agy-companion") {
		t.Fatalf("terminal-less start with the companion connected = %s, %v", res, err)
	}
	_ = companion.conn.Close()
	waitFor(t, "the companion gone", func() bool { return !n.agyRuntimeConnected() })
	if _, err := start(proto.HostAgy); refusalCode(err) != proto.CodeAgyCompanionOffline {
		t.Fatalf("terminal-less start after the companion left: %v", err)
	}
	if len(f.trace("tab.create")) != 1 {
		t.Fatalf("panes opened: %d, want only the default host's one", len(f.trace("tab.create")))
	}
}

func TestAgyShellLauncherUsesDefaultHostAndRefusesCompanion(t *testing.T) {
	skipPOSIXOnWindows(t, "shell launchers: scripts on PATH found by #! and the executable bit")
	n, f, home := herdrNode(t)
	fakeAgyModels(t, home)
	wrapper := filepath.Join(home, "bin", "agy-wrapper")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec agy \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := n.launchers(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !shellLauncherNames()["agy-wrapper"] {
		t.Fatal("the wrapper was not discovered as a shell launcher")
	}
	n.logger = log.New(io.Discard, "", 0)
	path := filepath.Join(filepath.Dir(f.sock), "runtime.sock")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if _, err := listenNodeTestRuntime(ctx, n, path); err != nil {
		t.Fatal(err)
	}
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = agyAgent, agyAgent, agyAgent
	hello["launchers"] = []map[string]any{{"name": agyAgent, "agent": agyAgent}}
	companion := dialRuntime(t, n, hello)
	if !n.agyRuntimeConnected() {
		t.Fatal("the companion is not connected")
	}
	params := map[string]any{"cwd": home, "launcher": "agy-wrapper", "host": proto.HostAgy, "workspace_id": "w1"}
	_, err := nodeCall(t, n, "session.start", params)
	code, data := refusalOf(t, err)
	if code != proto.CodeLauncherIncompatible || data["reason"] != "agy_companion_launcher_unsupported" ||
		data["delivered"] != deliveredNone || !strings.Contains(err.Error(), "Antigravity") || strings.Contains(err.Error(), "unknown host") {
		t.Fatalf("explicit companion start: %v, data %v", err, data)
	}
	if len(f.trace("tab.create")) != 0 || len(f.trace("pane.send_input")) != 0 {
		t.Fatal("a refused companion start reached the terminal")
	}

	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_input" && strings.Contains(c.String(), "agy-wrapper") {
			f.reply("session.snapshot", snapshot(nil, nil, []any{
				agentOf(agyAgent, "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", home, agyAgent),
			}, nil))
			f.setScreen("w1:p2", agyIdleScreen)
		}
	})
	delete(params, "host")
	res, err := nodeCall(t, n, "session.start", params)
	var started struct{ Session proto.Session }
	if err != nil || json.Unmarshal(res, &started) != nil || started.Session.PaneID != "w1:p2" {
		t.Fatalf("default host start = %s, %v", res, err)
	}
	if starts := companion.got("session.start"); len(starts) != 0 {
		t.Fatalf("shell wrapper reached the companion: %s", starts)
	}

	n.setManaged([]proto.ManagedLauncher{{Name: "agy-managed", Agent: agyAgent}})
	companion.mu.Lock()
	companion.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: "agy-managed-session", Cwd: home, Status: proto.StatusIdle}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	companion.mu.Unlock()
	params["launcher"], params["host"] = "agy-managed", proto.HostAgy
	if res, err := nodeCall(t, n, "session.start", params); err != nil || !strings.Contains(string(res), "agy-managed-session") {
		t.Fatalf("managed companion start = %s, %v", res, err)
	}
}

// A second Antigravity companion (an external companion.mjs with a runtime id and launcher of its own, a second agy
// account) runs terminal-less agy sessions too: a start naming host agy with its launcher goes to it while the built-in
// companion is connected, not launcher_incompatible (#32589). A runtime running agy that is no companion (Antigravity
// Desktop declares no companion_source) is still refused there, and the built-in companion takes no foreign start.
func TestAgyCompanionHostTakesExternalCompanionLauncher(t *testing.T) {
	n, f, home := herdrNode(t)
	fakeAgyModels(t, home)
	n.logger = log.New(io.Discard, "", 0)
	path := filepath.Join(filepath.Dir(f.sock), "runtime.sock")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if _, err := listenNodeTestRuntime(ctx, n, path); err != nil {
		t.Fatal(err)
	}
	dial := func(runtime, launcher, source, session string) *fakeRuntime {
		hello := assistantRuntimeHello()
		hello["runtime"], hello["agent"], hello["launcher"] = runtime, agyAgent, launcher
		hello["launchers"] = []map[string]any{{"name": launcher, "agent": agyAgent}}
		if source != "" {
			hello["companion_source"] = source
		}
		rt := dialRuntime(t, n, hello)
		rt.mu.Lock()
		rt.answer = func(method string, _ json.RawMessage) (any, error) {
			if method == "session.start" {
				return map[string]any{"session": proto.Session{SessionID: session, Cwd: home, Status: proto.StatusIdle}}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		rt.mu.Unlock()
		return rt
	}
	builtin := dial(agyAgent, agyAgent, "builtin", "agy-builtin-session")
	external := dial("agy-c", "agy-c", "external", "agy-c-session")
	desktop := dial("agy-desktop", "agy-desktop", "", "agy-desktop-session")
	if !n.agyRuntimeConnected() {
		t.Fatal("the built-in companion is not connected")
	}
	start := func(launcher string) (json.RawMessage, error) {
		return nodeCall(t, n, "session.start", map[string]any{"cwd": home, "launcher": launcher, "host": proto.HostAgy, "workspace_id": "w1"})
	}
	if res, err := start("agy-c"); err != nil || !strings.Contains(string(res), "agy-c-session") {
		t.Fatalf("host agy with the external companion's launcher = %s, %v", res, err)
	}
	if starts := external.got("session.start"); len(starts) != 1 {
		t.Fatalf("external companion starts = %s", starts)
	}
	if res, err := start(agyAgent); err != nil || !strings.Contains(string(res), "agy-builtin-session") {
		t.Fatalf("host agy with the built-in launcher = %s, %v", res, err)
	}
	_, err := start("agy-desktop")
	code, data := refusalOf(t, err)
	if code != proto.CodeLauncherIncompatible || data["reason"] != "agy_companion_launcher_unsupported" || data["delivered"] != deliveredNone {
		t.Fatalf("host agy with a non-companion runtime's launcher: %v, data %v", err, data)
	}
	if starts := desktop.got("session.start"); len(starts) != 0 {
		t.Fatalf("a non-companion runtime took a host agy start: %s", starts)
	}
	if starts := builtin.got("session.start"); len(starts) != 1 {
		t.Fatalf("built-in companion starts = %s, want only its own launcher's", starts)
	}
	if len(f.trace("tab.create")) != 0 || len(f.trace("pane.send_input")) != 0 {
		t.Fatal("a host agy start reached the terminal")
	}
}

func TestAgyStartResolvesSuffixedModelEffort(t *testing.T) {
	n, _, home := herdrNode(t)
	catalog, _ := fakeAgyModels(t, home)
	writeFile(t, catalog, "example-medium\tExample (Medium)\nexample-high\tExample (High)\nexample-xhigh\tExample (XHigh)\n")
	ctx := withStartHost(t.Context(), proto.EngineHerdr)
	model, err := n.agyPaneStartModel(ctx, agyAgent, "example-medium", "high")
	if err != nil || model != "example-high" {
		t.Fatalf("mismatched effort did not select its advertised variant: %q, %v", model, err)
	}
	if _, err := n.agyPaneStartModel(ctx, agyAgent, "example-medium", "max"); err == nil || !strings.Contains(err.Error(), `does not offer effort "max"`) {
		t.Fatalf("unsupported model effort was accepted: %v", err)
	}
	if model, err := n.agyPaneStartModel(ctx, agyAgent, "", "high"); model != "" || err != nil {
		t.Fatalf("effort-only start changed the CLI's default model: %q, %v", model, err)
	}
	if err := validModesFor(agyAgent, "", "ultra"); err == nil {
		t.Fatal("Antigravity accepted Claude/Codex-incompatible effort")
	}
	spec := agentLaunch{Agent: agyAgent, Launcher: agyAgent, Model: "example-medium", Effort: "high", AgyConversation: startID}
	argv, ok := n.agentResumeArgv(spec, startID)
	if !ok || !strings.Contains(argv[1], "--model example-high --effort high --conversation "+startID) {
		t.Fatalf("restore kept conflicting flags or lost the conversation: %q", argv)
	}
}

// A read-only agy task the hub sends to the companion (host agy, plan) reaches it in plan mode only when the companion
// promises read-only starts (caps.readonly, as the Antigravity companion does); otherwise it is refused before anything
// starts. Either way no pane opens (#13464).
func TestAgyCompanionPlanStartNeedsReadonly(t *testing.T) {
	for _, readonly := range []bool{true, false} {
		t.Run(map[bool]string{true: "readonly", false: "unverified"}[readonly], func(t *testing.T) {
			n, f, home := herdrNode(t)
			n.logger = log.New(io.Discard, "", 0)
			path := filepath.Join(filepath.Dir(f.sock), "runtime.sock")
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			if _, err := listenNodeTestRuntime(ctx, n, path); err != nil {
				t.Fatal(err)
			}
			hello := assistantRuntimeHello()
			hello["runtime"], hello["agent"], hello["launcher"] = agyAgent, agyAgent, agyAgent
			hello["launchers"] = []map[string]any{{"name": agyAgent, "agent": agyAgent}}
			hello["caps"].(map[string]any)["readonly"] = readonly
			companion := dialRuntime(t, n, hello)
			companion.mu.Lock()
			companion.answer = func(method string, _ json.RawMessage) (any, error) {
				if method == "session.start" {
					return map[string]any{"session": proto.Session{SessionID: "agy-readonly", Cwd: home, Status: proto.StatusIdle}}, nil
				}
				return map[string]any{"ok": true}, nil
			}
			companion.mu.Unlock()
			_, err := nodeCall(t, n, "session.start", map[string]any{"cwd": home, "launcher": agyAgent, "host": proto.HostAgy,
				"permission_mode": "plan", "prompt": "Inspect the project"})
			starts := companion.got("session.start")
			var start map[string]any
			switch {
			case readonly && (err != nil || len(starts) != 1 || json.Unmarshal(starts[0], &start) != nil || start["permission_mode"] != "plan"):
				t.Fatalf("read-only start on the companion: %v, starts %s", err, starts)
			case !readonly && (rpcCode(err) != "readonly_unsupported" || len(starts) != 0):
				t.Fatalf("read-only start on a companion without caps.readonly: %v, starts %s", err, starts)
			}
			if len(f.trace("tab.create")) != 0 {
				t.Fatal("a read-only companion start opened a pane")
			}
		})
	}
}

func TestAgyCompanionBypassStartReachesCompanion(t *testing.T) {
	n, f, home := herdrNode(t)
	n.logger = log.New(io.Discard, "", 0)
	path := filepath.Join(filepath.Dir(f.sock), "runtime.sock")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if _, err := listenNodeTestRuntime(ctx, n, path); err != nil {
		t.Fatal(err)
	}
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = agyAgent, agyAgent, agyAgent
	hello["launchers"] = []map[string]any{{"name": agyAgent, "agent": agyAgent}}
	companion := dialRuntime(t, n, hello)
	companion.mu.Lock()
	companion.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: "agy-readonly-bypass", Cwd: home, Status: proto.StatusIdle}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	companion.mu.Unlock()
	_, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd": home, "launcher": agyAgent, "host": proto.HostAgy,
		"permission_mode": proto.ModeBypass, "prompt": "Inspect the project",
	})
	starts := companion.got("session.start")
	var start map[string]any
	if err != nil || len(starts) != 1 || json.Unmarshal(starts[0], &start) != nil || start["permission_mode"] != proto.ModeBypass {
		t.Fatalf("bypass companion start: %v, starts %s", err, starts)
	}
	if len(f.trace("tab.create")) != 0 {
		t.Fatal("a companion bypass start opened a pane")
	}
}

func TestAgyRuntimeSessionSendForwardsModelOverride(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := agyCompanionHello()
	hello["caps"].(map[string]any)["model"] = true
	companion := dialRuntime(t, n, hello)
	const sessionID = "agy-11111111-2222-4333-8444-555555555555"
	if err := companion.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{
		"session_id": sessionID, "status": "idle", "model": "gemini-4-carbon-high",
	}}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "Antigravity session listed", func() bool { _, ok := listed(t, n)[sessionID]; return ok })

	for _, model := range []string{"", "gemini-4-neon-high"} {
		params := map[string]any{"session_id": sessionID, "text": "Continue"}
		if model != "" {
			params["model"] = model
		}
		if _, err := nodeCall(t, n, "session.send", params); err != nil {
			t.Fatal(err)
		}
	}
	sends := companion.got("session.send")
	if len(sends) != 2 {
		t.Fatalf("companion sends = %d, want 2", len(sends))
	}
	for i, want := range []string{"", "gemini-4-neon-high"} {
		var sent struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(sends[i], &sent); err != nil {
			t.Fatal(err)
		}
		if sent.Model != want {
			t.Errorf("companion send %d model = %q, want %q", i+1, sent.Model, want)
		}
	}
}

func TestAgyRuntimeSessionSendForwardsMode(t *testing.T) {
	n, f, home := herdrNode(t)
	n.logger = log.New(io.Discard, "", 0)
	path := filepath.Join(filepath.Dir(f.sock), "runtime.sock")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if _, err := listenNodeTestRuntime(ctx, n, path); err != nil {
		t.Fatal(err)
	}
	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = agyAgent, agyAgent, agyAgent
	hello["launchers"] = []map[string]any{{"name": agyAgent, "agent": agyAgent}}
	companion := dialRuntime(t, n, hello)
	nextID := 0
	sessionIDs := []string{"agy-deferred-send", "agy-deferred-unset"}
	companion.mu.Lock()
	companion.answer = func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			id := sessionIDs[nextID]
			nextID++
			return map[string]any{"session": proto.Session{SessionID: id, Cwd: home, Status: proto.StatusIdle, Starting: true}}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	companion.mu.Unlock()

	// 1. Explicit-mode deferred start: explicit session.send permission_mode takes precedence, while a
	// follow-up send without permission_mode replays the persisted start mode.
	if _, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd": home, "launcher": agyAgent, "host": proto.HostAgy,
		"permission_mode": proto.ModeBypass, "defer_mcp": true, "prompt": "Start work",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": "agy-deferred-send", "text": "Start work", "permission_mode": "plan",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": "agy-deferred-send", "text": "Follow up",
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Unset-mode deferred start: explicit session.send permission_mode is forwarded on that send only,
	// and a follow-up send without permission_mode omits mode.
	if _, err := nodeCall(t, n, "session.start", map[string]any{
		"cwd": home, "launcher": agyAgent, "host": proto.HostAgy,
		"defer_mcp": true, "prompt": "Start unset",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": "agy-deferred-unset", "text": "Start unset", "permission_mode": proto.ModeBypass,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": "agy-deferred-unset", "text": "Follow up unset",
	}); err != nil {
		t.Fatal(err)
	}

	sends := companion.got("session.send")
	if len(sends) != 4 {
		t.Fatalf("companion sends = %d, want 4: %s", len(sends), sends)
	}
	var got [4]map[string]any
	for i := range sends {
		if err := json.Unmarshal(sends[i], &got[i]); err != nil {
			t.Fatalf("send[%d] = %s: %v", i, sends[i], err)
		}
	}
	if got[0]["mode"] != "plan" {
		t.Fatalf("explicit override send = %s, want mode=plan", sends[0])
	}
	if got[1]["mode"] != proto.ModeBypass {
		t.Fatalf("persisted follow-up send = %s, want mode=%s", sends[1], proto.ModeBypass)
	}
	if got[2]["mode"] != proto.ModeBypass {
		t.Fatalf("unset explicit send = %s, want mode=%s", sends[2], proto.ModeBypass)
	}
	if _, has := got[3]["mode"]; has {
		t.Fatalf("unset follow-up send = %s, want omitted mode", sends[3])
	}
}

func TestAgyStartRefusesInvalidEffortBeforeCreatingPane(t *testing.T) {
	n, f, home := herdrNode(t)
	for _, effort := range []string{"auto", "ultra", "bogus"} {
		_, err := nodeCall(t, n, "session.start", map[string]any{
			"cwd": home, "launcher": agyAgent, "host": host.Herdr, "model": "example-high", "effort": effort, "async": true,
		})
		if err == nil || !strings.Contains(err.Error(), "unknown effort level") {
			t.Fatalf("start with effort %q: %v", effort, err)
		}
	}
	if len(f.trace("tab.create")) != 0 || len(f.trace("pane.send_input")) != 0 {
		t.Fatal("invalid effort reached herdr")
	}
}

// Discovered agy multi-account wrappers (PATH scripts and shell aliases) advertise Assistant when an assistant-capable
// agy companion is connected, route Assistant sessions and model discovery through isolated ACP channel pools, and
// leave terminal Agent starts unchanged (#23552).
func TestDiscoveredAgyWrappersUseAssistantRuntimeChannels(t *testing.T) {
	bin := t.TempDir()
	writeExec := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeExec("agy-acct-a", "#!/bin/sh\nAGY_ACCOUNT=a exec agy --dangerously-skip-permissions \"$@\"\n")
	writeExec("agy-gemini", "#!/bin/sh\nexport GEMINI_API_KEY=example-key\nexec agy \"$@\"\n")
	writeExec("agy-remote", "#!/bin/sh\nAGY_ACCOUNT=r exec agy --remote-agent \"$@\"\n")
	writeExec("agy-settings", "#!/bin/sh\nAGY_ACCOUNT=s exec agy --settings '{}' \"$@\"\n")
	writeExec("agy-dynamic", "#!/bin/sh\nAGY_ACCOUNT=\"$OTHER_ACCT\" exec agy \"$@\"\n")

	for name, prefix := range map[string]string{
		"agy-profile": "HOME=/tmp/another-profile",
		"agy-config":  "ANTIGRAVITY_CLI_CONFIG_DIR=/tmp/work",
		"agy-tilde":   "AGY_ACCOUNT=~/account",
	} {
		writeExec(name, "#!/bin/sh\n"+prefix+" exec agy \"$@\"\n")
	}
	writeExec("agy-pinned", "#!/bin/sh\nAGY_ACCOUNT=a exec agy --model fixed \"$@\"\n")
	writeExec("agy-setup", "#!/bin/sh\nread account\nAGY_ACCOUNT=a exec agy \"$@\"\n")

	aliases := "agy-acct-b\x1fexport\x1fAGY_ACCOUNT=b\x1f;\x1fagy\x1f\x1e"
	parts := []string{"", aliases, "", "", "", "", "", "/opt/agent/bin/agy", "", bin, ""}
	shadowed := append([]string(nil), parts...)
	shadowed[8] = agyAgent
	_, _, _, _, envs := mergeLaunchersWithAgyEnv(launcherBegin + strings.Join(shadowed, "\x1d") + launcherEnd)
	if _, eligible := envs["agy-acct-b"]; eligible {
		t.Fatal("alias of a shell override was offered for Assistant")
	}
	ls, _, _, _, agyEnvs := mergeLaunchersWithAgyEnv(launcherBegin + strings.Join(parts, "\x1d") + launcherEnd)

	withShellLaunchers(t)
	launcherCache.Lock()
	launcherCache.list = ls
	launcherCache.agyEnvs = agyEnvs
	launcherCache.Unlock()

	n, hub := runtimeNode(t)
	assistantHub(hub)

	// Without a connected companion, discovered wrappers are terminal-only.
	if n.assistantRuntime("agy-acct-a") != nil || n.assistantRuntime("agy-acct-b") != nil {
		t.Fatal("discovered wrappers should not resolve an assistant runtime while companion is disconnected")
	}

	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = "agy", "agy", "agy"
	hello["caps"].(map[string]any)["models"] = true
	wantModes := proto.PermissionModeSetOf(proto.ModeDefault, proto.ModePlan)
	hello["launchers"] = []map[string]any{{
		"name":             "agy",
		"agent":            "agy",
		"model":            "companion-default-model",
		"permission_modes": wantModes,
		"models":           []map[string]any{{"id": "fallback-model"}},
	}}
	host := dialRuntime(t, n, hello)
	var modelsCalls []map[string]any
	host.answer = func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "launchers.models":
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			modelsCalls = append(modelsCalls, p)
			return map[string]any{"agent": "agy", "models": []map[string]any{{"id": "acct-model"}}}, nil
		case "session.check_resume":
			var p struct {
				Channel agyChannelSpec `json:"channel"`
			}
			_ = json.Unmarshal(raw, &p)
			switch p.Channel.Env["AGY_ACCOUNT"] {
			case "b":
				return map[string]string{"loaded_session": "agy-wrapper-test"}, nil
			case "a":
				return nil, errors.New("session not found")
			}
			return map[string]bool{"ok": true}, nil
		case "session.start":
			return map[string]any{"session": map[string]any{"session_id": "agy-wrapper-test", "cwd": n.home, "status": "idle"}}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}

	raw, err := nodeCall(t, n, "launchers.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var listed struct{ Launchers []proto.Launcher }
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	got := byName(listed.Launchers)

	for _, name := range []string{"agy-acct-a", "agy-acct-b", "agy-gemini"} {
		if !got[name].Assistant {
			t.Fatalf("%s: Assistant = false, want true (%+v)", name, got[name])
		}
		if got[name].SupervisionPolicy {
			t.Fatalf("%s: SupervisionPolicy = true without companion capability, want false (%+v)", name, got[name])
		}
		if got[name].PermissionModes != wantModes {
			t.Fatalf("%s: PermissionModes = %v, want %v (%+v)", name, got[name].PermissionModes, wantModes, got[name])
		}
		if got[name].Model != "" {
			t.Fatalf("%s: Model = %q, want empty (companion default model must not look like a fixed wrapper flag)", name, got[name].Model)
		}
		if got[name].BuiltinCompanion {
			t.Fatalf("%s: BuiltinCompanion = true, want false (%+v)", name, got[name])
		}
		if n.assistantRuntime(name) == nil {
			t.Fatalf("%s: assistantRuntime = nil, want connected agy companion", name)
		}
		if n.runtimeOf(name) != nil {
			t.Fatalf("%s: runtimeOf != nil; terminal Agent starts must stay on shell wrapper", name)
		}
	}

	companion := n.assistantRuntime("agy-acct-a")
	// When the local agy companion advertises supervision_policy, eligible discovered wrappers inherit it
	// (matching assistant.segment.check) without taking BuiltinCompanion, while ineligible wrappers stay closed.
	companion.mu.Lock()
	companion.hello.Caps.SupervisionPolicy = true
	companion.mu.Unlock()
	raw, err = nodeCall(t, n, "launchers.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	listed.Launchers = nil
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatal(err)
	}
	got = byName(listed.Launchers)
	for _, name := range []string{"agy-acct-a", "agy-acct-b", "agy-gemini"} {
		if !got[name].SupervisionPolicy || !proto.LauncherSupervisionPolicy(got[name]) {
			t.Fatalf("%s: expected SupervisionPolicy=true and proto.LauncherSupervisionPolicy=true (%+v)", name, got[name])
		}
		if got[name].BuiltinCompanion {
			t.Fatalf("%s: BuiltinCompanion = true, want false (%+v)", name, got[name])
		}
	}
	segRaw, err := nodeCall(t, n, "assistant.segment.check", map[string]any{"launcher": "agy-acct-a"})
	if err != nil {
		t.Fatalf("assistant.segment.check(agy-acct-a): %v", err)
	}
	var segCheck struct {
		Registered        bool `json:"registered"`
		SupervisionPolicy bool `json:"supervision_policy"`
	}
	if err := json.Unmarshal(segRaw, &segCheck); err != nil || !segCheck.Registered || !segCheck.SupervisionPolicy {
		t.Fatalf("assistant.segment.check(agy-acct-a) = %s, err=%v", segRaw, err)
	}

	if channel, err := n.agyChannelForRuntime(t.Context(), nil, "agy-acct-a"); err != nil || channel != nil {
		t.Fatal("account settings escaped the selected companion")
	}

	// Fail-closed wrappers must stay terminal-only.
	for _, name := range []string{"agy-remote", "agy-settings", "agy-dynamic", "agy-pinned", "agy-profile", "agy-config", "agy-tilde", "agy-setup"} {
		if got[name].Assistant || got[name].SupervisionPolicy || got[name].PermissionModes != 0 {
			t.Fatalf("%s: Assistant/SupervisionPolicy/PermissionModes = (%v/%v/%v), want (false/false/0) (%+v)", name, got[name].Assistant, got[name].SupervisionPolicy, got[name].PermissionModes, got[name])
		}
		if n.assistantRuntime(name) != nil {
			t.Fatalf("%s: assistantRuntime != nil, want nil", name)
		}
		if ch, err := n.agyChannelForRuntime(t.Context(), companion, name); err != nil || ch != nil {
			t.Fatalf("%s: agyChannelFor = (%+v, %v), want (nil, nil)", name, ch, err)
		}
	}

	// Verify channel specs for OAuth account wrapper and Gemini API key wrapper.
	chA, err := n.agyChannelForRuntime(t.Context(), companion, "agy-acct-a")
	if err != nil || chA == nil || chA.ID != "agy-acct-a" || chA.AuthMode != "oauth" || chA.Rev == "" || chA.Env["AGY_ACCOUNT"] != "a" {
		t.Fatalf("agy-acct-a channel = (%+v, %v)", chA, err)
	}
	chB, err := n.agyChannelForRuntime(t.Context(), companion, "agy-acct-b")
	if err != nil || chB == nil || chB.ID != "agy-acct-b" || chB.AuthMode != "oauth" || chB.Env["AGY_ACCOUNT"] != "b" {
		t.Fatalf("agy-acct-b channel = (%+v, %v)", chB, err)
	}
	chG, err := n.agyChannelForRuntime(t.Context(), companion, "agy-gemini")
	if err != nil || chG == nil || chG.ID != "agy-gemini" || chG.AuthMode != "gemini-api-key" ||
		chG.Env["GEMINI_API_KEY"] != "example-key" || chG.Env["PERSONA_AGY_MODEL_PROVIDER"] != "gemini" {
		t.Fatalf("agy-gemini channel = (%+v, %v)", chG, err)
	}

	// Assistant model discovery routes to the agy companion with the wrapper's isolated channel spec.
	modelsRaw, err := nodeCall(t, n, "launchers.models", map[string]any{"name": "agy-acct-a", "purpose": "assistant"})
	if err != nil || !strings.Contains(string(modelsRaw), `"id":"acct-model"`) {
		t.Fatalf("launchers.models(agy-acct-a) = %s, %v", modelsRaw, err)
	}
	if len(modelsCalls) != 1 || modelsCalls[0]["launcher"] != "agy" {
		t.Fatalf("companion launchers.models calls = %+v", modelsCalls)
	}
	modelCh, _ := modelsCalls[0]["channel"].(map[string]any)
	modelChEnv, _ := modelCh["env"].(map[string]any)
	if modelCh["id"] != "agy-acct-a" || modelChEnv["AGY_ACCOUNT"] != "a" {
		t.Fatalf("companion launchers.models channel = %+v", modelCh)
	}

	// Assistant send starts a runtime session carrying the wrapper's isolated channel spec.
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"launcher": "agy-acct-a",
		"cwd":      filepath.Join(n.home, ".persona", "assistant"),
		"text":     "test wrapper task",
		"model":    "acct-model",
	}); err != nil {
		t.Fatal(err)
	}
	if len(host.got("session.start")) != 1 || len(host.got("session.send")) != 1 {
		t.Fatalf("expected runtime session.start + session.send, got start=%d send=%d", len(host.got("session.start")), len(host.got("session.send")))
	}
	var start map[string]any
	_ = json.Unmarshal(host.got("session.start")[0], &start)
	startCh, _ := start["channel"].(map[string]any)
	startChEnv, _ := startCh["env"].(map[string]any)
	if start["assistant"] != true || startCh["id"] != "agy-acct-a" || startCh["auth_mode"] != "oauth" || startChEnv["AGY_ACCOUNT"] != "a" {
		t.Fatalf("session.start params = %+v", start)
	}

	const sid = "agy-wrapper-test"
	for _, tc := range []struct {
		launcher string
		want     bool
	}{{"agy-acct-b", true}, {"agy-acct-a", false}, {"agy", false}} {
		raw, err := nodeCall(t, n, "assistant.segment.check", map[string]any{"launcher": tc.launcher, "resume_session": sid})
		var reply struct {
			Resume string `json:"resume_session"`
		}
		if err != nil || json.Unmarshal(raw, &reply) != nil || (reply.Resume == sid) != tc.want {
			t.Fatalf("check %s: %s, %v", tc.launcher, raw, err)
		}
	}
	if len(host.got("session.check_resume")) != 3 || len(host.got("session.send")) != 1 {
		t.Fatal("resume checks must only load the target")
	}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{"session_id": sid, "launcher": "agy-acct-b", "text": "continue"}); err != nil {
		t.Fatal(err)
	}
	sends := host.got("session.send")
	var resumed struct {
		Session string         `json:"session_id"`
		Channel agyChannelSpec `json:"channel"`
	}
	if len(host.got("session.start")) != 1 || len(sends) != 2 || json.Unmarshal(sends[1], &resumed) != nil || resumed.Session != sid || resumed.Channel.Env["AGY_ACCOUNT"] != "b" {
		t.Fatal("resume must send the original session to account B without starting another session")
	}

	companion.mu.Lock()
	companion.hello.Caps.Models = false
	companion.mu.Unlock()
	raw, err = nodeCall(t, n, "launchers.models", map[string]any{"name": "agy-acct-a", "purpose": "assistant"})
	var static proto.LauncherModels
	if err != nil || json.Unmarshal(raw, &static) != nil || static.Agent != agyAgent || len(static.Models) != 0 {
		t.Fatalf("wrapper catalog without live discovery: %s, %v", raw, err)
	}

	// Disconnecting the companion reverts wrappers back to terminal-only.
	_ = host.conn.Close()
	waitFor(t, "companion disconnect", func() bool { return n.assistantRuntime("agy-acct-a") == nil })
	raw, err = nodeCall(t, n, "launchers.list", map[string]any{})
	listed.Launchers = nil
	if err != nil || json.Unmarshal(raw, &listed) != nil {
		t.Fatalf("disconnected launchers.list: %s %v", raw, err)
	}
	if got := byName(listed.Launchers); got["agy-acct-a"].Assistant || got["agy-acct-b"].Assistant {
		t.Fatalf("wrappers remained Assistant after companion disconnect: a=%+v b=%+v", got["agy-acct-a"], got["agy-acct-b"])
	}
}

func TestAgyManagedChannelForwardedOnModesRewindAndFork(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	n.setManaged([]proto.ManagedLauncher{{
		Name:    "agy-work",
		Agent:   agyAgent,
		BaseURL: "https://gw.example.com",
		APIKey:  "work-key-1",
		Rev:     "rev-1",
	}})

	hello := assistantRuntimeHello()
	hello["runtime"], hello["agent"], hello["launcher"] = agyRuntimeID, agyAgent, agyAgent
	caps := hello["caps"].(map[string]any)
	caps["modes"] = true
	caps["rewind"] = true
	caps["fork"] = true
	caps["models"] = true
	host := dialRuntime(t, n, hello)

	const (
		extID           = "agy-11111111-2222-4333-8444-555555555501"
		extForkID       = "agy-11111111-2222-4333-8444-555555555502"
		asstID          = "agy-11111111-2222-4333-8444-555555555503"
		asstForkID      = "agy-11111111-2222-4333-8444-555555555504"
		extNoModeID     = "agy-11111111-2222-4333-8444-555555555505"
		extNoModeForkID = "agy-11111111-2222-4333-8444-555555555506"
		wantChannel     = "agy-work"
	)
	extCwd := filepath.Join(n.home, "work")
	asstCwd := filepath.Join(n.home, ".persona", "assistant")
	n.state.put(extID, sessionState{Launcher: wantChannel, Cwd: extCwd, AppMode: "acceptEdits"})
	n.state.put(extNoModeID, sessionState{Launcher: wantChannel, Cwd: extCwd})
	n.state.put(asstID, sessionState{Launcher: wantChannel, Cwd: asstCwd, RuntimeAssistant: true, AppMode: "default"})

	host.mu.Lock()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		switch method {
		case "session.modes":
			return map[string]any{"permission_mode": p["permission_mode"]}, nil
		case "session.rewind":
			return map[string]any{"ok": true}, nil
		case "session.fork":
			switch p["session_id"] {
			case asstID:
				return map[string]any{
					"session_id": asstForkID,
					"session": map[string]any{
						"session_id": asstForkID,
						"agent":      agyAgent,
						"launcher":   agyAgent,
						"cwd":        asstCwd,
						"status":     proto.StatusIdle,
					},
				}, nil
			case extNoModeID:
				return map[string]any{
					"session_id": extNoModeForkID,
					"session": map[string]any{
						"session_id": extNoModeForkID,
						"agent":      agyAgent,
						"launcher":   agyAgent,
						"cwd":        extCwd,
						"status":     proto.StatusIdle,
					},
				}, nil
			default:
				return map[string]any{
					"session_id": extForkID,
					"session": map[string]any{
						"session_id":      extForkID,
						"agent":           agyAgent,
						"launcher":        agyAgent,
						"cwd":             extCwd,
						"status":          proto.StatusIdle,
						"permission_mode": "acceptEdits",
					},
				}, nil
			}
		default:
			return map[string]any{"ok": true}, nil
		}
	}
	host.mu.Unlock()

	_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": extID, "agent": agyAgent, "launcher": agyAgent, "cwd": extCwd, "status": proto.StatusIdle, "can_fork": true, "capabilities": map[string]any{"rewind": true}},
		{"session_id": extNoModeID, "agent": agyAgent, "launcher": agyAgent, "cwd": extCwd, "status": proto.StatusIdle, "can_fork": true, "capabilities": map[string]any{"rewind": true}},
		{"session_id": asstID, "agent": agyAgent, "launcher": agyAgent, "cwd": asstCwd, "status": proto.StatusIdle, "can_fork": true, "capabilities": map[string]any{"rewind": true}},
	}})
	waitFor(t, "managed sessions listed", func() bool {
		m := listed(t, n)
		_, okExt := m[extID]
		_, okExtNoMode := m[extNoModeID]
		_, okAsst := m[asstID]
		return okExt && okExtNoMode && okAsst
	})

	checkChannel := func(t *testing.T, label string, raw json.RawMessage) {
		t.Helper()
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("%s unmarshal: %v", label, err)
		}
		ch, _ := p["channel"].(map[string]any)
		if ch["id"] != wantChannel || ch["auth_mode"] != "gemini-api-key" {
			t.Fatalf("%s channel = %+v (full params: %s), want id=%q auth_mode=gemini-api-key", label, ch, raw, wantChannel)
		}
	}

	// 1. Non-assistant session.modes
	if _, err := nodeCall(t, n, "session.modes", map[string]any{"session_id": extID, "permission_mode": "default"}); err != nil {
		t.Fatalf("non-assistant session.modes: %v", err)
	}
	modeCalls := host.got("session.modes")
	if len(modeCalls) != 1 {
		t.Fatalf("session.modes count = %d, want 1", len(modeCalls))
	}
	checkChannel(t, "non-assistant session.modes", modeCalls[0])

	// 2. Assistant session.modes
	if err := n.setModes(context.Background(), asstID, "acceptEdits", ""); err != nil {
		t.Fatalf("assistant setModes: %v", err)
	}
	modeCalls = host.got("session.modes")
	if len(modeCalls) != 2 {
		t.Fatalf("assistant session.modes count = %d, want 2", len(modeCalls))
	}
	checkChannel(t, "assistant session.modes", modeCalls[1])

	// 3. Non-assistant session.rewind
	if _, err := n.rewind(context.Background(), extID, rewindOpts{TargetItemID: "item-1", Restore: RestoreConversation}); err != nil {
		t.Fatalf("non-assistant rewind: %v", err)
	}
	rewindCalls := host.got("session.rewind")
	if len(rewindCalls) != 1 {
		t.Fatalf("session.rewind count = %d, want 1", len(rewindCalls))
	}
	checkChannel(t, "non-assistant session.rewind", rewindCalls[0])

	// 4. Assistant session.rewind (assistant_rewind.go)
	if _, err := n.rewind(context.Background(), asstID, rewindOpts{TargetItemID: "item-1", Restore: RestoreConversation}); err != nil {
		t.Fatalf("assistant rewind: %v", err)
	}
	rewindCalls = host.got("session.rewind")
	if len(rewindCalls) != 2 {
		t.Fatalf("assistant session.rewind count = %d, want 2", len(rewindCalls))
	}
	checkChannel(t, "assistant session.rewind", rewindCalls[1])

	// 5. Non-assistant session.fork preserves channel on call, managed Launcher in state, and follow-up RPCs
	if _, err := nodeCall(t, n, "session.fork", map[string]any{"session_id": extID}); err != nil {
		t.Fatalf("non-assistant session.fork: %v", err)
	}
	forkCalls := host.got("session.fork")
	if len(forkCalls) != 1 {
		t.Fatalf("session.fork count = %d, want 1", len(forkCalls))
	}
	checkChannel(t, "non-assistant session.fork", forkCalls[0])
	if st, ok := n.state.get(extForkID); !ok || st.Launcher != wantChannel {
		t.Fatalf("forked non-assistant state = (%+v, ok=%v), want Launcher=%q", st, ok, wantChannel)
	}
	if _, err := nodeCall(t, n, "session.modes", map[string]any{"session_id": extForkID, "permission_mode": "default"}); err != nil {
		t.Fatalf("follow-up session.modes on forked non-assistant session: %v", err)
	}
	modeCalls = host.got("session.modes")
	if len(modeCalls) != 3 {
		t.Fatalf("follow-up non-assistant session.modes count = %d, want 3", len(modeCalls))
	}
	checkChannel(t, "follow-up forked non-assistant session.modes", modeCalls[2])

	// 6. Non-assistant session.fork with empty AppMode preserves Launcher without fabricating AppMode
	if _, err := nodeCall(t, n, "session.fork", map[string]any{"session_id": extNoModeID}); err != nil {
		t.Fatalf("non-assistant empty-mode session.fork: %v", err)
	}
	if st, ok := n.state.get(extNoModeForkID); !ok || st.Launcher != wantChannel || st.AppMode != "" {
		t.Fatalf("forked empty-mode non-assistant state = (%+v, ok=%v), want Launcher=%q AppMode=\"\"", st, ok, wantChannel)
	}

	// 7. Assistant session.fork preserves channel on call, managed Launcher in state, and follow-up RPCs
	if _, err := nodeCall(t, n, "session.fork", map[string]any{"session_id": asstID}); err != nil {
		t.Fatalf("assistant session.fork: %v", err)
	}
	forkCalls = host.got("session.fork")
	if len(forkCalls) != 3 {
		t.Fatalf("assistant session.fork count = %d, want 3", len(forkCalls))
	}
	checkChannel(t, "assistant session.fork", forkCalls[2])
	if st, ok := n.state.get(asstForkID); !ok || st.Launcher != wantChannel {
		t.Fatalf("forked assistant state = (%+v, ok=%v), want Launcher=%q", st, ok, wantChannel)
	}
	if err := n.setModes(context.Background(), asstForkID, "acceptEdits", ""); err != nil {
		t.Fatalf("follow-up setModes on forked assistant session: %v", err)
	}
	modeCalls = host.got("session.modes")
	if len(modeCalls) != 4 {
		t.Fatalf("follow-up assistant session.modes count = %d, want 4", len(modeCalls))
	}
	checkChannel(t, "follow-up forked assistant session.modes", modeCalls[3])
}

func TestAgyManagedChannelFailClosedAndRemoteLatch(t *testing.T) {
	t.Run("channel error fails closed on all five RPC sites", func(t *testing.T) {
		n, hub := runtimeNode(t)
		hub.mu.Lock()
		hub.answer = func(method string, params json.RawMessage) (any, error, bool) {
			if method == "launchers.pull" {
				return nil, errors.New("launcher pull refused"), true
			}
			return nil, nil, false
		}
		hub.mu.Unlock()
		n.setCatalog([]proto.ManagedLauncher{{
			Name:     "agy-locked",
			Agent:    agyAgent,
			Delivery: proto.DeliveryOnDemand,
			Withheld: true,
			Rev:      "rev-locked",
		}})

		hello := assistantRuntimeHello()
		hello["runtime"], hello["agent"], hello["launcher"] = agyRuntimeID, agyAgent, agyAgent
		caps := hello["caps"].(map[string]any)
		caps["modes"] = true
		caps["rewind"] = true
		caps["fork"] = true
		host := dialRuntime(t, n, hello)

		const (
			extID  = "agy-22222222-2222-4333-8444-555555555501"
			asstID = "agy-22222222-2222-4333-8444-555555555502"
		)
		extCwd := filepath.Join(n.home, "work")
		asstCwd := filepath.Join(n.home, ".persona", "assistant")
		n.state.put(extID, sessionState{Launcher: "agy-locked", Cwd: extCwd, AppMode: "default"})
		n.state.put(asstID, sessionState{Launcher: "agy-locked", Cwd: asstCwd, RuntimeAssistant: true, AppMode: "default"})

		_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
			{"session_id": extID, "agent": agyAgent, "launcher": agyAgent, "cwd": extCwd, "status": proto.StatusIdle, "can_fork": true, "capabilities": map[string]any{"rewind": true}},
			{"session_id": asstID, "agent": agyAgent, "launcher": agyAgent, "cwd": asstCwd, "status": proto.StatusIdle, "can_fork": true, "capabilities": map[string]any{"rewind": true}},
		}})
		waitFor(t, "locked sessions listed", func() bool {
			m := listed(t, n)
			_, okExt := m[extID]
			_, okAsst := m[asstID]
			return okExt && okAsst
		})

		if _, err := nodeCall(t, n, "session.modes", map[string]any{"session_id": extID, "permission_mode": "acceptEdits"}); err == nil {
			t.Fatal("non-assistant session.modes succeeded when channel resolution failed")
		}
		if err := n.setModes(context.Background(), asstID, "acceptEdits", ""); err == nil {
			t.Fatal("assistant setModes succeeded when channel resolution failed")
		}
		if st, _ := n.state.get(asstID); st.AppMode != "default" {
			t.Fatalf("assistant AppMode mutated to %q on failed channel resolution, want default", st.AppMode)
		}
		if _, err := n.rewind(context.Background(), extID, rewindOpts{TargetItemID: "item-1", Restore: RestoreConversation}); err == nil {
			t.Fatal("non-assistant rewind succeeded when channel resolution failed")
		}
		if _, err := n.rewind(context.Background(), asstID, rewindOpts{TargetItemID: "item-1", Restore: RestoreConversation}); err == nil {
			t.Fatal("assistant rewind succeeded when channel resolution failed")
		}
		if _, err := nodeCall(t, n, "session.fork", map[string]any{"session_id": extID}); err == nil {
			t.Fatal("non-assistant fork succeeded when channel resolution failed")
		}
		if got := host.got("session.modes"); len(got) != 0 {
			t.Fatalf("session.modes unexpectedly called %d times without channel", len(got))
		}
		if got := host.got("session.rewind"); len(got) != 0 {
			t.Fatalf("session.rewind unexpectedly called %d times without channel", len(got))
		}
		if got := host.got("session.fork"); len(got) != 0 {
			t.Fatalf("session.fork unexpectedly called %d times without channel", len(got))
		}
	})

	t.Run("remote antigravity non-assistant fork preserves RemoteAgent security latch", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		n.setManaged([]proto.ManagedLauncher{{
			Name:    "agy-work",
			Agent:   agyAgent,
			BaseURL: "https://gw.example.com",
			APIKey:  "work-key-1",
			Rev:     "rev-1",
		}})

		hello := assistantRuntimeHello()
		hello["runtime"], hello["agent"], hello["launcher"] = "agy-remote", agyAgent, agyAgent
		caps := hello["caps"].(map[string]any)
		caps["remote_agent"] = true
		caps["fork"] = true
		host := dialRuntime(t, n, hello)

		const (
			srcID  = "agy-33333333-2222-4333-8444-555555555501"
			forkID = "agy-33333333-2222-4333-8444-555555555502"
		)
		cwd := filepath.Join(n.home, "remote-work")
		n.state.put(srcID, sessionState{Launcher: "agy-work", Cwd: cwd, RemoteAgent: true})

		host.mu.Lock()
		host.answer = func(method string, params json.RawMessage) (any, error) {
			if method == "session.fork" {
				return map[string]any{
					"session_id": forkID,
					"session": map[string]any{
						"session_id": forkID,
						"agent":      agyAgent,
						"launcher":   agyAgent,
						"cwd":        cwd,
						"status":     proto.StatusIdle,
					},
				}, nil
			}
			return map[string]any{"ok": true}, nil
		}
		host.mu.Unlock()

		_ = host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
			{"session_id": srcID, "agent": agyAgent, "launcher": agyAgent, "cwd": cwd, "status": proto.StatusIdle, "can_fork": true},
		}})
		waitFor(t, "remote session listed", func() bool {
			_, ok := listed(t, n)[srcID]
			return ok
		})

		if _, err := nodeCall(t, n, "session.fork", map[string]any{"session_id": srcID}); err != nil {
			t.Fatalf("remote non-assistant fork: %v", err)
		}
		if st, ok := n.state.get(forkID); !ok || st.Launcher != "agy-work" || !st.RemoteAgent {
			t.Fatalf("remote forked state = (%+v, ok=%v), want Launcher=agy-work RemoteAgent=true", st, ok)
		}
	})
}
