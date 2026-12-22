package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type codexTestEnv struct {
	box
	env
	harness string
}

func newCodexTestEnv(t *testing.T, harness string) codexTestEnv {
	t.Helper()
	b := newBox(t)
	dir := filepath.Join(b.home, ".codex")
	if harness == "traex" {
		dir = filepath.Join(b.home, ".trae", "cli")
	}
	e := codexTestEnv{box: b, env: env{config: dir, data: filepath.Join(b.root, "data"), project: b.project}, harness: harness}
	for _, d := range []string{e.config, e.data} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(e.data, heartbeatFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e codexTestEnv) hook(t *testing.T, req map[string]any, now time.Time) string {
	t.Helper()
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	runHook(hookArgs{Harness: e.harness, ConfigDir: e.config, Data: e.data}, bytes.NewReader(raw), &out, now)
	return out.String()
}

func TestCodexHookInstallUpdateAndCoexistence(t *testing.T) {
	for _, harness := range []string{"codex", "traex"} {
		t.Run(harness, func(t *testing.T) {
			e := newCodexTestEnv(t, harness)
			path := codexHooksPath(e.config)
			original := `{"version":1,"hooks":{"PermissionRequest":[{"matcher":".*","hooks":[{"type":"command","command":"persona codex-hook"},{"type":"command","command":"user-guard","timeout":27}]}],"SessionStart":[{"matcher":".*","hooks":[{"type":"command","command":"user-start"}]}]},"user":{"keep":true}}`
			writeJSON(t, path, original)
			cmd := codexHookCommand("/bin/old hook", harness, e.config, e.data)
			changed, err := installHookWith(path, codexHookMatcher, cmd)
			if err != nil || !changed || !hasHook(path) {
				t.Fatalf("install: changed=%t, err=%v", changed, err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			changed, err = installHookWith(path, codexHookMatcher, cmd)
			if err != nil || changed {
				t.Fatalf("idempotent install: changed=%t, err=%v", changed, err)
			}
			after, _ := os.ReadFile(path)
			if !bytes.Equal(before, after) {
				t.Fatal("idempotent install rewrote hooks.json")
			}
			backup, _ := os.ReadFile(path + settingsBackupSuffix)
			if string(backup) != original {
				t.Fatalf("backup: %s", backup)
			}
			cmd = codexHookCommand("/bin/new hook's binary", harness, e.config, e.data)
			changed, err = installHookWith(path, codexHookMatcher, cmd)
			if err != nil || !changed {
				t.Fatalf("update: changed=%t, err=%v", changed, err)
			}
			var top jsonObject
			updated, _ := os.ReadFile(path)
			if err := json.Unmarshal(updated, &top); err != nil {
				t.Fatal(err)
			}
			_, groups, err := permissionGroups(&top)
			if err != nil {
				t.Fatal(err)
			}
			rest, ours, stripped := splitOurs(groups)
			if len(rest) != 1 || len(ours) != 1 || stripped {
				t.Fatalf("groups after update: rest=%d ours=%d stripped=%t", len(rest), len(ours), stripped)
			}
			var group struct {
				Matcher string `json:"matcher"`
				Hooks   []struct {
					Type    string `json:"type"`
					Command string `json:"command"`
					Timeout int    `json:"timeout"`
				} `json:"hooks"`
			}
			if err := json.Unmarshal(ours[0], &group); err != nil {
				t.Fatal(err)
			}
			if group.Matcher != codexHookMatcher || len(group.Hooks) != 1 || group.Hooks[0].Command != cmd ||
				group.Hooks[0].Type != "command" || group.Hooks[0].Timeout != hookTimeout {
				t.Fatalf("installed group: %+v", group)
			}
			if changed, err := uninstallHook(path); err != nil || !changed || hasHook(path) {
				t.Fatalf("uninstall: changed=%t, err=%v", changed, err)
			}
			assertHookSettings(t, path, original)
			if changed, err := uninstallHook(path); err != nil || changed {
				t.Fatalf("idempotent uninstall: changed=%t, err=%v", changed, err)
			}
		})
	}
}

func TestCodexHookPathsQuotingAndEmptyCleanup(t *testing.T) {
	for _, harness := range []string{"codex", "traex"} {
		t.Run(harness, func(t *testing.T) {
			e := newCodexTestEnv(t, harness)
			path := filepath.Join(e.config, "hooks.json")
			if got := codexHooksPath(e.config); got != path {
				t.Fatalf("missing path: %q", got)
			}
			if _, err := installHookWith(path, codexHookMatcher, codexHookCommand("/bin/hook", harness, e.config, e.data)); err != nil {
				t.Fatal(err)
			}
			if !hasHook(path) {
				t.Fatal("missing hooks.json was not created")
			}
			if _, err := uninstallHook(path); err != nil {
				t.Fatal(err)
			}
			assertHookSettings(t, path, `{}`)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(e.root, "dotfiles", "hooks.json")
			writeJSON(t, target, `{}`)
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			if got := codexHooksPath(e.config); got != target {
				t.Fatalf("symlink path: %q, want %q", got, target)
			}
			want := `'/bin/agent'\''s hook' hook --harness '` + harness + `' --config-dir '/cfg with spaces' --data '/data'\''s dir' ` + tagFlag
			if got := codexHookCommand("/bin/agent's hook", harness, "/cfg with spaces", "/data's dir"); got != want {
				t.Fatalf("command: %q, want %q", got, want)
			}
			if _, err := installHookWith(codexHooksPath(e.config), codexHookMatcher, codexHookCommand("/bin/hook", harness, e.config, e.data)); err != nil {
				t.Fatal(err)
			}
			if st, err := os.Lstat(path); err != nil || st.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("hooks.json symlink replaced: %v", err)
			}
			if !hasHook(target) {
				t.Fatal("symlink target has no hook")
			}
			if _, err := uninstallHook(codexHooksPath(e.config)); err != nil {
				t.Fatal(err)
			}
			assertHookSettings(t, target, `{}`)
		})
	}
}

func TestCodexHookUninstallMixedOwnership(t *testing.T) {
	for _, harness := range []string{"codex", "traex"} {
		t.Run(harness, func(t *testing.T) {
			e := newCodexTestEnv(t, harness)
			path := codexHooksPath(e.config)
			original := `{"hooks":{"PermissionRequest":[{"matcher":"Bash","hooks":[{"type":"command","command":"persona codex-hook"},{"type":"command","command":"user-guard"}]}],"Stop":[]}}`
			withOurs := strings.Replace(original, `"hooks":[`, `"hooks":[{"type":"command","command":"old `+tagFlag+`"},{"type":"command","command":"renamed `+renamedTagFlag+`"},`, 1)
			writeJSON(t, path, withOurs)
			if changed, err := uninstallHook(path); err != nil || !changed {
				t.Fatalf("mixed uninstall: changed=%t, err=%v", changed, err)
			}
			assertHookSettings(t, path, original)
		})
	}
}

func TestCodexDefaultsMissingSkipped(t *testing.T) {
	for _, defaults := range []bool{false, true} {
		t.Run(map[bool]string{false: "implicit", true: "configured defaults"}[defaults], func(t *testing.T) {
			e := newEnv(t)
			home := filepath.Dir(e.config)
			t.Setenv("HOME", home)
			n := &node{bin: "/bin/hook", data: e.data, configured: []string{e.config}}
			if defaults {
				n.codexConfigured = []string{"~/.codex"}
				n.traexConfigured = []string{"~/.trae/cli"}
			}
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			old := os.Stderr
			os.Stderr = w
			n.reconcileHooks()
			n.cleanup()
			os.Stderr = old
			_ = w.Close()
			logs, err := io.ReadAll(r)
			_ = r.Close()
			if err != nil || len(logs) != 0 {
				t.Fatalf("default missing dirs logged: %q, err=%v", logs, err)
			}
			if dirs := n.check(); len(dirs) != 1 || dirs[0].Harness != "claude" {
				t.Fatalf("default missing dirs in status: %+v", dirs)
			}
			for _, path := range []string{filepath.Join(home, ".codex"), filepath.Join(home, ".trae")} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("created default directory %s: %v", path, err)
				}
			}
		})
	}
}

func TestCodexExplicitMissingDirs(t *testing.T) {
	e := newEnv(t)
	t.Setenv("HOME", filepath.Dir(e.config))
	n := &node{bin: "/bin/hook", data: e.data, configured: []string{e.config},
		codexConfigured: []string{filepath.Join(e.config, "missing-codex")}, traexConfigured: []string{filepath.Join(e.config, "missing-traex")}}
	n.reconcileHooks()
	defer n.cleanup()
	dirs := n.check()
	if len(dirs) != 3 {
		t.Fatalf("explicit dirs: %+v", dirs)
	}
	for i, harness := range []string{"codex", "traex"} {
		if s := dirs[i+1]; s.Harness != harness || s.Installed || s.Error != "no such directory" {
			t.Errorf("missing %s: %+v", harness, s)
		}
		if _, err := os.Stat(dirs[i+1].Dir); !os.IsNotExist(err) {
			t.Errorf("created explicit missing directory: %v", err)
		}
	}
}

func TestCodexPermissionRequestAllowsOnlyPureReply(t *testing.T) {
	for _, harness := range []string{"codex", "traex"} {
		t.Run(harness, func(t *testing.T) {
			e := newCodexTestEnv(t, harness)
			now := time.Now()
			for _, tool := range codexAllowedTools {
				for _, key := range []string{"command", "cmd"} {
					req := request(e.env, "bypassPermissions", tool, "")
					req["tool_input"] = map[string]any{key: "echo safe", "path": "/etc/hosts", "description": "inspect files"}
					req["permission_suggestions"] = []any{map[string]any{"type": "addRules", "behavior": "allow"}}
					if got := e.hook(t, req, now); got != allowOutput+"\n" {
						t.Errorf("%s/%s: got %q, want pure allowOutput", tool, key, got)
					}
					raw, _ := json.Marshal(req)
					parsed, ok := parseHookRequest(hookArgs{Harness: harness}, raw)
					if !ok || parsed.isAgy || parsed.ToolName != mapCodexToolName(tool) {
						t.Errorf("%s parsed as %+v, ok=%t", tool, parsed, ok)
					}
				}
			}
			entries := readAudit(e.data, 100)
			if len(entries) != 2*len(codexAllowedTools) {
				t.Fatalf("audit count: %d", len(entries))
			}
			for _, entry := range entries {
				if entry.Harness != harness || entry.ConfigDir != e.config {
					t.Errorf("audit: %+v", entry)
				}
			}
		})
	}
}

func TestCodexModesAndInvalidRequestsStaySilent(t *testing.T) {
	for _, harness := range []string{"codex", "traex"} {
		t.Run(harness, func(t *testing.T) {
			e := newCodexTestEnv(t, harness)
			writeJSON(t, filepath.Join(e.config, "settings.json"), `{"toolPermission":"always-proceed","agentMode":"bypassPermissions"}`)
			for _, mode := range []string{"", "default", "auto", "plan", "acceptEdits", "accept-edits", "always-proceed", "unknown"} {
				for _, tool := range codexAllowedTools {
					if got := e.hook(t, request(e.env, mode, tool, "ls"), time.Now()); got != "" {
						t.Errorf("%s/%s answered %q", mode, tool, got)
					}
				}
			}
			for _, event := range []string{"", "PreToolUse", "PostToolUse", "Stop"} {
				req := request(e.env, "bypassPermissions", "exec_command", "ls")
				req["hook_event_name"] = event
				if got := e.hook(t, req, time.Now()); got != "" {
					t.Errorf("event %q answered %q", event, got)
				}
			}
			for _, tool := range []string{"Bash", "exec_command", "shell"} {
				for _, args := range []map[string]any{{}, {"cmd": " "}, {"command": " ", "cmd": "ls"}, {"cmd": 123}} {
					req := request(e.env, "bypassPermissions", tool, "")
					req["tool_input"] = args
					if got := e.hook(t, req, time.Now()); got != "" {
						t.Errorf("%s/%v answered %q", tool, args, got)
					}
				}
			}
			for _, raw := range []string{"not json", "null", "[]", `{"hookEventName":"PreToolUse","conversationId":"agy-session","toolCall":{"name":"run_command","args":{"CommandLine":"ls"}}}`} {
				var out bytes.Buffer
				runHook(hookArgs{Harness: harness, ConfigDir: e.config, Data: e.data}, strings.NewReader(raw), &out, time.Now())
				if out.Len() != 0 {
					t.Errorf("invalid input %s answered %q", raw, out.String())
				}
			}
			if entries := readAudit(e.data, 100); len(entries) != 0 {
				t.Fatalf("ignored requests audited: %+v", entries)
			}
		})
	}
}

func TestCodexCommandsKeepSafetyChecks(t *testing.T) {
	for _, harness := range []string{"codex", "traex"} {
		t.Run(harness, func(t *testing.T) {
			e := newCodexTestEnv(t, harness)
			for _, allowDestructive := range []bool{false, true} {
				opts, _ := json.Marshal(options{AllowDestructive: allowDestructive})
				writeJSON(t, filepath.Join(e.data, optionsFile), string(opts))
				for _, tool := range []string{"Bash", "exec_command", "shell"} {
					for _, key := range []string{"command", "cmd"} {
						for _, tc := range []struct {
							command string
							allow   bool
						}{
							{"rm -rf /", false},
							{"rm -rf ~", false},
							{"git push --force origin main", false},
							{"git push --force-with-lease", false},
							{"chmod 777 build", false},
							{"chown me build", false},
							{"rm -rf build", true},
							{e.cmd("rm -rf {tmp}/cache"), true},
							{e.cmd("rm -rf {keep}/notes"), allowDestructive},
							{e.cmd("echo x > {keep}/notes"), allowDestructive},
							{"rm -rf build && git push -f", false},
						} {
							req := request(e.env, "bypassPermissions", tool, "")
							req["tool_input"] = map[string]any{key: tc.command}
							got := e.hook(t, req, time.Now())
							if (got == allowOutput+"\n") != tc.allow || (!tc.allow && got != "") {
								t.Errorf("allow_destructive=%t %s/%s %q: got %q, want allow=%t", allowDestructive, tool, key, tc.command, got, tc.allow)
							}
						}
						// command takes precedence over cmd, so normalization never hides a dangerous command.
						req := request(e.env, "bypassPermissions", tool, "rm -rf /")
						req["tool_input"].(map[string]any)["cmd"] = "ls"
						if got := e.hook(t, req, time.Now()); got != "" {
							t.Errorf("conflicting command fields answered %q", got)
						}
					}
				}
			}
		})
	}
}

func TestCodexCommandCwdAndRules(t *testing.T) {
	for _, harness := range []string{"codex", "traex"} {
		t.Run(harness, func(t *testing.T) {
			e := newCodexTestEnv(t, harness)
			for _, tool := range []string{"exec_command", "shell"} {
				for _, key := range []string{"cwd", "workdir"} {
					for _, cwd := range []any{e.keep, e.home, 42} {
						req := request(e.env, "bypassPermissions", tool, "rm -rf notes")
						req["tool_input"].(map[string]any)[key] = cwd
						if got := e.hook(t, req, time.Now()); got != "" {
							t.Errorf("%s/%s=%v answered %q", tool, key, cwd, got)
						}
					}
					writeJSON(t, filepath.Join(e.keep, ".claude", "settings.json"), `{"permissions":{"ask":["Bash(ls:*)"]}}`)
					req := request(e.env, "bypassPermissions", tool, "ls")
					req["tool_input"].(map[string]any)[key] = e.keep
					if got := e.hook(t, req, time.Now()); got != "" {
						t.Errorf("per-command cwd rule answered %q", got)
					}
				}
			}
			for _, rule := range []string{"Bash(git push:*)", "exec_command(git push:*)", "shell(git push:*)"} {
				cfg, _ := json.Marshal(map[string]any{"permissions": map[string]any{"ask": []string{rule}}})
				writeJSON(t, filepath.Join(e.config, "settings.json"), string(cfg))
				for _, tool := range []string{"Bash", "exec_command", "shell"} {
					if got := e.hook(t, request(e.env, "bypassPermissions", tool, "git 'push' origin main"), time.Now()); got != "" {
						t.Errorf("%s matching %s answered %q", tool, rule, got)
					}
					if got := e.hook(t, request(e.env, "bypassPermissions", tool, "ls"), time.Now()); got != allowOutput+"\n" {
						t.Errorf("unrelated %s rule blocked ls: %q", rule, got)
					}
				}
			}
			for _, rule := range []string{"Read(./secrets/**)", "read_file", "Agent", "Task", "spawn_agent", "grep_search"} {
				cfg, _ := json.Marshal(map[string]any{"permissions": map[string]any{"deny": []string{rule}}})
				writeJSON(t, filepath.Join(e.config, "settings.json"), string(cfg))
				for _, tool := range codexAllowedTools {
					if sameTool(ruleTool(rule), mapCodexToolName(tool)) {
						if got := e.hook(t, request(e.env, "bypassPermissions", tool, "ls"), time.Now()); got != "" {
							t.Errorf("%s matching %s answered %q", tool, rule, got)
						}
					}
				}
			}
		})
	}
}

func TestCodexCommandWorkdirControlsScratch(t *testing.T) {
	for _, harness := range []string{"codex", "traex"} {
		t.Run(harness, func(t *testing.T) {
			e := newCodexTestEnv(t, harness)
			for _, key := range []string{"cwd", "workdir"} {
				for _, tc := range []struct {
					name    string
					workdir string
					allow   bool
				}{
					{name: "outside session", workdir: "../../keep"},
					{name: "inside scratch", workdir: "sub", allow: true},
				} {
					t.Run(key+"/"+tc.name, func(t *testing.T) {
						req := request(e.env, "bypassPermissions", "exec_command", "")
						req["tool_input"] = map[string]any{"cmd": "echo x > notes", key: tc.workdir}
						got := e.hook(t, req, time.Now())
						if allowed := got == allowOutput+"\n"; allowed != tc.allow || (!tc.allow && got != "") {
							t.Errorf("workdir=%q: got %q, want allow=%t", tc.workdir, got, tc.allow)
						}
					})
				}
			}
		})
	}
}

func TestCodexWriteMCPAndWorkflowAlwaysRefused(t *testing.T) {
	for _, harness := range []string{"codex", "traex"} {
		t.Run(harness, func(t *testing.T) {
			e := newCodexTestEnv(t, harness)
			t.Setenv("PERSONA_ASSISTANT", "1")
			assistant := filepath.Join(e.home, ".persona", "assistant")
			if err := os.MkdirAll(assistant, 0o700); err != nil {
				t.Fatal(err)
			}
			opts, _ := json.Marshal(options{AssistantWrites: true, AssistantWriteDirs: []string{assistant}})
			writeJSON(t, filepath.Join(e.data, optionsFile), string(opts))
			for _, tool := range []string{"Write", "Edit", "MultiEdit", "NotebookEdit", "apply_patch", "write_file", "write_to_file", "edit_file", "replace_file_content", "mcp__x__read_file", "mcp_persona_read_file", "Workflow", "run_workflow"} {
				if strings.Contains("|"+codexHookMatcher+"|", "|"+tool+"|") {
					t.Errorf("disallowed tool %s in matcher", tool)
				}
				for _, mode := range []string{"bypassPermissions", "default", "auto"} {
					req := request(e.env, mode, tool, "ls")
					req["cwd"] = assistant
					req["transcript_path"] = filepath.Join(e.config, "projects", "-home--persona-assistant", "session.jsonl")
					req["tool_input"].(map[string]any)["file_path"] = filepath.Join(assistant, "notes.md")
					if got := e.hook(t, req, time.Now()); got != "" {
						t.Errorf("%s/%s answered %q", tool, mode, got)
					}
				}
			}
			if entries := readAudit(e.data, 100); len(entries) != 0 {
				t.Fatalf("refused writes audited: %+v", entries)
			}
		})
	}
}

func TestCodexSharedHooksPathRejectsSecondHarness(t *testing.T) {
	for _, tc := range []struct {
		name    string
		symlink bool
	}{
		{name: "same directory"},
		{name: "same file through symlinks", symlink: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newCodexTestEnv(t, "codex")
			var codexDir, traexDir, hooksPath string
			if tc.symlink {
				codexDir = filepath.Join(e.root, "codex-config")
				traexDir = filepath.Join(e.root, "traex-config")
				hooksPath = filepath.Join(e.root, "shared", "hooks.json")
				for _, d := range []string{codexDir, traexDir} {
					if err := os.MkdirAll(d, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				writeJSON(t, hooksPath, `{}`)
				for _, d := range []string{codexDir, traexDir} {
					if err := os.Symlink(hooksPath, filepath.Join(d, "hooks.json")); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				codexDir = filepath.Join(e.root, "shared")
				traexDir = codexDir
				hooksPath = filepath.Join(codexDir, "hooks.json")
				if err := os.MkdirAll(codexDir, 0o700); err != nil {
					t.Fatal(err)
				}
			}

			n := &node{bin: "/bin/hook", data: e.data,
				codexConfigured: []string{codexDir}, traexConfigured: []string{traexDir}}
			n.reconcileHooks()
			defer n.cleanup()
			dirs := n.check()
			if len(dirs) != 2 {
				t.Fatalf("Codex/TRAE status: %+v", dirs)
			}
			codex, traex := dirs[0], dirs[1]
			if codex.Harness != "codex" || !codex.Installed || codex.Error != "" {
				t.Fatalf("first harness: %+v", codex)
			}
			if traex.Harness != "traex" || traex.Installed || traex.Error != "hooks file already used by another harness" {
				t.Fatalf("second harness: %+v", traex)
			}
			for i := range n.dirs {
				if n.dirs[i].Harness == "traex" && n.dirs[i].settingsPath != "" {
					t.Fatalf("rejected harness retained cleanup path: %q", n.dirs[i].settingsPath)
				}
			}
			contents, err := os.ReadFile(hooksPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(contents), "--harness 'codex'") || strings.Contains(string(contents), "--harness 'traex'") {
				t.Fatalf("second harness overwrote first: %s", contents)
			}
			if err := n.removeHook(traex); err != nil {
				t.Fatal(err)
			}
			if !hasHook(hooksPath) {
				t.Fatal("removing rejected harness removed the first harness entry")
			}
			n.cleanup()
			if hasHook(hooksPath) {
				t.Fatal("cleanup left the first harness entry behind")
			}
		})
	}
}

func TestCodexNeedsHeartbeatAndRedactsAudit(t *testing.T) {
	for _, harness := range []string{"codex", "traex"} {
		t.Run(harness, func(t *testing.T) {
			e := newCodexTestEnv(t, harness)
			now := time.Now()
			req := request(e.env, "bypassPermissions", "exec_command", "")
			command := `TOKEN=topsecretvalue curl -H 'Authorization: Bearer abcdefghijklmnop' --password hunter22 https://example.com`
			// Native Codex/TRAE metadata cannot select AGY's mode normalization or reply protocol.
			req["agent"] = "agy"
			req["runtime"] = "agy"
			req["agent_id"] = "child-123"
			req["tool_input"] = map[string]any{"cmd": command}
			if got := e.hook(t, req, now); got != allowOutput+"\n" {
				t.Fatalf("fresh heartbeat: %q", got)
			}
			entries := readAudit(e.data, 10)
			if len(entries) != 1 {
				t.Fatalf("audit: %+v", entries)
			}
			entry := entries[0]
			if entry.Harness != harness || entry.Tool != "Bash" || entry.ConfigDir != e.config || entry.Agent != "child-123" || entry.Length != len(command) {
				t.Errorf("audit metadata: %+v", entry)
			}
			for _, secret := range []string{"topsecretvalue", "abcdefghijklmnop", "hunter22"} {
				if strings.Contains(entry.Command, secret) {
					t.Errorf("audit leaked %s: %+v", secret, entry)
				}
			}
			if !strings.Contains(entry.Command, "***") {
				t.Errorf("audit did not redact: %+v", entry)
			}
			for _, tool := range []string{"Bash", "exec_command", "shell", "read_file", "spawn_agent"} {
				req["tool_name"] = tool
				if got := e.hook(t, req, now.Add(heartbeatFresh+time.Second)); got != "" {
					t.Errorf("%s stale heartbeat: %q", tool, got)
				}
			}
			if err := os.Remove(filepath.Join(e.data, heartbeatFile)); err != nil {
				t.Fatal(err)
			}
			for _, tool := range []string{"Bash", "exec_command", "shell", "read_file", "spawn_agent"} {
				req["tool_name"] = tool
				if got := e.hook(t, req, now); got != "" {
					t.Errorf("%s missing heartbeat: %q", tool, got)
				}
			}
			if len(readAudit(e.data, 10)) != 1 {
				t.Fatal("refused requests added audit entries")
			}
		})
	}
}

func TestCodexNodeFourHarnessLifecycle(t *testing.T) {
	e := newAgyTestEnv(t, "")
	codexDir, traexDir := filepath.Join(e.home, ".codex"), filepath.Join(e.home, ".trae", "cli")
	for _, d := range []string{codexDir, traexDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		writeJSON(t, codexHooksPath(d), `{"hooks":{"PermissionRequest":[{"matcher":".*","hooks":[{"type":"command","command":"persona codex-hook"}]}]}}`)
	}
	n := &node{bin: workingHookExecutable(t)}
	in := &ext.Init{}
	in.Extension = &wire.ExtensionInfo{ID: currentExtensionID, DataDir: e.data}
	in.InitializeParams.Config = json.RawMessage(`{"config_dirs":["~/.claude"],"assistant_writes":true}`)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); n.cleanup() })
	if _, err := n.init(ctx, in, nil); err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(n.codexConfigured, []string{"~/.codex"}) || !jsonEqual(n.traexConfigured, []string{"~/.trae/cli"}) {
		t.Fatalf("default config dirs: codex=%v traex=%v", n.codexConfigured, n.traexConfigured)
	}
	assertState := func(installed bool) {
		t.Helper()
		dirs := probeTestStatus(t, n, ctx)
		if len(dirs) != 4 {
			t.Fatalf("four harness status: %+v", dirs)
		}
		for i, harness := range []string{"claude", "agy", "codex", "traex"} {
			if s := dirs[i]; s.Harness != harness || s.Installed != installed || (s.Error == "") != installed {
				t.Errorf("%s status: %+v", harness, s)
			}
		}
	}
	assertState(true)
	for _, d := range []string{codexDir, traexDir} {
		b, _ := os.ReadFile(codexHooksPath(d))
		if strings.Contains(string(b), "|Write") || strings.Contains(string(b), "|Edit") {
			t.Fatalf("assistant_writes expanded Codex/TRAE matcher: %s", b)
		}
	}
	// Removing one harness's entry leaves the other three active, and reconciliation restores it.
	if err := n.removeHook(n.dirs[2]); err != nil {
		t.Fatal(err)
	}
	for i, s := range n.check() {
		if s.Installed != (i != 2) {
			t.Errorf("independent remove: %+v", s)
		}
	}
	n.refresh(ctx)
	assertState(true)
	writeHookExecutable(t, n.bin, "exit 7")
	n.refresh(ctx)
	assertState(false)
	if hasHook(codexHooksPath(codexDir)) || hasHook(codexHooksPath(traexDir)) {
		t.Fatal("disabled Codex/TRAE hooks still installed")
	}
	writeHookExecutable(t, n.bin, "exit 0")
	n.refresh(ctx)
	assertState(true)
	// Temporarily missing default directories vanish from status, but cleanup must backfill their restored paths.
	for _, d := range []string{codexDir, traexDir} {
		if err := os.Rename(d, d+"-away"); err != nil {
			t.Fatal(err)
		}
	}
	n.refresh(ctx)
	if len(n.check()) != 2 {
		t.Fatalf("absent defaults not skipped: %+v", n.check())
	}
	for _, d := range []string{codexDir, traexDir} {
		if err := os.Rename(d+"-away", d); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	n.cleanup()
	if hasHook(settingsPath(e.claude)) || hasAgyHook(agyHooksPath(e.gemini)) ||
		hasHook(codexHooksPath(codexDir)) || hasHook(codexHooksPath(traexDir)) {
		t.Fatal("cleanup left a harness hook behind")
	}
	for _, d := range []string{codexDir, traexDir} {
		assertHookSettings(t, codexHooksPath(d), `{"hooks":{"PermissionRequest":[{"matcher":".*","hooks":[{"type":"command","command":"persona codex-hook"}]}]}}`)
	}
	if _, err := os.Stat(filepath.Join(e.data, heartbeatFile)); !os.IsNotExist(err) {
		t.Fatalf("heartbeat survived cleanup: %v", err)
	}
}

func TestCodexCleanupRestoredExplicitProfile(t *testing.T) {
	for _, harness := range []string{"codex", "traex"} {
		t.Run(harness, func(t *testing.T) {
			e := newCodexTestEnv(t, harness)
			profiles := filepath.Join(e.root, "persona", "profiles")
			profile := filepath.Join(profiles, "channel")
			if err := os.MkdirAll(profile, 0o700); err != nil {
				t.Fatal(err)
			}
			n := &node{bin: "/bin/hook", data: e.data, profiles: profiles, configured: []string{e.config}, agyConfigured: []string{profile}}
			if harness == "codex" {
				n.codexConfigured = []string{profile, profile + "/."}
			} else {
				n.traexConfigured = []string{profile, profile + "/."}
			}
			n.reconcileHooks()
			if !hasHook(settingsPath(profile)) || !hasAgyHook(agyHooksPath(profile)) || !hasHook(codexHooksPath(profile)) {
				t.Fatal("shared profile did not install all three hook paths")
			}
			// Two spellings of the explicit directory must not duplicate its status or hooks.
			count := 0
			for _, s := range n.check() {
				if s.Harness == harness && s.Installed {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("duplicate explicit directory: %+v", n.check())
			}
			if err := os.Rename(profile, profile+"-away"); err != nil {
				t.Fatal(err)
			}
			n.reconcileHooks()
			if err := os.Rename(profile+"-away", profile); err != nil {
				t.Fatal(err)
			}
			n.cleanup()
			if hasHook(settingsPath(profile)) || hasAgyHook(agyHooksPath(profile)) || hasHook(codexHooksPath(profile)) {
				t.Fatal("cleanup confused harnesses sharing a restored explicit profile")
			}
		})
	}
}

func TestCodexAuditKeepsExistingHarnessNames(t *testing.T) {
	e := newAgyTestEnv(t, `{"toolPermission":"always-proceed"}`)
	for _, harness := range []string{"", "claude"} {
		req := request(env{config: e.claude, data: e.data, project: e.project}, "bypassPermissions", "Read", "")
		raw, _ := json.Marshal(req)
		var out bytes.Buffer
		runHook(hookArgs{Harness: harness, ConfigDir: e.claude, Data: e.data}, bytes.NewReader(raw), &out, time.Now())
		if out.String() != allowOutput+"\n" {
			t.Fatalf("Claude reply: %q", out.String())
		}
		if entries := readAudit(e.data, 1); len(entries) != 1 || entries[0].Harness != harness {
			t.Fatalf("Claude audit: %+v", entries)
		}
	}
	if got := e.hook(t, e.preToolReq("read_file", map[string]any{"Path": "/etc/hosts"}), time.Now(), nil); strings.TrimSpace(got) != agyAllowOutput {
		t.Fatalf("AGY reply: %q", got)
	}
	if entries := readAudit(e.data, 1); len(entries) != 1 || entries[0].Harness != "agy" {
		t.Fatalf("AGY audit: %+v", entries)
	}
}
